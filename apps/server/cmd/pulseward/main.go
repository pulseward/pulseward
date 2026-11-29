// SPDX-License-Identifier: AGPL-3.0-only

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
	"github.com/pulseward/pulseward/apps/server/core/mail"
	"github.com/pulseward/pulseward/apps/server/core/mcp"
	"github.com/pulseward/pulseward/apps/server/core/notify"
	"github.com/pulseward/pulseward/apps/server/core/tenancy"
	"github.com/pulseward/pulseward/apps/server/core/usage"
	"github.com/pulseward/pulseward/apps/server/internal/clientinfo"
	"github.com/pulseward/pulseward/apps/server/internal/config"
	"github.com/pulseward/pulseward/apps/server/internal/db"
	"github.com/pulseward/pulseward/apps/server/internal/httpserver"
	"github.com/pulseward/pulseward/apps/server/internal/update"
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
	if len(os.Args) > 1 && os.Args[1] == "version" {
		fmt.Println(config.Version)
		return nil
	}
	// "pulseward migrate" creates the database if missing, applies all migrations and exits.
	migrateOnly := len(os.Args) > 1 && os.Args[1] == "migrate"
	// "pulseward admin reset|promote <email>" recovers instance access from the server's shell.
	adminCmd := len(os.Args) > 1 && os.Args[1] == "admin"
	if adminCmd && (len(os.Args) != 4 || (os.Args[2] != "reset" && os.Args[2] != "promote")) {
		return errors.New("usage: pulseward admin reset <email> (prints a one-time password reset link and turns two-factor authentication off) | pulseward admin promote <email> (makes the user an instance admin)")
	}
	if len(os.Args) > 1 && !migrateOnly && !adminCmd {
		return fmt.Errorf("unknown command %q (usage: pulseward [migrate|version|admin])", os.Args[1])
	}
	cfg, err := config.Load()
	if err != nil {
		return err
	}
	authCfg, err := auth.LoadConfig()
	if err != nil {
		return err
	}
	mailCfg, err := mail.LoadConfig()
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
	ml := mail.New(deps, mailCfg)
	deps.Mail = ml
	aud := audit.New(deps)
	deps.Audit = aud
	ntf := notify.New(deps)
	ntf.SetMail(ml)
	deps.Notify = ntf
	use := usage.New(deps)
	deps.Usage = use
	p := kernel.NewPlatform(deps, mux)
	p.TrustProxy = cfg.TrustProxy

	ten := tenancy.New(deps, p.Perms)
	au := auth.New(deps, ten, authCfg)
	au.SetMail(ml)
	ten.SetDirectory(au)
	aud.SetDirectory(au)
	aud.SetMembers(ten.MembersSince)
	p.SetCore(au, ten, ten)
	use.SetTenancy(ten)
	errs := errorsmodule.New(deps)
	errs.SetCore(au, ten)
	sec := security.New(deps)
	sec.SetCore(au, ten)
	errs.SetProjects(ten)
	upt := uptime.New(deps)
	upt.SetCore(au, ten)
	// MCP calls the API routes on this mux with the caller's API token.
	mc := mcp.New(deps, mcp.Config{BaseURL: authCfg.BaseURL, Handler: mux, Auth: au, Routes: p.Routes, Modules: p.Modules, Prompts: webui.FS})

	// Core modules first (product migrations may reference their tables), then product modules
	// in build order. Adding a module is one line here.
	if err := p.Add(
		au, ten, aud, ml, ntf, use, mc,
		errs,
		observe.New(deps),
		sec,
		upt,
	); err != nil {
		return err
	}
	ten.SetModules(p.Modules())
	ntf.SetCore(au, ten, p.Modules())
	use.SetModules(p.Modules())
	au.SetCatalog(p.Perms, p.Modules())
	if err := p.Migrate(ctx); err != nil {
		return err
	}
	if migrateOnly {
		log.Info("migrations applied")
		return nil
	}
	if adminCmd {
		return runAdmin(ctx, au, os.Args[2], os.Args[3])
	}
	if err := ml.Reload(ctx); err != nil {
		log.Error("load mail settings", "err", err) // email stays off; the admin page can fix it
	}
	if err := p.Register(); err != nil {
		return err
	}

	// Custom domains (Uptime status pages) answer only their page; see kernel.CustomHost.
	hosts := func(h http.Handler) http.Handler {
		return webui.CustomHosts(h, webui.FS, p.ClaimHost, cfg.TrustProxy > 0, log)
	}
	srv := newServer(cfg.Addr, httpserver.New(log, pool, mux, cfg, hosts))
	go clientinfo.Run(ctx, log)             // keeps the DB-IP Lite databases current unless PULSEWARD_GEOIP_DB is set
	go update.Run(ctx, log, config.Version) // daily latest-release check unless PULSEWARD_UPDATE_CHECK=false
	errc := make(chan error, 2)
	go func() { errc <- srv.ListenAndServe() }()
	go func() {
		if err := p.Run(ctx); err != nil && !errors.Is(err, context.Canceled) {
			errc <- err
		}
	}()
	log.Info("listening", "addr", cfg.Addr, "version", config.Version)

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
	// Requests that finished during the shutdown recorded usage after Run's last flush.
	if err := use.Flush(shutdownCtx); err != nil {
		log.Error("usage flush", "err", err)
	}
	return nil
}

// newServer serves HTTP/1.1 and cleartext HTTP/2 (h2c, prior knowledge), so gRPC clients such as
// OTLP/gRPC exporters reach the server directly; behind a TLS proxy, HTTP/2 comes via ALPN there.
func newServer(addr string, h http.Handler) *http.Server {
	srv := &http.Server{Addr: addr, Handler: h, ReadHeaderTimeout: 10 * time.Second, IdleTimeout: 2 * time.Minute, Protocols: new(http.Protocols)}
	srv.Protocols.SetHTTP1(true)
	srv.Protocols.SetUnencryptedHTTP2(true)
	return srv
}

// runAdmin runs "pulseward admin reset|promote <email>" and prints the outcome (the reset link goes to
// stdout only, never to the log).
func runAdmin(ctx context.Context, au *auth.Module, cmd, email string) error {
	if cmd == "promote" {
		if err := au.CLIPromote(ctx, email); err != nil {
			return err
		}
		fmt.Println(email, "is an instance admin.")
		return nil
	}
	link, twoFactorOff, err := au.CLIResetLink(ctx, email)
	if err != nil {
		return err
	}
	fmt.Println("Every session and API token of the account was revoked. One-time password reset link (valid for 1 hour):")
	fmt.Println(link)
	if twoFactorOff {
		fmt.Println("Two-factor authentication was turned off for this account; set it up again after signing in.")
	}
	return nil
}
