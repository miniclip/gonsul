package app

import (
	"net"
	"net/http"
	"net/http/httptest"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/miniclip/gonsul/internal/config"
	"github.com/miniclip/gonsul/internal/util"
)

var log = util.NewLogger(0)

var (
	refused = &util.Error{Code: util.ErrorDeleteNotAllowed, Err: &util.DeletesRefused{Paths: []string{"a", "b"}}}
	failed  = util.Errorf(util.ErrorFailedConsulTxn, "boom")
)

func TestRunSyncsOnce(t *testing.T) {
	for _, strategy := range []string{config.StrategyOnce, config.StrategyDry} {
		for _, want := range []error{nil, failed} {
			calls := 0
			err := Run(config.Config{Strategy: strategy}, log, func() error { calls++; return want })
			if calls != 1 || err != want {
				t.Errorf("%s: %d syncs, error %v; want 1, %v", strategy, calls, err, want)
			}
		}
	}
}

// README: refused deletes don't stop POLL; any other error does.
func TestPoll(t *testing.T) {
	results := []error{nil, refused, refused, failed, nil}
	calls := 0
	err := poll(0, log, func() error { calls++; return results[calls-1] })
	if err != failed || calls != 4 {
		t.Errorf("poll stopped after %d syncs with %v; want 4 and the failure", calls, err)
	}
}

func TestPollWaitsTheInterval(t *testing.T) {
	var times []time.Time
	_ = poll(50*time.Millisecond, log, func() error {
		times = append(times, time.Now())
		if len(times) == 3 {
			return failed
		}
		return nil
	})
	for i := 1; i < len(times); i++ {
		if gap := times[i].Sub(times[i-1]); gap < 50*time.Millisecond {
			t.Errorf("sync %d came %v after the previous one", i+1, gap)
		}
	}
}

func TestHook(t *testing.T) {
	for _, tc := range []struct {
		name, method, path string
		result             error
		status             int
		body, code, paths  string
	}{
		{"sync", http.MethodGet, "/v1/run", nil, http.StatusOK, "Done", "", ""},
		{"failed sync", http.MethodGet, "/v1/run", failed, http.StatusServiceUnavailable, "Error: 31\n", "31", ""},
		{"refused deletes", http.MethodGet, "/v1/run", refused, http.StatusServiceUnavailable, "Error: 10\n", "10", "a,b"},
		{"not a GET", http.MethodPost, "/v1/run", nil, http.StatusNotFound, "", "", ""},
		{"other path", http.MethodGet, "/", nil, http.StatusNotFound, "", "", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			calls := 0
			rec := httptest.NewRecorder()
			hook(log, func() error { calls++; return tc.result }).ServeHTTP(rec, httptest.NewRequest(tc.method, tc.path, nil))

			if rec.Code != tc.status {
				t.Errorf("status %d, want %d", rec.Code, tc.status)
			}
			if tc.body != "" && rec.Body.String() != tc.body {
				t.Errorf("body %q, want %q", rec.Body.String(), tc.body)
			}
			if got := rec.Header().Get("X-Gonsul-Error"); got != tc.code {
				t.Errorf("X-Gonsul-Error %q, want %q", got, tc.code)
			}
			if got := rec.Header().Get("X-Gonsul-Delete-Paths"); got != tc.paths {
				t.Errorf("X-Gonsul-Delete-Paths %q, want %q", got, tc.paths)
			}
			if wantCalls := map[bool]int{true: 1, false: 0}[tc.status != http.StatusNotFound]; calls != wantCalls {
				t.Errorf("%d syncs, want %d", calls, wantCalls)
			}
		})
	}
}

// README: the hook processes one request at a time to avoid concurrent writes.
func TestHookRunsOneSyncAtATime(t *testing.T) {
	var running, most atomic.Int32
	h := hook(log, func() error {
		n := running.Add(1)
		for m := most.Load(); n > m && !most.CompareAndSwap(m, n); m = most.Load() {
		}
		time.Sleep(10 * time.Millisecond)
		running.Add(-1)
		return nil
	})

	var wg sync.WaitGroup
	for range 8 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			h.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/v1/run", nil))
		}()
	}
	wg.Wait()
	if most.Load() != 1 {
		t.Errorf("%d syncs ran at once, want 1", most.Load())
	}
}

func TestRunHookFailsWithoutItsPort(t *testing.T) {
	l, err := (&net.ListenConfig{}).Listen(t.Context(), "tcp", ":8000")
	if err != nil {
		t.Skip("port 8000 is taken by something else:", err)
	}
	defer l.Close()
	err = Run(config.Config{Strategy: config.StrategyHook}, log, func() error { return nil })
	if code := util.ExitCode(err); code != util.ErrorFailedHTTPServer {
		t.Errorf("exit code %d (%v), want %d", code, err, util.ErrorFailedHTTPServer)
	}
}
