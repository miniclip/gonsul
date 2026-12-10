package config

import (
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/miniclip/gonsul/internal/util"
)

// Load reads GONSUL_* env vars: keep the caller's out.
func TestMain(m *testing.M) {
	for _, kv := range os.Environ() {
		if name, _, _ := strings.Cut(kv, "="); strings.HasPrefix(name, "GONSUL_") {
			os.Unsetenv(name)
		}
	}
	os.Exit(m.Run())
}

func load(t *testing.T, args ...string) Config {
	t.Helper()
	c, err := Load(args)
	if err != nil {
		t.Fatalf("Load(%q): %v", args, err)
	}
	return c
}

func TestDefaults(t *testing.T) {
	c := load(t, "--consul-url=http://consul")
	want := Config{
		LogLevel:        util.LogLevelErr,
		Strategy:        StrategyOnce,
		RepoSSHUser:     "git",
		RepoBranch:      "master",
		RepoRemoteName:  "origin",
		RepoBasePath:    "/",
		RepoRootDir:     "/tmp/gonsul/repo",
		ConsulURL:       "http://consul",
		AllowDeletes:    DeletesRefuse,
		PollInterval:    60,
		ValidExtensions: []string{"json", "txt", "ini"},
		Timeout:         5,
	}
	if c.TLS == nil || c.TLS.InsecureSkipVerify || c.TLS.RootCAs != nil || len(c.TLS.Certificates) != 0 {
		t.Errorf("TLS = %+v, want the system defaults", c.TLS)
	}
	c.TLS = nil
	if !reflect.DeepEqual(c, want) {
		t.Errorf("Load = %+v\nwant   %+v", c, want)
	}
	if c.Cloning() || c.DryRun() {
		t.Error("defaults must neither clone nor dry-run")
	}
}

func TestNormalization(t *testing.T) {
	c := load(t, "--consul-url=x", "--strategy=dryrun", "--allow-deletes=TRUE", "--log-level=debug",
		"--input-ext= .json, txt,,yaml. ", "--repo-url=git@example.com:org/r.git")
	if c.Strategy != StrategyDry || !c.DryRun() {
		t.Errorf("Strategy = %q, want %q", c.Strategy, StrategyDry)
	}
	if c.AllowDeletes != DeletesAllow {
		t.Errorf("AllowDeletes = %q, want %q", c.AllowDeletes, DeletesAllow)
	}
	if c.LogLevel != util.LogLevelDebug {
		t.Errorf("LogLevel = %d, want %d", c.LogLevel, util.LogLevelDebug)
	}
	if !slices.Equal(c.ValidExtensions, []string{"json", "txt", "yaml"}) {
		t.Errorf("ValidExtensions = %q, want [json txt yaml]", c.ValidExtensions)
	}
	if !c.Cloning() {
		t.Error("a --repo-url must clone")
	}
}

// main exits 20 on any of these.
func TestInvalid(t *testing.T) {
	for name, args := range map[string][]string{
		"no consul url":         {},
		"no input extension":    {"--consul-url=x", "--input-ext=, ,."},
		"bad strategy":          {"--consul-url=x", "--strategy=SOMETIMES"},
		"bad allow-deletes":     {"--consul-url=x", "--allow-deletes=maybe"},
		"bad log level":         {"--consul-url=x", "--log-level=LOUD"},
		"empty repo root":       {"--consul-url=x", "--repo-root="},
		"unknown flag":          {"--consul-url=x", "--nope"},
		"malformed number":      {"--consul-url=x", "--poll-interval=5s"},
		"cert without key":      {"--consul-url=x", "--consul-cert-file=c.pem"},
		"unreadable CA":         {"--consul-url=x", "--consul-ca-file=/nonexistent.pem"},
		"unreadable --config":   {"--consul-url=x", "--config=/nonexistent.conf"},
		"malformed env setting": nil, // set below
	} {
		t.Run(name, func(t *testing.T) {
			if args == nil {
				t.Setenv("GONSUL_EXPAND_JSON", "yes please")
				args = []string{"--consul-url=x"}
			}
			if _, err := Load(args); err == nil {
				t.Errorf("Load(%q) succeeded", args)
			}
		})
	}
}

func TestVersionNeedsNothingElse(t *testing.T) {
	if c := load(t, "-v"); !c.ShowVersion {
		t.Error("-v not set")
	}
}

// README: command line, then GONSUL_* env vars, then --config, then defaults.
func TestPrecedence(t *testing.T) {
	conf := filepath.Join(t.TempDir(), "gonsul.conf")
	content := "# comment\nconsul-url http://file\nrepo-branch=file\nstrategy POLL\nexpand-yaml true\n"
	if err := os.WriteFile(conf, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("GONSUL_REPO_BRANCH", "env")
	t.Setenv("GONSUL_STRATEGY", "HOOK")

	c := load(t, "--config="+conf, "--strategy=DRYRUN")
	for field, got := range map[string]any{
		"ConsulURL (file)":    c.ConsulURL == "http://file",
		"ExpandYAML (file)":   c.ExpandYAML,
		"RepoBranch (env)":    c.RepoBranch == "env",
		"Strategy (cli)":      c.Strategy == StrategyDry,
		"PollInterval (dflt)": c.PollInterval == 60,
	} {
		if got != true {
			t.Errorf("%s not taken from its source: %+v", field, c)
		}
	}
}

func TestConfigFileFromEnv(t *testing.T) {
	conf := filepath.Join(t.TempDir(), "gonsul.conf")
	if err := os.WriteFile(conf, []byte("consul-url http://file\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("GONSUL_CONFIG", conf)
	if c := load(t); c.ConsulURL != "http://file" {
		t.Errorf("ConsulURL = %q, want http://file", c.ConsulURL)
	}
}
