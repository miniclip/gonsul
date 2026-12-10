package exporter

import (
	"maps"
	"os"
	"path/filepath"
	"testing"

	"github.com/miniclip/gonsul/internal/config"
	"github.com/miniclip/gonsul/internal/util"
)

var log = util.NewLogger(0)

// repoDir writes files (name -> content) into a fresh directory read without cloning.
func repoDir(t *testing.T, files map[string]string) (string, config.Config) {
	t.Helper()
	dir := t.TempDir()
	for name, content := range files {
		p := filepath.Join(dir, name)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return dir, config.Config{RepoRootDir: dir, RepoBasePath: "/", ValidExtensions: []string{"json", "yaml", "yml", "txt", "ini"}}
}

func export(t *testing.T, cfg config.Config, code int) map[string]string {
	t.Helper()
	kv, err := Export(cfg, log)
	if got := util.ExitCode(err); got != code {
		t.Fatalf("exit code %d (%v), want %d", got, err, code)
	}
	return kv
}

func assertKV(t *testing.T, got, want map[string]string) {
	t.Helper()
	if !maps.Equal(got, want) {
		t.Errorf("kv = %q\nwant %q", got, want)
	}
}

func TestKeys(t *testing.T) {
	files := map[string]string{
		"a.txt":            "1",
		"dir/b.ini":        "k=v",
		"dir/deep/c.json":  `{"x": 1}`,
		"ignored.md":       "not an input",
		"noext":            "not an input",
		"blank.txt":        " \n\t\n",
		".git/config":      "[remote]",
		".git/HEAD.txt":    "inside .git",
		"sub/.git/x.txt":   "nested .git",
		"dir/deep/d.yaml":  "y: 2\n",
		"dir/deep/e.yml":   "z: 3\n",
		"dir/deep/emp.ini": "",
	}
	_, cfg := repoDir(t, files)

	assertKV(t, export(t, cfg, 0), map[string]string{
		"a": "1", "dir/b": "k=v", "dir/deep/c": `{"x": 1}`, "dir/deep/d": "y: 2\n", "dir/deep/e": "z: 3\n",
	})

	cfg.KeepFileExt = true
	assertKV(t, export(t, cfg, 0), map[string]string{
		"a.txt": "1", "dir/b.ini": "k=v", "dir/deep/c.json": `{"x": 1}`, "dir/deep/d.yaml": "y: 2\n", "dir/deep/e.yml": "z: 3\n",
	})

	cfg.KeepFileExt = false
	for _, base := range []string{"dir", "/dir/", "dir/deep/.."} {
		cfg.RepoBasePath = base
		assertKV(t, export(t, cfg, 0), map[string]string{"b": "k=v", "deep/c": `{"x": 1}`, "deep/d": "y: 2\n", "deep/e": "z: 3\n"})
	}

	cfg.RepoBasePath, cfg.ValidExtensions = "/", []string{"txt"}
	assertKV(t, export(t, cfg, 0), map[string]string{"a": "1"})
}

func TestExpand(t *testing.T) {
	_, cfg := repoDir(t, map[string]string{
		"j.json": `{"s": "x", "n": 1000000, "big": 9007199254740993, "f": 1.10, "b": true, "null": null, "empty": "",
			"list": [1, "two"], "nested": {"deeper": {"k": "v"}}}`,
		"arr.json": `[1, 2]`,
		"y.yaml": "s: x\noctal: 0644\nzip: 02134\nhex: 0x1F\nf: 1.10\ndate: 2024-01-01\nb: yes\nnull: ~\n" +
			"ports: {80: http}\nlist: [1, two]\nbase: &b {k: v}\nmerged:\n  <<: *b\n  own: 1\n",
	})
	cfg.ExpandJSON, cfg.ExpandYAML = true, true
	assertKV(t, export(t, cfg, 0), map[string]string{
		"j/s": "x", "j/n": "1000000", "j/big": "9007199254740993", "j/f": "1.10", "j/b": "true",
		"j/list": "[1 two]", "j/nested/deeper/k": "v",
		"arr": "[1 2]",
		"y/s": "x", "y/octal": "0644", "y/zip": "02134", "y/hex": "0x1F", "y/f": "1.10", "y/date": "2024-01-01",
		"y/b": "yes", "y/ports/80": "http", "y/list": "[1 two]", "y/base/k": "v", "y/merged/k": "v", "y/merged/own": "1",
	})
}

// JSON and YAML must parse whether expanded or not.
func TestInvalidStructuredFiles(t *testing.T) {
	for name, content := range map[string]string{
		"bad.json":      "{",
		"trailing.json": `{"a": 1} {"b": 2}`,
		"bad.yaml":      "a: [",
		"bad.yml":       "a: [",
	} {
		t.Run(name, func(t *testing.T) {
			_, cfg := repoDir(t, map[string]string{name: content})
			export(t, cfg, util.ErrorFailedJsonDecode)
			cfg.ExpandJSON, cfg.ExpandYAML = true, true
			export(t, cfg, util.ErrorFailedJsonDecode)
		})
	}

	t.Run("several YAML documents only when stored whole", func(t *testing.T) {
		_, cfg := repoDir(t, map[string]string{"m.yaml": "a: 1\n---\nb: 2\n"})
		assertKV(t, export(t, cfg, 0), map[string]string{"m": "a: 1\n---\nb: 2\n"})
		cfg.ExpandYAML = true
		export(t, cfg, util.ErrorFailedJsonDecode)
	})
}

func TestSecrets(t *testing.T) {
	secrets := `{"USER": "admin", "PASS": "p\"a&ss"}`

	t.Run("rendered in whole files and expanded values", func(t *testing.T) {
		dir, cfg := repoDir(t, map[string]string{
			"db.txt":    "{{{USER}}}:{{{PASS}}}",
			"c.json":    `{"user": "{{{USER}}}"}`,
			"s.json":    secrets,
			"plain.txt": "no placeholders",
		})
		cfg.SecretsFile = filepath.Join(dir, "s.json")
		assertKV(t, export(t, cfg, 0), map[string]string{"db": `admin:p"a&ss`, "c": `{"user": "admin"}`, "plain": "no placeholders"})
		cfg.ExpandJSON = true
		assertKV(t, export(t, cfg, 0), map[string]string{"db": `admin:p"a&ss`, "c/user": "admin", "plain": "no placeholders"})
	})

	t.Run("validated after rendering", func(t *testing.T) {
		dir, cfg := repoDir(t, map[string]string{"c.json": `{"p": "{{{PASS}}}"}`, "s.json": secrets})
		cfg.SecretsFile = filepath.Join(dir, "s.json")
		export(t, cfg, util.ErrorFailedJsonDecode)
	})

	t.Run("a placeholder with no secret fails", func(t *testing.T) {
		dir, cfg := repoDir(t, map[string]string{"db.txt": "{{{NOPE}}}", "s.json": secrets})
		cfg.SecretsFile = filepath.Join(dir, "s.json")
		export(t, cfg, util.ErrorFailedMustache)
	})

	t.Run("partials can't read files", func(t *testing.T) {
		dir, cfg := repoDir(t, map[string]string{"db.txt": "{{> /etc/hosts}}", "s.json": secrets})
		cfg.SecretsFile = filepath.Join(dir, "s.json")
		export(t, cfg, util.ErrorFailedMustache)
	})

	t.Run("a rendered empty value is no key", func(t *testing.T) {
		dir, cfg := repoDir(t, map[string]string{"e.txt": "{{{EMPTY}}}", "s.json": `{"EMPTY": ""}`})
		cfg.SecretsFile = filepath.Join(dir, "s.json")
		assertKV(t, export(t, cfg, 0), map[string]string{})
	})

	t.Run("relative: working directory first, then the repository root", func(t *testing.T) {
		_, cfg := repoDir(t, map[string]string{"db.txt": "{{{USER}}}", "s.json": `{"USER": "from-repo"}`})
		cfg.SecretsFile = "s.json"
		t.Chdir(t.TempDir())
		assertKV(t, export(t, cfg, 0), map[string]string{"db": "from-repo"})

		if err := os.WriteFile("s.json", []byte(`{"USER": "from-cwd"}`), 0o600); err != nil {
			t.Fatal(err)
		}
		assertKV(t, export(t, cfg, 0), map[string]string{"db": "from-cwd", "s": `{"USER": "from-repo"}`})
	})

	t.Run("missing or not a JSON map", func(t *testing.T) {
		dir, cfg := repoDir(t, map[string]string{"db.txt": "x", "bad.json": `["list"]`})
		cfg.SecretsFile = filepath.Join(dir, "missing.json")
		export(t, cfg, util.ErrorBadParams)
		cfg.SecretsFile = filepath.Join(dir, "bad.json")
		export(t, cfg, util.ErrorBadParams)
	})
}

// Reading nothing must never pass for an empty repository: its keys would be deleted.
func TestUnreadable(t *testing.T) {
	t.Run("missing base path", func(t *testing.T) {
		_, cfg := repoDir(t, map[string]string{"a.txt": "1"})
		cfg.RepoBasePath = "missing"
		export(t, cfg, util.ErrorFailedCloning)
	})

	t.Run("missing root", func(t *testing.T) {
		_, cfg := repoDir(t, nil)
		cfg.RepoRootDir = filepath.Join(cfg.RepoRootDir, "missing")
		export(t, cfg, util.ErrorFailedCloning)
	})

	t.Run("unreadable file", func(t *testing.T) {
		if os.Getuid() == 0 {
			t.Skip("root reads anything")
		}
		dir, cfg := repoDir(t, map[string]string{"a.txt": "1", "b.txt": "2"})
		if err := os.Chmod(filepath.Join(dir, "b.txt"), 0); err != nil {
			t.Fatal(err)
		}
		export(t, cfg, util.ErrorFailedCloning)
	})

	t.Run("symlinked file", func(t *testing.T) {
		dir, cfg := repoDir(t, map[string]string{"a.txt": "1", "real.txt": "2"})
		if err := os.Symlink("real.txt", filepath.Join(dir, "link.txt")); err != nil {
			t.Fatal(err)
		}
		export(t, cfg, util.ErrorFailedCloning)
	})

	t.Run("base path leaving the root through a symlink", func(t *testing.T) {
		outside, _ := repoDir(t, map[string]string{"prod/leak.txt": "secret"})
		dir, cfg := repoDir(t, map[string]string{"a.txt": "1"})
		if err := os.Symlink(outside, filepath.Join(dir, "cfg")); err != nil {
			t.Fatal(err)
		}
		cfg.RepoBasePath = "cfg/prod"
		export(t, cfg, util.ErrorFailedCloning)
	})

	t.Run("symlinked base path inside the root", func(t *testing.T) {
		dir, cfg := repoDir(t, map[string]string{"real/a.txt": "1"})
		if err := os.Symlink("real", filepath.Join(dir, "cfg")); err != nil {
			t.Fatal(err)
		}
		cfg.RepoBasePath = "cfg"
		assertKV(t, export(t, cfg, 0), map[string]string{"a": "1"})
	})
}
