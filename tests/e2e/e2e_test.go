//go:build e2e

// Package e2e runs the gonsul binary against a real Consul agent.
//
//	GONSUL_E2E_CONSUL=http://localhost:8500 go test -tags e2e ./tests/e2e/
//
// HOOK mode always listens on :8000; set GONSUL_E2E_HOOK if 127.0.0.1:8000 is taken.
package e2e

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

var (
	bin    string
	consul = envOr("GONSUL_E2E_CONSUL", "http://localhost:8500")
	hook   = envOr("GONSUL_E2E_HOOK", "127.0.0.1:8000")
)

func envOr(key, def string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return def
}

func TestMain(m *testing.M) {
	if err := waitForLeader(30 * time.Second); err != nil {
		fmt.Println("Consul at", consul, "is not ready:", err)
		os.Exit(1)
	}
	dir, err := os.MkdirTemp("", "gonsul-e2e")
	if err != nil {
		panic(err)
	}
	bin = filepath.Join(dir, "gonsul")
	if out, err := exec.Command("go", "build", "-o", bin, "github.com/miniclip/gonsul/cmd").CombinedOutput(); err != nil {
		fmt.Printf("build failed: %v\n%s", err, out)
		os.Exit(1)
	}
	code := m.Run()
	os.RemoveAll(dir)
	os.Exit(code)
}

// waitForLeader waits for a freshly started agent, e.g. a CI service container.
func waitForLeader(timeout time.Duration) error {
	var err error
	for deadline := time.Now().Add(timeout); time.Now().Before(deadline); time.Sleep(500 * time.Millisecond) {
		var resp *http.Response
		if resp, err = http.Get(consul + "/v1/status/leader"); err == nil {
			leader, _ := io.ReadAll(resp.Body)
			resp.Body.Close()
			if strings.Contains(string(leader), ":") {
				return nil
			}
			err = fmt.Errorf("no leader yet (%s)", leader)
		}
	}
	return err
}

// --- git repo fixture ---

type repo struct {
	t   *testing.T
	dir string
}

func newRepo(t *testing.T, files map[string]string) *repo {
	r := &repo{t: t, dir: t.TempDir()}
	r.git("init", "-q", "-b", "master")
	r.commit(files)
	return r
}

func (r *repo) url() string { return "file://" + r.dir }

func (r *repo) git(args ...string) {
	r.t.Helper()
	base := []string{"-C", r.dir, "-c", "user.name=e2e", "-c", "user.email=e2e@example.com"}
	if out, err := exec.Command("git", append(base, args...)...).CombinedOutput(); err != nil {
		r.t.Fatalf("git %v: %v\n%s", args, err, out)
	}
}

func (r *repo) commit(files map[string]string) {
	r.t.Helper()
	writeFiles(r.t, r.dir, files)
	r.git("add", "-A")
	r.git("commit", "-q", "--allow-empty", "-m", "change")
}

func (r *repo) remove(paths ...string) {
	r.t.Helper()
	for _, p := range paths {
		if err := os.Remove(filepath.Join(r.dir, p)); err != nil {
			r.t.Fatal(err)
		}
	}
	r.commit(nil)
}

func (r *repo) symlink(target, name string) {
	r.t.Helper()
	if err := os.Symlink(target, filepath.Join(r.dir, name)); err != nil {
		r.t.Fatal(err)
	}
	r.commit(nil)
}

func writeFiles(t *testing.T, dir string, files map[string]string) {
	t.Helper()
	for name, content := range files {
		p := filepath.Join(dir, name)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
}

// --- gonsul runs, isolated per test by a Consul key prefix ---

type env struct {
	t      *testing.T
	repo   *repo
	root   string // clone dir, reused across runs of one test
	prefix string
}

func setup(t *testing.T, files map[string]string) *env {
	e := &env{
		t:      t,
		repo:   newRepo(t, files),
		root:   filepath.Join(t.TempDir(), "clone"),
		prefix: fmt.Sprintf("e2e/%s-%d", strings.ReplaceAll(t.Name(), "/", "_"), time.Now().UnixNano()),
	}
	t.Cleanup(func() { consulDo(t, http.MethodDelete, e.prefix+"?recurse=true", nil) })
	return e
}

func (e *env) args(extra ...string) []string {
	return append([]string{
		"--repo-url=" + e.repo.url(),
		"--repo-root=" + e.root,
		"--consul-url=" + consul,
		"--consul-base-path=" + e.prefix,
		"--log-level=INFO",
	}, extra...)
}

type result struct {
	out  string
	code int
}

func (e *env) gonsul(extra ...string) result { return run(e.t, e.args(extra...)...) }

func run(t *testing.T, args ...string) result {
	t.Helper()
	cmd := exec.Command(bin, args...)
	cmd.Env = cleanEnv()
	out, err := cmd.CombinedOutput()
	var ee *exec.ExitError
	switch {
	case errors.As(err, &ee):
		return result{string(out), ee.ExitCode()}
	case err != nil:
		t.Fatal(err)
	}
	return result{string(out), 0}
}

// cleanEnv keeps GONSUL_* settings of the caller out of the binary.
func cleanEnv() []string {
	var env []string
	for _, kv := range os.Environ() {
		if !strings.HasPrefix(kv, "GONSUL_") {
			env = append(env, kv)
		}
	}
	return env
}

type process struct {
	cmd *exec.Cmd
	mu  sync.Mutex
	out bytes.Buffer
}

func (p *process) Write(b []byte) (int, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.out.Write(b)
}

func (p *process) output() string {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.out.String()
}

// start runs gonsul in the background; stop sends SIGINT and returns the exit code.
func (e *env) start(extra ...string) *process {
	p := &process{cmd: exec.Command(bin, e.args(extra...)...)}
	p.cmd.Env = cleanEnv()
	p.cmd.Stdout, p.cmd.Stderr = p, p
	if err := p.cmd.Start(); err != nil {
		e.t.Fatal(err)
	}
	e.t.Cleanup(func() { _ = p.cmd.Process.Kill(); _ = p.cmd.Wait() })
	return p
}

func (p *process) stop(t *testing.T) int {
	t.Helper()
	if err := p.cmd.Process.Signal(os.Interrupt); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- p.cmd.Wait() }()
	select {
	case err := <-done:
		var ee *exec.ExitError
		if errors.As(err, &ee) {
			return ee.ExitCode()
		}
		return 0
	case <-time.After(15 * time.Second):
		t.Fatalf("gonsul did not stop after SIGINT\n%s", p.output())
		return -1
	}
}

func waitFor(t *testing.T, what string, cond func() bool) {
	t.Helper()
	for deadline := time.Now().Add(15 * time.Second); time.Now().Before(deadline); time.Sleep(200 * time.Millisecond) {
		if cond() {
			return
		}
	}
	t.Fatalf("timed out waiting for %s", what)
}

// --- Consul helpers ---

func consulDo(t *testing.T, method, path string, body io.Reader) *http.Response {
	t.Helper()
	req, err := http.NewRequest(method, consul+"/v1/kv/"+path, body)
	if err != nil {
		t.Fatal(err)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	return resp
}

// kv returns every key under the test prefix, relative to it, with decoded values.
func (e *env) kv() map[string]string {
	e.t.Helper()
	resp := consulDo(e.t, http.MethodGet, e.prefix+"/?recurse=true", nil)
	defer resp.Body.Close()
	kv := map[string]string{}
	if resp.StatusCode == http.StatusNotFound {
		return kv
	}
	var entries []struct{ Key, Value string }
	if err := json.NewDecoder(resp.Body).Decode(&entries); err != nil {
		e.t.Fatal(err)
	}
	for _, en := range entries {
		v, err := base64.StdEncoding.DecodeString(en.Value)
		if err != nil {
			e.t.Fatal(err)
		}
		kv[strings.TrimPrefix(en.Key, e.prefix+"/")] = string(v)
	}
	return kv
}

func (e *env) put(key, value string) {
	e.t.Helper()
	consulDo(e.t, http.MethodPut, e.prefix+"/"+key, strings.NewReader(value)).Body.Close()
}

func assertKV(t *testing.T, got, want map[string]string) {
	t.Helper()
	if len(got) != len(want) {
		t.Errorf("got %d keys, want %d\ngot:  %v\nwant: %v", len(got), len(want), got, want)
	}
	for k, v := range want {
		if got[k] != v {
			t.Errorf("key %q = %q, want %q", k, got[k], v)
		}
	}
}

func assertCode(t *testing.T, r result, want int) {
	t.Helper()
	if r.code != want {
		t.Fatalf("exit code %d, want %d\n%s", r.code, want, r.out)
	}
}

func assertContains(t *testing.T, out string, wants ...string) {
	t.Helper()
	for _, w := range wants {
		if !strings.Contains(out, w) {
			t.Errorf("output lacks %q\n%s", w, out)
		}
	}
}
