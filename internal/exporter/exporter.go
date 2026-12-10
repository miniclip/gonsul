package exporter

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strconv"
	"strings"

	"github.com/cbroglie/mustache"
	"github.com/miniclip/gonsul/internal/config"
	"github.com/miniclip/gonsul/internal/util"
	"gopkg.in/yaml.v3"
)

func init() {
	// A placeholder without a secret fails the sync (exit 70) instead of rendering empty.
	mustache.AllowMissingVariables = false
}

// noPartials rejects {{> name}}: mustache's default reads partials from any file on the host.
type noPartials struct{}

func (noPartials) Get(name string) (string, error) {
	return "", fmt.Errorf("partials are not supported: %s", name)
}

// Export returns the KV pairs the repository says Consul should hold, keyed by path
// relative to --repo-base-path. Empty values are left out: an emptied file is no key.
func Export(cfg config.Config, log *util.Logger) (map[string]string, error) {
	if cfg.Cloning() {
		log.PrintInfo("EXPORTER: Git cloning from configured remote repository")
		if err := syncRepo(cfg, log); err != nil {
			return nil, err
		}
	} else {
		log.PrintInfo("EXPORTER: Skipping Git clone, using local path: " + cfg.RepoRootDir)
	}

	var secrets map[string]string
	var secretsFile os.FileInfo
	if cfg.SecretsFile != "" {
		var err error
		if secretsFile, secrets, err = loadSecrets(cfg); err != nil {
			return nil, err
		}
	}

	kv, err := readDir(cfg, path.Join(cfg.RepoRootDir, cfg.RepoBasePath), secretsFile)
	if err != nil {
		return nil, err
	}

	for k, v := range kv {
		if cfg.SecretsFile != "" {
			if v, err = mustache.RenderPartials(v, noPartials{}, secrets); err != nil {
				return nil, util.Errorf(util.ErrorFailedMustache, "MustacheRender: %s: %w", k, err)
			}
		}
		if v == "" {
			delete(kv, k)
		} else {
			kv[k] = v
		}
	}
	return kv, nil
}

// loadSecrets reads --secrets-file, relative to the working directory or else to --repo-root,
// and returns its FileInfo so the file itself is never synced.
func loadSecrets(cfg config.Config) (os.FileInfo, map[string]string, error) {
	file := cfg.SecretsFile
	if _, err := os.Stat(file); os.IsNotExist(err) && !filepath.IsAbs(file) {
		file = filepath.Join(cfg.RepoRootDir, file)
	}
	info, err := os.Stat(file)
	if err != nil {
		return nil, nil, util.Errorf(util.ErrorBadParams, "the provided secrets file (%s) cannot be read: %w", cfg.SecretsFile, err)
	}
	content, err := os.ReadFile(file)
	if err != nil {
		return nil, nil, util.Errorf(util.ErrorBadParams, "the provided secrets file (%s) cannot be read: %w", cfg.SecretsFile, err)
	}
	var secrets map[string]string
	if err := json.Unmarshal(content, &secrets); err != nil {
		return nil, nil, util.Errorf(util.ErrorBadParams, "could not parse secrets file (%s): %w", cfg.SecretsFile, err)
	}
	return info, secrets, nil
}

// A missing or unreadable file must fail: read as empty, its keys would be deleted.
// So do symlinks: followed, they read outside the repository; skipped, their keys go.
func readDir(cfg config.Config, dir string, skip os.FileInfo) (map[string]string, error) {
	kv := map[string]string{}
	err := filepath.WalkDir(dir, func(file string, d fs.DirEntry, err error) error {
		if err != nil {
			return util.Errorf(util.ErrorFailedCloning, "reading repository: %w", err)
		}
		if d.IsDir() && d.Name() == ".git" {
			return fs.SkipDir
		}
		if !d.IsDir() && !d.Type().IsRegular() {
			return util.Errorf(util.ErrorFailedCloning, "reading repository: %s is not a regular file", file)
		}
		if d.IsDir() || !slices.Contains(cfg.ValidExtensions, strings.TrimPrefix(filepath.Ext(file), ".")) {
			return nil
		}
		if skip != nil {
			if info, err := os.Stat(file); err == nil && os.SameFile(info, skip) {
				return nil
			}
		}
		content, err := os.ReadFile(file)
		if err != nil {
			return util.Errorf(util.ErrorFailedCloning, "reading repository: %w", err)
		}
		if len(bytes.TrimSpace(content)) == 0 {
			return nil
		}
		rel, err := filepath.Rel(dir, file)
		if err != nil {
			return err
		}
		return addFile(cfg, filepath.ToSlash(rel), content, kv)
	})
	return kv, err
}

// Structured files must parse, expanded or not.
var formats = map[string]struct {
	decode func([]byte) ([]any, error) // one value per document
	expand func(config.Config) bool
}{
	".json": {decodeJSON, func(c config.Config) bool { return c.ExpandJSON }},
	".yaml": {decodeYAML, func(c config.Config) bool { return c.ExpandYAML }},
	".yml":  {decodeYAML, func(c config.Config) bool { return c.ExpandYAML }},
}

// decodeJSON keeps numbers as written: float64 would round 9007199254740993 and drop 1.10's 0.
func decodeJSON(data []byte) ([]any, error) {
	d := json.NewDecoder(bytes.NewReader(data))
	d.UseNumber()
	var v any
	if err := d.Decode(&v); err != nil {
		return nil, err
	}
	if _, err := d.Token(); err != io.EOF {
		return nil, errors.New("invalid data after top-level value")
	}
	return []any{v}, nil
}

func decodeYAML(data []byte) ([]any, error) {
	d := yaml.NewDecoder(bytes.NewReader(data))
	var docs []any
	for {
		var v any
		if err := d.Decode(&v); err == io.EOF {
			return docs, nil
		} else if err != nil {
			return nil, err
		}
		docs = append(docs, v)
	}
}

func addFile(cfg config.Config, rel string, content []byte, kv map[string]string) error {
	ext := filepath.Ext(rel)
	key := rel
	if !cfg.KeepFileExt {
		key = strings.TrimSuffix(rel, ext)
	}

	if f, ok := formats[ext]; ok {
		docs, err := f.decode(content)
		if err == nil && len(docs) > 1 && f.expand(cfg) {
			err = errors.New("cannot expand more than one document")
		}
		if err != nil {
			return util.Errorf(util.ErrorFailedJsonDecode, "error parsing %s file: %s with Message: %s", strings.ToUpper(ext[1:]), key, err)
		}
		if f.expand(cfg) {
			for _, doc := range docs {
				flatten(key, doc, kv)
			}
			return nil
		}
	}

	kv[key] = string(content)
	return nil
}

// flatten stores one key per leaf; arrays are stored whole, nulls not at all.
func flatten(key string, value any, kv map[string]string) {
	switch v := value.(type) {
	case map[string]any:
		for k, child := range v {
			flatten(key+"/"+k, child, kv)
		}
	case map[any]any: // YAML mapping with non-string keys
		for k, child := range v {
			flatten(key+"/"+fmt.Sprint(k), child, kv)
		}
	case nil:
	case float64: // YAML floats; %v would print 1000000 as 1e+06
		kv[key] = strconv.FormatFloat(v, 'f', -1, 64)
	default:
		kv[key] = fmt.Sprint(v)
	}
}
