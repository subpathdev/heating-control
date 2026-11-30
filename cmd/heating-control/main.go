// Command heating-control serves the phone page for the heating.
//
//	heating-control [-config file]                 serves the page (the default)
//	heating-control [-config file] backup <file>   copies the database while it runs
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"log"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/subpathdev/heating-control/internal/config"
	"github.com/subpathdev/heating-control/internal/controller"
	"github.com/subpathdev/heating-control/internal/health"
	"github.com/subpathdev/heating-control/internal/metrics"
	"github.com/subpathdev/heating-control/internal/mqtt"
	"github.com/subpathdev/heating-control/internal/sqlite"
	"github.com/subpathdev/heating-control/internal/web"
)

// version is set at build time.
var version = "dev"

// app holds what every command needs.
type app struct {
	cfg *config.Config
	db  sqlite.DB
}

func main() {
	configPath := flag.String("config", "/etc/heating-control/config.yaml", "path to the config file")
	flag.Usage = func() {
		_, _ = fmt.Fprintf(flag.CommandLine.Output(), "usage: %s [-config file] [serve | backup <file>]\n", os.Args[0])
		flag.PrintDefaults()
	}
	flag.Parse()

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	if err := run(ctx, *configPath, flag.Args()); err != nil {
		log.Fatal(err)
	}
}

func run(ctx context.Context, configPath string, args []string) error {
	cfg, err := config.Load(configPath)
	if err != nil {
		return fmt.Errorf("config: %w", err)
	}
	db, err := sqlite.Open(ctx, cfg.DataDir)
	if err != nil {
		return err
	}
	a := &app{cfg: cfg, db: db}
	defer func() {
		if err := db.Close(); err != nil {
			log.Printf("close database: %v", err)
		}
	}()

	switch {
	case len(args) == 0 || len(args) == 1 && args[0] == "serve":
		return a.serve(ctx)
	case len(args) == 2 && args[0] == "backup":
		return a.backup(ctx, args[1])
	default:
		flag.Usage()
		return fmt.Errorf("unknown command %q", args)
	}
}

// backup writes a consistent copy of the database to path, which must not
// exist. It can run next to a serving instance.
func (a *app) backup(ctx context.Context, path string) error {
	if err := a.db.Backup(ctx, path); err != nil {
		return fmt.Errorf("backup to %s: %w", path, err)
	}
	log.Printf("database copied to %s", path)
	return nil
}

// serve runs the page, the API and the controller until ctx is done.
func (a *app) serve(ctx context.Context) error {
	client := mqtt.New(a.cfg)
	m := metrics.New(version)
	// Loaded before anything is sent, so a saved airing carries on.
	ctrl, err := controller.New(ctx, a.cfg, m.Thermostat(client), a.db)
	if err != nil {
		return err
	}
	client.Start(ctrl)
	defer client.Close()

	checker := client.Checker()
	m.AddChecker(checker)
	m.AddRooms(ctrl)

	mux := http.NewServeMux()
	health.Register(mux, version, checker)
	mux.Handle("GET /metrics", m.Handler())
	// Probes and scrapes use the pod's IP and stay outside the page's checks.
	mux.Handle("/", web.Handler(ctrl, checker, a.cfg.AllowedHosts))

	srv := &http.Server{
		Addr:              ":8080",
		Handler:           mux,
		ReadHeaderTimeout: 5 * time.Second,
	}
	controllerDone := make(chan struct{})
	go func() {
		defer close(controllerDone)
		ctrl.Run(ctx)
	}()

	shutdownDone := make(chan struct{})
	go func() {
		defer close(shutdownDone)
		<-ctx.Done()
		shutdown, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if err := srv.Shutdown(shutdown); err != nil {
			log.Printf("shutdown: %v", err)
		}
	}()

	log.Printf("heating-control %s listening on %s", version, srv.Addr)
	if err := srv.ListenAndServe(); !errors.Is(err, http.ErrServerClosed) {
		return err
	}
	// ListenAndServe returns as soon as Shutdown starts, so let requests finish,
	// and the controller stop before the database closes.
	<-shutdownDone
	<-controllerDone
	return nil
}
