package importer

import (
	"crypto/tls"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/miniclip/gonsul/internal/config"
	"github.com/miniclip/gonsul/internal/util"
)

// fakeConsul serves the two endpoints gonsul uses from an in-memory KV.
type fakeConsul struct {
	mu      sync.Mutex
	kv      map[string]string // raw values
	txns    []string          // raw /v1/txn payloads
	tokens  []string          // X-Consul-Token of every request
	failTxn int               // answer 500 to this transaction (1-based); 0 never
	srv     *httptest.Server
}

func newFakeConsul(t *testing.T, kv map[string]string) *fakeConsul {
	f := &fakeConsul{kv: kv}
	if f.kv == nil {
		f.kv = map[string]string{}
	}
	f.srv = httptest.NewServer(http.HandlerFunc(f.serve))
	t.Cleanup(f.srv.Close)
	return f
}

func (f *fakeConsul) serve(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.tokens = append(f.tokens, r.Header.Get("X-Consul-Token"))

	switch {
	case r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, "/v1/kv/") && r.URL.Query().Has("recurse"):
		prefix := strings.TrimPrefix(r.URL.Path, "/v1/kv/")
		var entries []map[string]string
		for _, k := range slices.Sorted(maps.Keys(f.kv)) {
			if strings.HasPrefix(k, prefix) {
				entries = append(entries, map[string]string{"Key": k, "Value": base64.StdEncoding.EncodeToString([]byte(f.kv[k]))})
			}
		}
		if entries == nil {
			http.NotFound(w, r)
			return
		}
		_ = json.NewEncoder(w).Encode(entries)

	case r.Method == http.MethodPut && r.URL.Path == "/v1/txn":
		body, _ := io.ReadAll(r.Body)
		f.txns = append(f.txns, string(body))
		if len(f.txns) == f.failTxn {
			http.Error(w, "boom", http.StatusInternalServerError)
			return
		}
		var ops []struct {
			KV struct{ Verb, Key, Value string }
		}
		if err := json.Unmarshal(body, &ops); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		for _, op := range ops {
			switch op.KV.Verb {
			case "set":
				v, _ := base64.StdEncoding.DecodeString(op.KV.Value)
				f.kv[op.KV.Key] = string(v)
			case "delete":
				delete(f.kv, op.KV.Key)
			}
		}

	default:
		http.Error(w, "unexpected "+r.Method+" "+r.URL.String(), http.StatusTeapot)
	}
}

func (f *fakeConsul) cfg(prefix, allowDeletes string) config.Config {
	return config.Config{ConsulURL: f.srv.URL, ConsulBasePath: prefix, AllowDeletes: allowDeletes, Timeout: 5}
}

func syncKV(cfg config.Config, desired map[string]string) error {
	im := New(cfg, util.NewLogger(util.LogLevelErr))
	p, err := im.Plan(desired)
	if err != nil {
		return err
	}
	return im.Apply(p)
}

func assertKV(t *testing.T, got, want map[string]string) {
	t.Helper()
	if !maps.Equal(got, want) {
		t.Errorf("kv = %v\nwant %v", got, want)
	}
}

func assertCode(t *testing.T, err error, code int) {
	t.Helper()
	if got := util.ExitCode(err); got != code {
		t.Fatalf("exit code %d (%v), want %d", got, err, code)
	}
}

func TestSync(t *testing.T) {
	live := map[string]string{"p/same": "1", "p/changed": "old", "p/gone": "x", "other/x": "untouched"}
	desired := map[string]string{"same": "1", "changed": "new", "added": "4"}

	for _, tc := range []struct {
		name, prefix, allowDeletes string
		want                       map[string]string
	}{
		{"deletes allowed", "p", config.DeletesAllow,
			map[string]string{"p/same": "1", "p/changed": "new", "p/added": "4", "other/x": "untouched"}},
		{"deletes skipped", "p", config.DeletesSkip,
			map[string]string{"p/same": "1", "p/changed": "new", "p/added": "4", "p/gone": "x", "other/x": "untouched"}},
		{"slashes around the prefix", "/p/", config.DeletesAllow,
			map[string]string{"p/same": "1", "p/changed": "new", "p/added": "4", "other/x": "untouched"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newFakeConsul(t, maps.Clone(live))
			assertCode(t, syncKV(f.cfg(tc.prefix, tc.allowDeletes), desired), 0)
			assertKV(t, f.kv, tc.want)
		})
	}

	t.Run("no prefix covers the whole KV", func(t *testing.T) {
		f := newFakeConsul(t, map[string]string{"a": "1", "b": "2"})
		assertCode(t, syncKV(f.cfg("", config.DeletesAllow), map[string]string{"a": "1"}), 0)
		assertKV(t, f.kv, map[string]string{"a": "1"})
	})

	t.Run("in sync writes nothing", func(t *testing.T) {
		f := newFakeConsul(t, map[string]string{"p/a": "1"})
		assertCode(t, syncKV(f.cfg("p", config.DeletesAllow), map[string]string{"a": "1"}), 0)
		if len(f.txns) != 0 {
			t.Errorf("sent %d transactions, want none", len(f.txns))
		}
	})

	t.Run("the prefix is escaped when listing", func(t *testing.T) {
		f := newFakeConsul(t, map[string]string{"aA/x": "1"})
		assertCode(t, syncKV(f.cfg("a%41", config.DeletesAllow), nil), 0)
		assertKV(t, f.kv, map[string]string{"aA/x": "1"})
	})

	t.Run("refused deletes write nothing", func(t *testing.T) {
		f := newFakeConsul(t, maps.Clone(live))
		err := syncKV(f.cfg("p", config.DeletesRefuse), desired)
		assertCode(t, err, util.ErrorDeleteNotAllowed)
		var refused *util.DeletesRefused
		if !errors.As(err, &refused) || !slices.Equal(refused.Paths, []string{"p/gone"}) {
			t.Errorf("refused = %v, want paths [p/gone]", err)
		}
		if len(f.txns) != 0 {
			t.Errorf("sent %d transactions, want none", len(f.txns))
		}
	})
}

// Consul's transaction API wants base64 values, no value on deletes, and ops sorted, deletes last.
func TestTransactionPayload(t *testing.T) {
	f := newFakeConsul(t, map[string]string{"p/z": "old", "p/gone": "x"})
	assertCode(t, syncKV(f.cfg("p", config.DeletesAllow), map[string]string{"z": "new", "a": "é"}), 0)
	want := `[{"KV":{"Verb":"set","Key":"p/a","Value":"w6k="}},` +
		`{"KV":{"Verb":"set","Key":"p/z","Value":"bmV3"}},` +
		`{"KV":{"Verb":"delete","Key":"p/gone"}}]`
	if len(f.txns) != 1 || f.txns[0] != want {
		t.Errorf("payload = %v\nwant [%s]", f.txns, want)
	}
}

func TestBatches(t *testing.T) {
	t.Run("at most 64 operations", func(t *testing.T) {
		desired := map[string]string{}
		for i := range 150 {
			desired[fmt.Sprint(i)] = "v"
		}
		f := newFakeConsul(t, nil)
		assertCode(t, syncKV(f.cfg("p", config.DeletesAllow), desired), 0)
		var sizes []int
		for _, txn := range f.txns {
			sizes = append(sizes, strings.Count(txn, `"Verb"`))
		}
		if !slices.Equal(sizes, []int{64, 64, 22}) {
			t.Errorf("transaction sizes %v, want [64 64 22]", sizes)
		}
		if len(f.kv) != 150 {
			t.Errorf("%d keys written, want 150", len(f.kv))
		}
	})

	t.Run("as full as maxTxnBytes allows", func(t *testing.T) {
		var ops []op
		for i := range 40 {
			ops = append(ops, op{kind: opInsert, key: fmt.Sprint(i), value: strings.Repeat("x", 1000*(i%17+1))})
		}
		txns := batches(ops)
		if got := slices.Concat(txns...); !slices.Equal(got, ops) {
			t.Fatal("batches lost or reordered ops")
		}
		size := func(txn []op) int { return len(payload(txn)) }
		for i, txn := range txns {
			if size(txn) > maxTxnBytes {
				t.Errorf("batch %d is %d bytes", i+1, size(txn))
			}
			if i+1 < len(txns) && len(txn) < maxTxnOps && size(append(slices.Clone(txn), txns[i+1][0])) <= maxTxnBytes {
				t.Errorf("batch %d could have held the next op", i+1)
			}
		}
	})

	t.Run("an op over the limit still goes alone", func(t *testing.T) {
		big := op{kind: opInsert, key: "big", value: strings.Repeat("x", maxTxnBytes)}
		txns := batches([]op{{kind: opInsert, key: "a", value: "eA=="}, big})
		if len(txns) != 2 || len(txns[0]) != 1 || txns[1][0].key != "big" {
			t.Errorf("batches = %d, want [a] then [big] with no empty batch", len(txns))
		}
	})
}

// Earlier batches stay applied when a later one fails (README, exit code 31).
func TestFailedTransaction(t *testing.T) {
	desired := map[string]string{}
	for i := range 100 {
		desired[fmt.Sprintf("%03d", i)] = "v"
	}
	f := newFakeConsul(t, nil)
	f.failTxn = 2
	err := syncKV(f.cfg("p", config.DeletesAllow), desired)
	assertCode(t, err, util.ErrorFailedConsulTxn)
	if !strings.Contains(err.Error(), "boom") || !strings.Contains(err.Error(), "Batch 2") {
		t.Errorf("error %q should carry Consul's reply and the batch", err)
	}
	if len(f.kv) != 64 {
		t.Errorf("%d keys written, want the first batch's 64", len(f.kv))
	}
}

func TestConsulErrors(t *testing.T) {
	for _, tc := range []struct {
		name    string
		handler http.HandlerFunc
		code    int
	}{
		{"error status", func(w http.ResponseWriter, r *http.Request) { http.Error(w, "no", http.StatusForbidden) }, util.ErrorFailedConsulConnection},
		{"not JSON", func(w http.ResponseWriter, r *http.Request) { fmt.Fprint(w, "<html>") }, util.ErrorFailedJsonDecode},
	} {
		t.Run(tc.name, func(t *testing.T) {
			srv := httptest.NewServer(tc.handler)
			defer srv.Close()
			_, err := New(config.Config{ConsulURL: srv.URL, Timeout: 5}, util.NewLogger(util.LogLevelErr)).Plan(nil)
			assertCode(t, err, tc.code)
		})
	}

	t.Run("unreachable", func(t *testing.T) {
		srv := httptest.NewServer(http.NotFoundHandler())
		srv.Close()
		_, err := New(config.Config{ConsulURL: srv.URL, Timeout: 5}, util.NewLogger(util.LogLevelErr)).Plan(nil)
		assertCode(t, err, util.ErrorFailedConsulConnection)
	})

	t.Run("timeout", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { time.Sleep(1500 * time.Millisecond) }))
		defer srv.Close()
		_, err := New(config.Config{ConsulURL: srv.URL, Timeout: 1}, util.NewLogger(util.LogLevelErr)).Plan(nil)
		assertCode(t, err, util.ErrorFailedConsulConnection)
	})
}

func TestRequests(t *testing.T) {
	t.Run("every request carries the ACL token", func(t *testing.T) {
		f := newFakeConsul(t, nil)
		cfg := f.cfg("p", config.DeletesAllow)
		cfg.ConsulACL = "secret-token"
		assertCode(t, syncKV(cfg, map[string]string{"a": "1"}), 0)
		if len(f.tokens) != 2 || slices.ContainsFunc(f.tokens, func(tok string) bool { return tok != "secret-token" }) {
			t.Errorf("tokens = %q, want secret-token on the GET and the PUT", f.tokens)
		}
	})

	t.Run("no token header without an ACL", func(t *testing.T) {
		f := newFakeConsul(t, nil)
		assertCode(t, syncKV(f.cfg("p", config.DeletesAllow), map[string]string{"a": "1"}), 0)
		if slices.ContainsFunc(f.tokens, func(tok string) bool { return tok != "" }) {
			t.Errorf("tokens = %q, want none", f.tokens)
		}
	})

	t.Run("trailing slash on the URL", func(t *testing.T) {
		f := newFakeConsul(t, nil)
		cfg := f.cfg("p", config.DeletesAllow)
		cfg.ConsulURL += "/"
		assertCode(t, syncKV(cfg, map[string]string{"a": "1"}), 0)
		assertKV(t, f.kv, map[string]string{"p/a": "1"})
	})

	t.Run("cfg.TLS is the client's TLS config", func(t *testing.T) {
		srv := httptest.NewTLSServer(http.NotFoundHandler())
		defer srv.Close()
		cfg := config.Config{ConsulURL: srv.URL, Timeout: 5, TLS: &tls.Config{}}
		_, err := New(cfg, util.NewLogger(util.LogLevelErr)).Plan(nil)
		assertCode(t, err, util.ErrorFailedConsulConnection) // self-signed: untrusted

		cfg.TLS.RootCAs = x509.NewCertPool()
		cfg.TLS.RootCAs.AddCert(srv.Certificate())
		_, err = New(cfg, util.NewLogger(util.LogLevelErr)).Plan(nil)
		assertCode(t, err, 0)
	})
}

func payload(txn []op) []byte {
	var parts []string
	for _, o := range txn {
		parts = append(parts, string(o.json()))
	}
	return []byte("[" + strings.Join(parts, ",") + "]")
}
