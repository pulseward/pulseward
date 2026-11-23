// Command pulseward runs the whole platform in one process: API, dashboard, ingestion,
// background work and every module.
package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/pulseward/pulseward/apps/server/core/audit"
	"github.com/pulseward/pulseward/apps/server/core/auth"
	"github.com/pulseward/pulseward/apps/server/core/mcp"
	"github.com/pulseward/pulseward/apps/server/core/notify"
	"github.com/pulseward/pulseward/apps/server/core/tenancy"
	"github.com/pulseward/pulseward/apps/server/internal/config"
	"github.com/pulseward/pulseward/apps/server/internal/db"
	"github.com/pulseward/pulseward/apps/server/internal/httpserver"
	"github.com/pulseward/pulseward/apps/server/internal/webui"
	"github.com/pulseward/pulseward/apps/server/kernel"
	errorsmodule "github.com/pulseward/pulseward/apps/server/modules/errors"
	"github.com/pulseward/pulseward/apps/server/modules/observe"
	"github.com/pulseward/pulseward/apps/server/modules/security"
	"github.com/pulseward/pulseward/apps/server/modules/uptime"
)

func main() {
	log := slog.New(slog.NewJSONHandler(os.Stdout, nil))
	if err := run(log); err != nil {
		log.Error("fatal", "err", err)
		os.Exit(1)
	}
}

func run(log *slog.Logger) error {
	// "pulseward migrate" creates the database if missing, applies all migrations and exits.
	migrateOnly := len(os.Args) > 1 && os.Args[1] == "migrate"
	if len(os.Args) > 1 && !migrateOnly {
		return fmt.Errorf("unknown command %q (usage: pulseward [migrate])", os.Args[1])
	}
	cfg, err := config.Load()
	if err != nil {
		return err
	}
	authCfg, err := auth.LoadConfig()
	if err != nil {
		return err
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	if migrateOnly {
		created, err := db.Create(ctx, cfg.DatabaseURL)
		if err != nil {
			return err
		}
		if created {
			log.Info("database created")
		}
	}
	pool, err := db.Open(ctx, cfg.DatabaseURL)
	if err != nil {
		return err
	}
	defer pool.Close()

	mux := http.NewServeMux()
	deps := kernel.Deps{Pool: pool, Log: log}
	aud := audit.New(deps)
	deps.Audit = aud
	ntf := notify.New(deps)
	deps.Notify = ntf
	p := kernel.NewPlatform(deps, mux)
	p.TrustProxy = cfg.TrustProxy

	ten := tenancy.New(deps, p.Perms)
	au := auth.New(deps, ten, authCfg)
	ten.SetDirectory(au)
	aud.SetDirectory(au)
	aud.SetMembers(ten.MembersSince)
	p.SetCore(au, ten, ten)
	errs := errorsmodule.New(deps)
	errs.SetCore(au, ten)
	sec := security.New(deps)
	sec.SetCore(au, ten)
	errs.SetProjects(ten)
	// MCP calls the API routes on this mux with the caller's API token.
	mc := mcp.New(deps, mcp.Config{BaseURL: authCfg.BaseURL, Handler: mux, Auth: au, Routes: p.Routes, Modules: p.Modules, Prompts: webui.FS})

	// Core modules first (product migrations may reference their tables), then product modules
	// in build order. Adding a module is one line here.
	if err := p.Add(
		au, ten, aud, ntf, mc,
		errs,
		observe.New(deps),
		sec,
		uptime.New(deps),
	); err != nil {
		return err
	}
	ten.SetModules(p.Modules())
	au.SetCatalog(p.Perms, p.Modules())
	if err := p.Migrate(ctx); err != nil {
		return err
	}
	if migrateOnly {
		log.Info("migrations applied")
		return nil
	}
	if err := p.Register(); err != nil {
		return err
	}

	srv := newServer(cfg.Addr, httpserver.New(log, pool, mux))
	errc := make(chan error, 2)
	go func() { errc <- srv.ListenAndServe() }()
	go func() {
		if err := p.Run(ctx); err != nil && !errors.Is(err, context.Canceled) {
			errc <- err
		}
	}()
	log.Info("listening", "addr", cfg.Addr)

	select {
	case err := <-errc:
		return err
	case <-ctx.Done():
	}
	log.Info("shutting down")
	shutdownCtx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	if err := srv.Shutdown(shutdownCtx); err != nil && !errors.Is(err, http.ErrServerClosed) {
		return err
	}
	return nil
}

// newServer serves HTTP/1.1 and cleartext HTTP/2 (h2c, prior knowledge), so gRPC clients such as
// OTLP/gRPC exporters reach the server directly; behind a TLS proxy, HTTP/2 comes via ALPN there.
func newServer(addr string, h http.Handler) *http.Server {
	srv := &http.Server{Addr: addr, Handler: h, ReadHeaderTimeout: 10 * time.Second, Protocols: new(http.Protocols)}
	srv.Protocols.SetHTTP1(true)
	srv.Protocols.SetUnencryptedHTTP2(true)
	return srv
}
