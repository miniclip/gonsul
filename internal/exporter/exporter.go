package exporter

import (
	"bytes"
	"encoding/json"
	"fmt"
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
	var secretsFile string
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
			if v, err = mustache.Render(v, secrets); err != nil {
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

// loadSecrets reads --secrets-file, as given or relative to --repo-root, and returns
// its absolute path so the file itself is never synced.
func loadSecrets(cfg config.Config) (string, map[string]string, error) {
	file := cfg.SecretsFile
	if _, err := os.Stat(file); os.IsNotExist(err) {
		file = filepath.Join(cfg.RepoRootDir, cfg.SecretsFile)
	}
	content, err := os.ReadFile(file)
	if err != nil {
		return "", nil, util.Errorf(util.ErrorBadParams, "the provided secrets file (%s) cannot be read: %w", cfg.SecretsFile, err)
	}
	var secrets map[string]string
	if err := json.Unmarshal(content, &secrets); err != nil {
		return "", nil, util.Errorf(util.ErrorBadParams, "could not parse secrets file (%s): %w", cfg.SecretsFile, err)
	}
	abs, err := filepath.Abs(file)
	return abs, secrets, err
}

// A missing or unreadable file must fail: read as empty, its keys would be deleted.
func readDir(cfg config.Config, dir string, skip string) (map[string]string, error) {
	kv := map[string]string{}
	err := filepath.WalkDir(dir, func(file string, d fs.DirEntry, err error) error {
		if err != nil {
			return util.Errorf(util.ErrorFailedCloning, "reading repository: %w", err)
		}
		if d.IsDir() || !slices.Contains(cfg.ValidExtensions, strings.TrimPrefix(filepath.Ext(file), ".")) {
			return nil
		}
		if abs, _ := filepath.Abs(file); abs == skip {
			return nil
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
	decode func([]byte, any) error
	expand func(config.Config) bool
}{
	".json": {json.Unmarshal, func(c config.Config) bool { return c.ExpandJSON }},
	".yaml": {yaml.Unmarshal, func(c config.Config) bool { return c.ExpandYAML }},
	".yml":  {yaml.Unmarshal, func(c config.Config) bool { return c.ExpandYAML }},
}

func addFile(cfg config.Config, rel string, content []byte, kv map[string]string) error {
	ext := filepath.Ext(rel)
	key := rel
	if !cfg.KeepFileExt {
		key = strings.TrimSuffix(rel, ext)
	}

	if f, ok := formats[ext]; ok {
		var tree any
		if err := f.decode(content, &tree); err != nil {
			return util.Errorf(util.ErrorFailedJsonDecode, "error parsing %s file: %s with Message: %s", strings.ToUpper(ext[1:]), key, err)
		}
		if f.expand(cfg) {
			flatten(key, tree, kv)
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
	case float64: // all JSON numbers; %v would print 1000000 as 1e+06
		kv[key] = strconv.FormatFloat(v, 'f', -1, 64)
	default:
		kv[key] = fmt.Sprint(v)
	}
}
