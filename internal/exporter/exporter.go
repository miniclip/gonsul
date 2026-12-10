package exporter

import (
	"encoding/json"
	"fmt"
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

// Export returns the KV pairs the repository says Consul should hold.
func Export(cfg config.Config, log *util.Logger) (map[string]string, error) {
	if cfg.Cloning() {
		log.PrintInfo("EXPORTER: Git cloning from configured remote repository")
		if err := syncRepo(cfg, log); err != nil {
			return nil, err
		}
	} else {
		log.PrintInfo("EXPORTER: Skipping Git clone, using local path: " + cfg.RepoRootDir)
	}

	kv, err := readDir(cfg, path.Join(cfg.RepoRootDir, cfg.RepoBasePath))
	if err != nil {
		return nil, err
	}

	if cfg.Secrets != nil {
		for k, v := range kv {
			if kv[k], err = mustache.Render(v, cfg.Secrets); err != nil {
				return nil, util.Errorf(util.ErrorFailedMustache, "MustacheRender: %w", err)
			}
		}
	}
	return kv, nil
}

// A missing or unreadable file must fail: read as empty, its keys would be deleted.
func readDir(cfg config.Config, dir string) (map[string]string, error) {
	kv := map[string]string{}
	err := filepath.WalkDir(dir, func(file string, d fs.DirEntry, err error) error {
		if err != nil {
			return util.Errorf(util.ErrorFailedCloning, "reading repository: %w", err)
		}
		if d.IsDir() || !slices.Contains(cfg.ValidExtensions, strings.TrimPrefix(filepath.Ext(file), ".")) {
			return nil
		}
		content, err := os.ReadFile(file)
		if err != nil {
			return util.Errorf(util.ErrorFailedCloning, "reading repository: %w", err)
		}
		rel, err := filepath.Rel(dir, file)
		if err != nil {
			return err
		}
		return addFile(cfg, filepath.ToSlash(rel), content, kv)
	})
	return kv, err
}

var decoders = map[string]func([]byte, any) error{
	".json": json.Unmarshal,
	".yaml": yaml.Unmarshal,
}

// addFile stores the file whole, or one key per leaf value when its format is expanded.
// JSON and YAML must parse either way.
func addFile(cfg config.Config, rel string, content []byte, kv map[string]string) error {
	ext := filepath.Ext(rel)
	key := rel
	if !cfg.KeepFileExt {
		key = strings.TrimSuffix(rel, ext)
	}

	if decode, ok := decoders[ext]; ok {
		var tree map[string]any
		if err := decode(content, &tree); err != nil {
			return util.Errorf(util.ErrorFailedJsonDecode, "error parsing %s file: %s with Message: %s", strings.ToUpper(ext[1:]), key, err)
		}
		if map[string]bool{".json": cfg.ExpandJSON, ".yaml": cfg.ExpandYAML}[ext] {
			flatten(cfg, key, tree, kv)
			return nil
		}
	}

	kv[kvPath(cfg, key)] = string(content)
	return nil
}

// flatten stores one key per leaf; arrays are stored whole, nulls not at all.
func flatten(cfg config.Config, prefix string, tree map[string]any, kv map[string]string) {
	for k, v := range tree {
		key := prefix + "/" + k
		switch v := v.(type) {
		case map[string]any:
			flatten(cfg, key, v, kv)
		case map[any]any: // YAML mapping with non-string keys
			m := map[string]any{}
			for mk, mv := range v {
				m[fmt.Sprint(mk)] = mv
			}
			flatten(cfg, key, m, kv)
		case nil:
		default:
			kv[kvPath(cfg, key)] = fmt.Sprint(v)
		}
	}
}

func kvPath(cfg config.Config, key string) string {
	if cfg.ConsulBasePath == "" {
		return key
	}
	return path.Join(cfg.ConsulBasePath, key)
}
