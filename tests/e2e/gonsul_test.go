//go:build e2e

package e2e

import (
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"
)

var mixedFiles = map[string]string{
	"app/config.json":   `{"a": "1", "nested": {"b": true, "n": 2.5, "none": null}}`,
	"app/settings.yaml": "x: hello\nport: 7777\nlist: [1, 2]\n",
	"app/plain.txt":     "text",
	"app/conf.ini":      "k=v",
	"app/ignored.md":    "not an input extension",
}

func TestOnceExpandsAndSyncs(t *testing.T) {
	e := setup(t, mixedFiles)
	args := []string{"--expand-json", "--expand-yaml", "--input-ext=json,yaml,txt,ini"}

	r := e.gonsul(args...)
	assertCode(t, r, 0)
	assertContains(t, r.out, "Finished: 8 Inserts, 0 Updates 0 Deletes")
	assertKV(t, e.kv(), map[string]string{
		"app/config/a":        "1",
		"app/config/nested/b": "true",
		"app/config/nested/n": "2.5",
		"app/settings/x":      "hello",
		"app/settings/port":   "7777",
		"app/settings/list":   "[1 2]",
		"app/plain":           "text",
		"app/conf":            "k=v",
	})

	r = e.gonsul(args...)
	assertCode(t, r, 0)
	assertContains(t, r.out, "No operations to process, all synced")
}

func TestStoresWholeFilesWithoutExpand(t *testing.T) {
	e := setup(t, mixedFiles)
	assertCode(t, e.gonsul("--input-ext=json,yaml,txt"), 0)
	assertKV(t, e.kv(), map[string]string{
		"app/config":   mixedFiles["app/config.json"],
		"app/settings": mixedFiles["app/settings.yaml"],
		"app/plain":    "text",
	})
}

func TestKeepExt(t *testing.T) {
	e := setup(t, map[string]string{"a.txt": "1", "dir/b.json": `{"k":"v"}`})
	assertCode(t, e.gonsul("--keep-ext", "--input-ext=txt,json"), 0)
	assertKV(t, e.kv(), map[string]string{"a.txt": "1", "dir/b.json": `{"k":"v"}`})
}

func TestRepoBasePath(t *testing.T) {
	e := setup(t, map[string]string{"dev/a.txt": "dev", "prod/a.txt": "prod"})
	assertCode(t, e.gonsul("--repo-base-path=prod"), 0)
	assertKV(t, e.kv(), map[string]string{"a": "prod"})
}

func TestInvalidFilesFail(t *testing.T) {
	for _, file := range []string{"bad.json", "bad.yaml"} {
		t.Run(file, func(t *testing.T) {
			e := setup(t, map[string]string{file: "{ [", "ok.txt": "1"})
			assertCode(t, e.gonsul("--input-ext=json,yaml,txt"), 51)
			assertKV(t, e.kv(), map[string]string{})
		})
	}
}

func TestDeletes(t *testing.T) {
	e := setup(t, map[string]string{"keep.txt": "1", "gone.txt": "2", "change.txt": "old"})
	assertCode(t, e.gonsul(), 0)
	e.repo.remove("gone.txt")
	e.repo.commit(map[string]string{"change.txt": "new"})

	// Default --allow-deletes=false refuses the whole sync, update included.
	r := e.gonsul()
	assertCode(t, r, 10)
	assertContains(t, r.out, e.prefix+"/gone")
	assertKV(t, e.kv(), map[string]string{"keep": "1", "gone": "2", "change": "old"})

	assertCode(t, e.gonsul("--allow-deletes=skip"), 0)
	assertKV(t, e.kv(), map[string]string{"keep": "1", "gone": "2", "change": "new"})

	e.put("manual", "added outside git")
	r = e.gonsul("--allow-deletes=true")
	assertCode(t, r, 0)
	assertContains(t, r.out, "Finished: 0 Inserts, 0 Updates 2 Deletes")
	assertKV(t, e.kv(), map[string]string{"keep": "1", "change": "new"})
}

func TestEmptiedFileDeletesKey(t *testing.T) {
	for file, emptied := range map[string]string{"a.txt": "", "a.json": "\n", "a.yaml": "  \n"} {
		t.Run(file, func(t *testing.T) {
			e := setup(t, map[string]string{file: `{"k": "v"}`, "b.txt": "2"})
			assertCode(t, e.gonsul("--input-ext=txt,json,yaml"), 0)
			e.repo.commit(map[string]string{file: emptied})
			assertCode(t, e.gonsul("--input-ext=txt,json,yaml", "--allow-deletes=true"), 0)
			assertKV(t, e.kv(), map[string]string{"b": "2"})
		})
	}
}

func TestBasePathSlashes(t *testing.T) {
	e := setup(t, map[string]string{"a.txt": "1"})
	assertCode(t, e.gonsul("--consul-base-path=/"+e.prefix+"/"), 0)
	assertKV(t, e.kv(), map[string]string{"a": "1"})
	r := e.gonsul("--consul-base-path=/"+e.prefix+"/", "--allow-deletes=true")
	assertCode(t, r, 0)
	assertContains(t, r.out, "No operations to process, all synced")
}

func TestValues(t *testing.T) {
	e := setup(t, map[string]string{
		"n.json":    `{"big": 1000000, "small": 0.000001, "id": 9007199254740993, "ratio": 1.10, "empty": ""}`,
		"list.json": `[1, 2]`,
		"y.yml":     "ports: {80: http}\nmode: 0644\nzip: 02134\nd: 2024-01-01\nhex: 0x1F\nver: 1.10\nnone: ~\n",
		"m.yml":     "base: &b {x: 1}\nderived:\n  <<: *b\n  y: 2\n",
	})
	assertCode(t, e.gonsul("--expand-json", "--expand-yaml", "--input-ext=json,yml"), 0)
	assertKV(t, e.kv(), map[string]string{
		"n/big":       "1000000",
		"n/small":     "0.000001",
		"n/id":        "9007199254740993",
		"n/ratio":     "1.10",
		"list":        "[1 2]",
		"y/ports/80":  "http",
		"y/mode":      "0644",
		"y/zip":       "02134",
		"y/d":         "2024-01-01",
		"y/hex":       "0x1F",
		"y/ver":       "1.10",
		"m/base/x":    "1",
		"m/derived/x": "1",
		"m/derived/y": "2",
	})
}

func TestDryRunWritesNothing(t *testing.T) {
	e := setup(t, map[string]string{"a.txt": "1"})
	r := e.gonsul("--strategy=DRYRUN")
	assertCode(t, r, 0)
	assertContains(t, r.out, "INSERT", e.prefix+"/a")
	assertKV(t, e.kv(), map[string]string{})
}

func TestSecrets(t *testing.T) {
	e := setup(t, map[string]string{"db.txt": "pass={{PASS}}"})
	dir := t.TempDir()
	writeFiles(t, dir, map[string]string{"secrets.json": `{"PASS": "s3cret"}`})
	assertCode(t, e.gonsul("--secrets-file="+filepath.Join(dir, "secrets.json")), 0)
	assertKV(t, e.kv(), map[string]string{"db": "pass=s3cret"})
}

// A relative --secrets-file lives in the repo: it's read after cloning and never synced.
func TestSecretsFileInRepo(t *testing.T) {
	e := setup(t, map[string]string{"db.txt": "pass={{{PASS}}}", "secrets.json": `{"PASS": "s&cret"}`})
	assertCode(t, e.gonsul("--secrets-file=secrets.json"), 0)
	assertKV(t, e.kv(), map[string]string{"db": "pass=s&cret"})
}

// What's validated must be what's written: secrets are rendered before validation.
func TestSecretsBreakingJSONFail(t *testing.T) {
	e := setup(t, map[string]string{"a.json": `{"p": "{{{P}}}"}`, "secrets.json": `{"P": "pa\\ss\"word"}`})
	assertCode(t, e.gonsul("--secrets-file=secrets.json"), 51)
	assertKV(t, e.kv(), map[string]string{})

	assertCode(t, e.gonsul("--secrets-file=secrets.json", "--expand-json"), 0)
	assertKV(t, e.kv(), map[string]string{"a/p": `pa\ss"word`})
}

// mustache partials would read any file on the host into Consul.
func TestPartialsRejected(t *testing.T) {
	e := setup(t, map[string]string{"leak.txt": "{{> /etc/hosts}}", "secrets.json": `{}`})
	assertCode(t, e.gonsul("--secrets-file=secrets.json"), 70)
	assertKV(t, e.kv(), map[string]string{})
}

// .git/config can hold the repo URL's credentials; extension lists are trimmed.
func TestGitDirNeverSynced(t *testing.T) {
	e := setup(t, map[string]string{"a.txt": "1", "b.json": `{}`})
	assertCode(t, e.gonsul("--input-ext= json, txt,"), 0)
	assertKV(t, e.kv(), map[string]string{"a": "1", "b": "{}"})
}

func TestMissingSecretFails(t *testing.T) {
	e := setup(t, map[string]string{"db.txt": "pass={{{NOPE}}}"})
	dir := t.TempDir()
	writeFiles(t, dir, map[string]string{"secrets.json": `{"PASS": "s3cret"}`})
	assertCode(t, e.gonsul("--secrets-file="+filepath.Join(dir, "secrets.json")), 70)
	assertKV(t, e.kv(), map[string]string{})
}

func TestRemoteName(t *testing.T) {
	e := setup(t, map[string]string{"a.txt": "1"})
	assertCode(t, e.gonsul("--repo-remote-name=upstream"), 0)
	assertKV(t, e.kv(), map[string]string{"a": "1"})
}

func TestLocalDirWithoutClone(t *testing.T) {
	e := setup(t, nil)
	dir := t.TempDir()
	writeFiles(t, dir, map[string]string{"a.txt": "1"})
	r := run(t, "--repo-root="+dir, "--consul-url="+consul, "--consul-base-path="+e.prefix)
	assertCode(t, r, 0)
	assertKV(t, e.kv(), map[string]string{"a": "1"})
}

func TestBranchAndFetch(t *testing.T) {
	e := setup(t, map[string]string{"a.txt": "master"})
	e.repo.git("checkout", "-q", "-b", "feature")
	e.repo.commit(map[string]string{"a.txt": "feature"})

	assertCode(t, e.gonsul("--repo-branch=feature"), 0)
	assertKV(t, e.kv(), map[string]string{"a": "feature"})

	// A second run reuses the clone and must fetch the new commit.
	e.repo.commit(map[string]string{"a.txt": "feature2"})
	assertCode(t, e.gonsul("--repo-branch=feature"), 0)
	assertKV(t, e.kv(), map[string]string{"a": "feature2"})

	assertCode(t, e.gonsul(), 0)
	assertKV(t, e.kv(), map[string]string{"a": "master"})
}

func TestRepoRootOfAnotherRemoteFails(t *testing.T) {
	e := setup(t, map[string]string{"a.txt": "1"})
	assertCode(t, e.gonsul(), 0)
	other := newRepo(t, map[string]string{"a.txt": "2"})
	r := run(t, "--repo-url="+other.url(), "--repo-root="+e.root, "--consul-url="+consul, "--consul-base-path="+e.prefix)
	assertCode(t, r, 60)
	assertKV(t, e.kv(), map[string]string{"a": "1"})
}

func TestBadParams(t *testing.T) {
	e := setup(t, map[string]string{"a.txt": "1"})
	for name, args := range map[string][]string{
		"no consul url":     {"--repo-root=" + t.TempDir()},
		"bad strategy":      e.args("--strategy=NOPE"),
		"bad allow-deletes": e.args("--allow-deletes=maybe"),
		"bad log level":     e.args("--log-level=LOUD"),
		"missing secrets":   e.args("--secrets-file=/nonexistent/secrets.json"),
		"cert without key":  e.args("--consul-cert-file=/nonexistent/cert.pem"),
		"unknown flag":      e.args("--no-such-flag"),
		"malformed value":   e.args("--poll-interval=5s"),
	} {
		t.Run(name, func(t *testing.T) { assertCode(t, run(t, args...), 20) })
	}
}

func TestConsulUnreachable(t *testing.T) {
	e := setup(t, map[string]string{"a.txt": "1"})
	r := run(t, "--repo-url="+e.repo.url(), "--repo-root="+e.root, "--consul-url=http://127.0.0.1:1")
	assertCode(t, r, 30)
}

func TestHelp(t *testing.T) {
	assertCode(t, run(t, "-h"), 0)
}

func TestVersion(t *testing.T) {
	r := run(t, "-v")
	assertCode(t, r, 0)
	assertContains(t, r.out, "Gonsul version:")
}

// The table's BATCH and OP INDEX columns must match the transactions actually sent.
func TestBatches(t *testing.T) {
	t.Run("64 operations per transaction", func(t *testing.T) {
		files, want := map[string]string{}, map[string]string{}
		for i := 0; i < 150; i++ {
			k := "k" + strconv.Itoa(i)
			files[k+".txt"], want[k] = "v", "v"
		}
		e := setup(t, files)
		r := e.gonsul()
		assertCode(t, r, 0)
		assertTableRow(t, r.out, 3, 21)
		assertContains(t, r.out, "Batch: 3")
		if strings.Contains(r.out, "Batch: 4") {
			t.Errorf("more than 3 batches\n%s", r.out)
		}
		assertKV(t, e.kv(), want)
	})

	t.Run("500KB per transaction", func(t *testing.T) {
		big := strings.Repeat("x", 200_000) // ~267KB base64: two don't fit in one transaction
		e := setup(t, map[string]string{"a.txt": big, "b.txt": big, "c.txt": big})
		r := e.gonsul()
		assertCode(t, r, 0)
		assertTableRow(t, r.out, 3, 0)
		assertKV(t, e.kv(), map[string]string{"a": big, "b": big, "c": big})
	})
}

func assertTableRow(t *testing.T, out string, batch, opIndex int) {
	t.Helper()
	row := regexp.MustCompile(`\|\s+` + strconv.Itoa(batch) + `\s+\|\s+` + strconv.Itoa(opIndex) + `\s+\|`)
	if !row.MatchString(out) {
		t.Errorf("no table row for batch %d op %d\n%s", batch, opIndex, out)
	}
}

func TestHook(t *testing.T) {
	e := setup(t, map[string]string{"a.txt": "1", "b.txt": "2"})
	p := e.start("--strategy=HOOK")
	waitFor(t, "hook server on "+hook, func() bool {
		c, err := net.Dial("tcp", hook)
		if err == nil {
			c.Close()
		}
		return err == nil
	})
	url := "http://" + hook + "/v1/run"

	resp, body := request(t, http.MethodGet, url)
	if resp.StatusCode != http.StatusOK || body != "Done" {
		t.Fatalf("GET: %d %q\n%s", resp.StatusCode, body, p.output())
	}
	assertKV(t, e.kv(), map[string]string{"a": "1", "b": "2"})

	if resp, _ := request(t, http.MethodPost, url); resp.StatusCode != http.StatusNotFound {
		t.Errorf("POST: %d, want 404", resp.StatusCode)
	}

	e.repo.remove("b.txt")
	resp, body = request(t, http.MethodGet, url)
	if resp.StatusCode != http.StatusServiceUnavailable || !strings.Contains(body, "Error: 10") {
		t.Errorf("refused deletes: %d %q", resp.StatusCode, body)
	}
	if got := resp.Header.Get("X-Gonsul-Error"); got != "10" {
		t.Errorf("X-Gonsul-Error = %q, want 10", got)
	}
	if got := resp.Header.Get("X-Gonsul-Delete-Paths"); got != e.prefix+"/b" {
		t.Errorf("X-Gonsul-Delete-Paths = %q, want %s/b", got, e.prefix)
	}
	assertKV(t, e.kv(), map[string]string{"a": "1", "b": "2"})

	if code := p.stop(t); code != 0 {
		t.Errorf("exit code %d after SIGINT\n%s", code, p.output())
	}
}

func request(t *testing.T, method, url string) (*http.Response, string) {
	t.Helper()
	req, err := http.NewRequest(method, url, nil)
	if err != nil {
		t.Fatal(err)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return resp, string(b)
}

func TestPoll(t *testing.T) {
	e := setup(t, map[string]string{"a.txt": "1"})
	p := e.start("--strategy=POLL", "--poll-interval=1")
	waitFor(t, "first sync", func() bool { return e.kv()["a"] == "1" })
	e.repo.commit(map[string]string{"a.txt": "2"})
	waitFor(t, "poll to pick up the change", func() bool { return e.kv()["a"] == "2" })
	if code := p.stop(t); code != 0 {
		t.Errorf("exit code %d after SIGINT\n%s", code, p.output())
	}
}

// Flags can also come from GONSUL_* env vars and --config; the command line wins.
func TestEnvAndConfigFile(t *testing.T) {
	e := setup(t, map[string]string{"a.txt": "1", "b.json": `{"k": "v"}`})
	dir := t.TempDir()
	writeFiles(t, dir, map[string]string{"gonsul.conf": "# comment\nrepo-url " + e.repo.url() + "\nrepo-root=" + e.root + "\ninput-ext txt\n"})

	cmd := exec.Command(bin, "--config="+filepath.Join(dir, "gonsul.conf"), "--input-ext=txt,json")
	cmd.Env = append(cleanEnv(), "GONSUL_CONSUL_URL="+consul, "GONSUL_CONSUL_BASE_PATH="+e.prefix, "GONSUL_EXPAND_JSON=true")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	assertKV(t, e.kv(), map[string]string{"a": "1", "b/k": "v"})
}

// README: in POLL mode refused deletes are logged and polling carries on.
func TestPollKeepsGoingOnRefusedDeletes(t *testing.T) {
	e := setup(t, map[string]string{"a.txt": "1", "b.txt": "2"})
	assertCode(t, e.gonsul(), 0)
	e.repo.remove("b.txt")
	e.repo.commit(map[string]string{"a.txt": "changed"})

	p := e.start("--strategy=POLL", "--poll-interval=1")
	waitFor(t, "refused deletes to be logged twice", func() bool {
		return strings.Count(p.output(), "Would delete: "+e.prefix+"/b") >= 2
	})
	assertKV(t, e.kv(), map[string]string{"a": "1", "b": "2"})
	if code := p.stop(t); code != 0 {
		t.Errorf("exit code %d after SIGINT\n%s", code, p.output())
	}
}

// Reading nothing must not turn into deleting everything.
func TestUnreadableRepoFailsInsteadOfDeleting(t *testing.T) {
	t.Run("missing base path", func(t *testing.T) {
		e := setup(t, map[string]string{"a.txt": "1"})
		assertCode(t, e.gonsul(), 0)
		assertCode(t, e.gonsul("--allow-deletes=true", "--repo-base-path=missing"), 60)
		assertKV(t, e.kv(), map[string]string{"a": "1"})
	})

	t.Run("unreadable file", func(t *testing.T) {
		e := setup(t, nil)
		dir := t.TempDir()
		writeFiles(t, dir, map[string]string{"a.txt": "1", "b.txt": "2"})
		args := []string{"--repo-root=" + dir, "--consul-url=" + consul, "--consul-base-path=" + e.prefix, "--allow-deletes=true"}
		assertCode(t, run(t, args...), 0)
		if err := os.Chmod(filepath.Join(dir, "b.txt"), 0); err != nil {
			t.Fatal(err)
		}
		assertCode(t, run(t, args...), 60)
		assertKV(t, e.kv(), map[string]string{"a": "1", "b": "2"})
	})
}

// Followed, a symlink reads outside the repository; skipped, its keys would be deleted.
func TestSymlinksFail(t *testing.T) {
	t.Run("file", func(t *testing.T) {
		e := setup(t, map[string]string{"a.txt": "1"})
		e.repo.symlink(".git/config", "gitcfg.ini")
		assertCode(t, e.gonsul("--input-ext=txt,ini"), 60)
		assertKV(t, e.kv(), map[string]string{})
	})

	t.Run("base path inside the repository", func(t *testing.T) {
		e := setup(t, map[string]string{"real/a.txt": "1"})
		e.repo.symlink("real", "configs")
		assertCode(t, e.gonsul("--repo-base-path=configs"), 0)
		assertKV(t, e.kv(), map[string]string{"a": "1"})
	})

	t.Run("parent of the base path leaving the repository", func(t *testing.T) {
		e := setup(t, map[string]string{"a.txt": "1"})
		writeFiles(t, filepath.Join(filepath.Dir(e.root), "outside"), map[string]string{"prod/leak.txt": "secret"})
		e.repo.symlink("../outside", "cfg")
		assertCode(t, e.gonsul("--repo-base-path=cfg/prod"), 60)
		assertKV(t, e.kv(), map[string]string{})
	})
}

func TestSubmoduleUpdates(t *testing.T) {
	sub := newRepo(t, map[string]string{"s.txt": "v1"})
	e := setup(t, map[string]string{"a.txt": "1"})
	e.repo.git("-c", "protocol.file.allow=always", "submodule", "add", "-q", sub.dir, "sub")
	e.repo.commit(nil)
	assertCode(t, e.gonsul(), 0)
	assertKV(t, e.kv(), map[string]string{"a": "1", "sub/s": "v1"})

	sub.commit(map[string]string{"s.txt": "v2"})
	e.repo.git("-c", "protocol.file.allow=always", "submodule", "update", "-q", "--remote")
	e.repo.commit(nil)
	assertCode(t, e.gonsul(), 0)
	assertKV(t, e.kv(), map[string]string{"a": "1", "sub/s": "v2"})
}

func TestMultiDocumentYAML(t *testing.T) {
	e := setup(t, map[string]string{"m.yaml": "a: 1\n---\nb: 2\n"})
	assertCode(t, e.gonsul("--input-ext=yaml", "--expand-yaml"), 51)
	assertCode(t, e.gonsul("--input-ext=yaml"), 0)
	assertKV(t, e.kv(), map[string]string{"m": "a: 1\n---\nb: 2\n"})
}
