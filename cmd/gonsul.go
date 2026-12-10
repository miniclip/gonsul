package main

import (
	"fmt"
	"os"
	"os/signal"
	"sync"
	"syscall"

	"github.com/miniclip/gonsul/app"
	"github.com/miniclip/gonsul/internal/config"
	"github.com/miniclip/gonsul/internal/exporter"
	"github.com/miniclip/gonsul/internal/importer"
	"github.com/miniclip/gonsul/internal/util"
)

// Set by the Makefile with -ldflags -X.
var (
	version   string
	buildDate string
)

func main() {
	cfg, err := config.Load(os.Args[1:])
	if err != nil {
		util.NewLogger(util.LogLevelErr).PrintError(err.Error())
		os.Exit(util.ErrorBadParams)
	}
	if cfg.ShowVersion {
		fmt.Println("Gonsul version: " + version)
		fmt.Println("Build date: " + buildDate)
		return
	}

	log := util.NewLogger(cfg.LogLevel)

	// On SIGINT/SIGTERM, wait for any Consul writes in flight, then exit.
	var writing sync.Mutex
	signals := make(chan os.Signal, 1)
	signal.Notify(signals, syscall.SIGINT, syscall.SIGTERM)
	go func() {
		<-signals
		fmt.Print(" Interrupt received, waiting for work to finish... ")
		writing.Lock()
		fmt.Print(" Quitting!")
		os.Exit(0)
	}()

	imp := importer.New(cfg, log, &writing)
	err = app.Run(cfg, log, func() error {
		log.PrintDebug("Starting data retrieve from GIT")
		desired, err := exporter.Export(cfg, log)
		if err != nil {
			return err
		}
		log.PrintDebug("Starting data import to Consul")
		return imp.Sync(desired)
	})
	if err != nil {
		log.PrintError(err.Error())
		os.Exit(util.ExitCode(err))
	}
	log.PrintInfo("Quitting... bye.")
}
