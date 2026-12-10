package app

import (
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/miniclip/gonsul/internal/config"
	"github.com/miniclip/gonsul/internal/util"
)

// Run syncs per cfg.Strategy. POLL and HOOK return only on error.
func Run(cfg config.Config, log *util.Logger, syncOnce func() error) error {
	log.PrintInfo("Starting in mode: " + cfg.Strategy)
	switch cfg.Strategy {
	case config.StrategyPoll:
		return poll(time.Duration(cfg.PollInterval)*time.Second, log, syncOnce)
	case config.StrategyHook:
		if err := http.ListenAndServe(":8000", hook(log, syncOnce)); err != nil {
			return util.Errorf(util.ErrorFailedHTTPServer, "Hook: %w", err)
		}
		return nil
	default:
		return syncOnce()
	}
}

// Refused deletes don't stop POLL, as the README documents.
func poll(interval time.Duration, log *util.Logger, syncOnce func() error) error {
	for i := 1; ; i++ {
		log.PrintDebug(fmt.Sprintf("POLL: performing iteration %d", i))
		var refused *util.DeletesRefused
		if err := syncOnce(); errors.As(err, &refused) {
			log.PrintError(err.Error())
		} else if err != nil {
			return err
		}
		time.Sleep(interval)
	}
}

func hook(log *util.Logger, syncOnce func() error) http.Handler {
	var running sync.Mutex
	mux := http.NewServeMux()
	mux.HandleFunc("/v1/run", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet {
			http.NotFound(w, r)
			return
		}
		running.Lock()
		defer running.Unlock()

		log.PrintInfo("HTTP Incoming connection from: " + r.RemoteAddr)
		if err := syncOnce(); err != nil {
			log.PrintError(err.Error())
			code := util.ExitCode(err)
			w.Header().Set("X-Gonsul-Error", strconv.Itoa(code))
			var refused *util.DeletesRefused
			if errors.As(err, &refused) {
				w.Header().Set("X-Gonsul-Delete-Paths", strings.Join(refused.Paths, ","))
			}
			w.WriteHeader(http.StatusServiceUnavailable)
			fmt.Fprintf(w, "Error: %d\n", code)
			return
		}
		fmt.Fprint(w, "Done")
	})
	return mux
}
