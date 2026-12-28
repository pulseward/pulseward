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
	"strings"
	"syscall"
	"time"

	"github.com/pulseward/pulseward/apps/server/core/archive"
	"github.com/pulseward/pulseward/apps/server/core/audit"
	"github.com/pulseward/pulseward/apps/server/core/auth"
	"github.com/pulseward/pulseward/apps/server/core/mail"
	"github.com/pulseward/pulseward/apps/server/core/mcp"
	"github.com/pulseward/pulseward/apps/server/core/notifications"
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
	// "pulseward admin reset [--disable-2fa] <email>|promote <email>" recovers instance access from the server's shell.
	adminCmd := len(os.Args) > 1 && os.Args[1] == "admin"
	var adminArgs []string
	if adminCmd {
		var ok bool
		if adminArgs, ok = parseAdminArgs(os.Args[2:]); !ok {
			return errors.New("usage: pulseward admin reset [--disable-2fa] <email> (prints a one-time password reset link and revokes every session and API token; two-factor authentication stays on unless --disable-2fa, which removes the authenticator app, recovery codes and all passkeys, for a user who lost the second factor and has no recovery codes) | pulseward admin promote <email> (makes the user an instance admin)")
		}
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
	inb := notifications.New(deps)
	deps.UserNotify = inb
	use := usage.New(deps)
	deps.Usage = use
	arc := archive.New(deps)
	deps.Archive = arc
	p := kernel.NewPlatform(deps, mux)
	p.TrustProxy = cfg.TrustProxy

	ten := tenancy.New(deps, p.Perms)
	au := auth.New(deps, ten, authCfg)
	au.SetMail(ml)
	ten.SetDirectory(au)
	aud.SetDirectory(au)
	aud.SetMembers(ten.MembersSince)
	inb.SetCore(au, ten)
	ntf.SetPush(inb)
	p.SetCore(au, ten, ten)
	use.SetTenancy(ten)
	arc.SetTenancy(ten)
	errs := errorsmodule.New(deps)
	errs.SetCore(au, ten)
	sec := security.New(deps)
	sec.SetCore(au, ten)
	errs.SetProjects(ten)
	upt := uptime.New(deps)
	upt.SetCore(au, ten)
	errs.SetHeartbeats(upt) // Sentry Crons check-ins ping Uptime heartbeat monitors
	// MCP calls the API routes on this mux with the caller's API token.
	mc := mcp.New(deps, mcp.Config{BaseURL: authCfg.BaseURL, Handler: mux, Auth: au, Routes: p.Routes, Modules: p.Modules, Prompts: webui.FS})

	// Core modules first (product migrations may reference their tables), then product modules
	// in build order. Adding a module is one line here.
	if err := p.Add(
		au, ten, aud, ml, ntf, inb, use, arc, mc,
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
	arc.SetModules(p.Modules())
	au.SetCatalog(p.Perms, p.Modules())
	if err := p.Migrate(ctx); err != nil {
		return err
	}
	if migrateOnly {
		log.Info("migrations applied")
		return nil
	}
	if adminCmd {
		return runAdmin(ctx, au, adminArgs)
	}
	if err := au.LoadSettings(ctx); err != nil {
		return err // running with the defaults could delete data
	}
	if err := use.Load(ctx); err != nil {
		return err // without the limits no quota would apply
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
	srv := newServer(cfg.Addr, httpserver.New(log, pool, mux, cfg, au.InstanceName, hosts))
	go clientinfo.Run(ctx, log)             // keeps the DB-IP Lite databases current unless PULSEWARD_GEOIP_DB is set
	go update.Run(ctx, log, config.Version) // daily latest-release check unless PULSEWARD_UPDATE_CHECK=false
	errc := make(chan error, 2)
	go func() { errc <- srv.ListenAndServe() }()
	background := make(chan struct{})
	go func() {
		defer close(background)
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
	shutdownErr := srv.Shutdown(shutdownCtx) // a request that does not end must not cost the flushes below
	select {
	case <-background:
	case <-shutdownCtx.Done():
		log.Error("background work did not finish in time")
	}
	// Requests that finished during the shutdown recorded usage after Run's last flush.
	flushCtx, cancelFlush := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancelFlush()
	if err := use.Flush(flushCtx); err != nil {
		log.Error("usage flush", "err", err)
	}
	if errors.Is(shutdownErr, http.ErrServerClosed) {
		return nil
	}
	return shutdownErr
}

// newServer serves HTTP/1.1 and cleartext HTTP/2 (h2c, prior knowledge), so gRPC clients such as
// OTLP/gRPC exporters reach the server directly; behind a TLS proxy, HTTP/2 comes via ALPN there.
func newServer(addr string, h http.Handler) *http.Server {
	srv := &http.Server{Addr: addr, Handler: h, ReadHeaderTimeout: 10 * time.Second, IdleTimeout: 2 * time.Minute, Protocols: new(http.Protocols)}
	srv.Protocols.SetHTTP1(true)
	srv.Protocols.SetUnencryptedHTTP2(true)
	return srv
}

// parseAdminArgs checks the arguments after "admin" and returns [command, email] or, for a reset
// with --disable-2fa (before or after the email), [command, email, "--disable-2fa"].
func parseAdminArgs(args []string) ([]string, bool) {
	var flag bool
	var rest []string
	for _, a := range args {
		if a == "--disable-2fa" && !flag {
			flag = true
			continue
		}
		rest = append(rest, a)
	}
	if len(rest) != 2 || (rest[0] != "reset" && rest[0] != "promote") || (flag && rest[0] != "reset") || strings.HasPrefix(rest[1], "-") {
		return nil, false
	}
	if flag {
		rest = append(rest, "--disable-2fa")
	}
	return rest, true
}

// runAdmin runs "pulseward admin reset [--disable-2fa]|promote <email>" (args from parseAdminArgs) and
// prints the outcome (the reset link goes to stdout only, never to the log).
func runAdmin(ctx context.Context, au *auth.Module, args []string) error {
	cmd, email := args[0], args[1]
	if cmd == "promote" {
		if err := au.CLIPromote(ctx, email); err != nil {
			return err
		}
		fmt.Println(email, "is an instance admin.")
		return nil
	}
	link, twoFactorOff, err := au.CLIResetLink(ctx, email, len(args) == 3)
	if err != nil {
		return err
	}
	fmt.Println("Every session and API token of the account was revoked. One-time password reset link (valid for 1 hour):")
	fmt.Println(link)
	if twoFactorOff {
		fmt.Println("Two-factor authentication was turned off for this account: its authenticator app, recovery codes and all passkeys were removed. Set it up again after signing in.")
	} else if len(args) == 2 {
		fmt.Println("Two-factor authentication (if on) stays on. If the user lost the second factor and has no recovery codes, run it again with --disable-2fa, which removes the authenticator app, recovery codes and all passkeys.")
	}
	return nil
}
