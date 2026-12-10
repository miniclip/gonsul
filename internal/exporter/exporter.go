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

	// Every read goes through root: symlinks can't lead outside the repository.
	root, err := os.OpenRoot(cfg.RepoRootDir)
	if err != nil {
		return nil, util.Errorf(util.ErrorFailedCloning, "reading repository: %w", err)
	}
	defer root.Close()

	r := &reader{cfg: cfg, root: root, kv: map[string]string{}, render: func(s string) (string, error) { return s, nil }}
	if cfg.SecretsFile != "" {
		secrets, err := r.loadSecrets()
		if err != nil {
			return nil, err
		}
		r.render = func(s string) (string, error) {
			out, err := mustache.RenderPartials(s, noPartials{}, secrets)
			if err != nil {
				return "", util.Errorf(util.ErrorFailedMustache, "MustacheRender: %w", err)
			}
			return out, nil
		}
	}

	base := strings.Trim(path.Clean("/"+cfg.RepoBasePath), "/")
	if base == "" {
		base = "."
	}
	if err := r.readDir(base); err != nil {
		return nil, err
	}

	for k, v := range r.kv {
		if v == "" {
			delete(r.kv, k)
		}
	}
	return r.kv, nil
}

type reader struct {
	cfg     config.Config
	root    *os.Root
	secrets os.FileInfo // never synced
	render  func(string) (string, error)
	kv      map[string]string
}

// loadSecrets reads --secrets-file, relative to the working directory or else to --repo-root.
func (r *reader) loadSecrets() (map[string]string, error) {
	file, stat, read := r.cfg.SecretsFile, os.Stat, os.ReadFile
	if _, err := os.Stat(file); os.IsNotExist(err) && !filepath.IsAbs(file) {
		stat, read = r.root.Stat, r.root.ReadFile
	}
	info, err := stat(file)
	if err != nil {
		return nil, util.Errorf(util.ErrorBadParams, "the provided secrets file (%s) cannot be read: %w", r.cfg.SecretsFile, err)
	}
	content, err := read(file)
	if err != nil {
		return nil, util.Errorf(util.ErrorBadParams, "the provided secrets file (%s) cannot be read: %w", r.cfg.SecretsFile, err)
	}
	var secrets map[string]string
	if err := json.Unmarshal(content, &secrets); err != nil {
		return nil, util.Errorf(util.ErrorBadParams, "could not parse secrets file (%s): %w", r.cfg.SecretsFile, err)
	}
	r.secrets = info
	return secrets, nil
}

// A missing or unreadable file must fail: read as empty, its keys would be deleted.
// So do symlinks: followed, they read outside the repository; skipped, their keys go.
func (r *reader) readDir(dir string) error {
	return fs.WalkDir(r.root.FS(), dir, func(name string, d fs.DirEntry, err error) error {
		if err != nil {
			return util.Errorf(util.ErrorFailedCloning, "reading repository: %w", err)
		}
		if d.IsDir() && d.Name() == ".git" {
			return fs.SkipDir
		}
		if !d.IsDir() && !d.Type().IsRegular() {
			return util.Errorf(util.ErrorFailedCloning, "reading repository: %s is not a regular file", name)
		}
		if d.IsDir() || !slices.Contains(r.cfg.ValidExtensions, strings.TrimPrefix(path.Ext(name), ".")) {
			return nil
		}
		if r.secrets != nil {
			if info, err := d.Info(); err == nil && os.SameFile(info, r.secrets) {
				return nil
			}
		}
		content, err := r.root.ReadFile(name)
		if err != nil {
			return util.Errorf(util.ErrorFailedCloning, "reading repository: %w", err)
		}
		if len(bytes.TrimSpace(content)) == 0 {
			return nil
		}
		return r.addFile(strings.TrimPrefix(name, dir+"/"), content)
	})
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

// addFile stores the rendered file whole, or one rendered value per leaf when expanded.
func (r *reader) addFile(rel string, content []byte) error {
	ext := path.Ext(rel)
	key := rel
	if !r.cfg.KeepFileExt {
		key = strings.TrimSuffix(rel, ext)
	}
	parseError := func(err error) error {
		return util.Errorf(util.ErrorFailedJsonDecode, "error parsing %s file: %s with Message: %s", strings.ToUpper(ext[1:]), key, err)
	}

	f, structured := formats[ext]
	if !structured || !f.expand(r.cfg) {
		value, err := r.render(string(content))
		if err != nil {
			return err
		}
		if structured {
			if _, err := f.decode([]byte(value)); err != nil {
				return parseError(err)
			}
		}
		r.kv[key] = value
		return nil
	}

	docs, err := f.decode(content)
	if err == nil && len(docs) > 1 {
		err = errors.New("cannot expand more than one document")
	}
	if err != nil {
		return parseError(err)
	}
	for _, doc := range docs {
		if err := r.flatten(key, doc); err != nil {
			return err
		}
	}
	return nil
}

// flatten stores one key per leaf; arrays are stored whole, nulls not at all.
func (r *reader) flatten(key string, value any) error {
	switch v := value.(type) {
	case map[string]any:
		for k, child := range v {
			if err := r.flatten(key+"/"+k, child); err != nil {
				return err
			}
		}
	case nil:
	default:
		s, err := r.render(fmt.Sprint(v))
		if err != nil {
			return err
		}
		r.kv[key] = s
	}
	return nil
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
		var v yamlValue
		if err := d.Decode(&v); err == io.EOF {
			return docs, nil
		} else if err != nil {
			return nil, err
		}
		docs = append(docs, v.v)
	}
}

// yamlValue keeps scalars as written: decoded, 0644 would turn into 420 and dates into times.
type yamlValue struct{ v any }

func (y *yamlValue) UnmarshalYAML(n *yaml.Node) error {
	switch n.Kind {
	case yaml.MappingNode:
		var m map[string]yamlValue // decoding the mapping resolves merge keys
		if err := n.Decode(&m); err != nil {
			return err
		}
		out := make(map[string]any, len(m))
		for k, v := range m {
			out[k] = v.v
		}
		y.v = out
	case yaml.SequenceNode:
		var s []yamlValue
		if err := n.Decode(&s); err != nil {
			return err
		}
		out := make([]any, len(s))
		for i, v := range s {
			out[i] = v.v
		}
		y.v = out
	case yaml.AliasNode:
		return y.UnmarshalYAML(n.Alias)
	case yaml.ScalarNode:
		if n.ShortTag() != "!!null" {
			y.v = n.Value
		}
	}
	return nil
}
