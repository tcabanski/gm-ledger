// SPDX-License-Identifier: GPL-3.0-or-later

package main

import (
	"context"
	"errors"
	"fmt"
	"log"
	"net"
	"net/http"
	"os"
	"os/signal"
	"strconv"
	"strings"
	"syscall"
	"time"

	"gm-ledger/internal/ledger"
	"gm-ledger/web"
)

const (
	readHeaderTimeout                 = 5 * time.Second
	readTimeout                       = 15 * time.Second
	writeTimeout                      = 30 * time.Second
	idleTimeout                       = 60 * time.Second
	shutdownTimeout                   = 10 * time.Second
	maxHeaderBytes                    = 64 << 10
	schedulerTickInterval             = time.Hour
	schedulerNotificationTickInterval = time.Minute
)

type fatalError struct {
	category string
	message  string
}

func (e *fatalError) Error() string { return e.category + ": " + e.message }

func fail(category, message string) error {
	return &fatalError{category: category, message: message}
}

func requireEnv(name string) (string, error) {
	v := os.Getenv(name)
	if v == "" {
		return "", fail("config", "missing "+name)
	}
	return v, nil
}

func loopbackAddr(raw string) (string, bool) {
	const prefix = "http://"
	if !strings.HasPrefix(raw, prefix) {
		return "", false
	}
	host, port, err := net.SplitHostPort(strings.TrimPrefix(raw, prefix))
	if err != nil || host != "127.0.0.1" {
		return "", false
	}
	n, err := strconv.Atoi(port)
	if err != nil || n < 1 || n > 65535 || strconv.Itoa(n) != port {
		return "", false
	}
	if raw != prefix+host+":"+port {
		return "", false
	}
	return host + ":" + port, true
}

func run(ctx context.Context, cmd string, args ...string) error {
	root, err := requireEnv("LEDGER_SANDBOX")
	if err != nil {
		return err
	}
	environment, err := requireEnv("LEDGER_ENV")
	if err != nil {
		return err
	}
	role, err := requireEnv("LEDGER_DB_USER")
	if err != nil {
		return err
	}
	editorialSetting := os.Getenv("LEDGER_SYNTHETIC_EDITORIAL")
	if editorialSetting != "" && editorialSetting != "1" {
		return fail("config", "LEDGER_SYNTHETIC_EDITORIAL must be 1 when set")
	}
	modelEditorialSetting := os.Getenv("LEDGER_MODEL_EDITORIAL")
	if modelEditorialSetting != "" && modelEditorialSetting != "1" {
		return fail("config", "LEDGER_MODEL_EDITORIAL must be 1 when set")
	}
	if editorialSetting == "1" && modelEditorialSetting == "1" {
		return fail("config", "LEDGER_SYNTHETIC_EDITORIAL and LEDGER_MODEL_EDITORIAL are mutually exclusive")
	}
	managedEditorialSetting := os.Getenv("LEDGER_MANAGED_EDITORIAL")
	if managedEditorialSetting != "" && managedEditorialSetting != "1" {
		return fail("config", "LEDGER_MANAGED_EDITORIAL must be 1 when set")
	}
	if managedEditorialSetting == "1" && modelEditorialSetting != "1" {
		return fail("config", "LEDGER_MANAGED_EDITORIAL requires LEDGER_MODEL_EDITORIAL=1")
	}
	scanZone := os.Getenv("LEDGER_EDITORIAL_SCAN_TZ")
	if scanZone == "" {
		scanZone = "UTC"
	}
	if scanZone == "Local" {
		return fail("config", "LEDGER_EDITORIAL_SCAN_TZ must be an IANA timezone")
	}
	if _, err := time.LoadLocation(scanZone); err != nil {
		return fail("config", "LEDGER_EDITORIAL_SCAN_TZ must be an IANA timezone")
	}

	if cmd == "rehearse-release" {
		if len(args) != 1 {
			return fail("config", "usage: server rehearse-release <manifest>")
		}
		return runRehearseRelease(ctx, root, environment, role, args[0])
	}

	if cmd == "migrate" {
		store, err := ledger.Open(ctx, root, environment, role, true)
		if err != nil {
			return fail("database", fmt.Sprintf("migrate failed: %v; verify the synthetic sandbox marker/0700 directories, environment, database role and PostgreSQL socket", err))
		}
		defer func() { _ = store.DB.Close() }()
		return nil
	}

	if cmd == "register-worker" {
		tokenHash, err := requireEnv("LEDGER_WORKER_TOKEN_HASH")
		if err != nil {
			return err
		}
		if !ledger.ValidDigest(tokenHash) {
			return fail("config", "LEDGER_WORKER_TOKEN_HASH must be 64 lowercase hex")
		}
		store, err := ledger.Open(ctx, root, environment, role, false)
		if err != nil {
			return fail("database", fmt.Sprintf("open failed: %v; verify the synthetic sandbox, environment, database role, PostgreSQL socket and prior `server migrate`", err))
		}
		defer func() { _ = store.DB.Close() }()
		if err := ledger.RegisterWorker(ctx, store, tokenHash); err != nil {
			return fail("worker", fmt.Sprintf("register failed: %v", err))
		}
		return nil
	}

	origin, err := requireEnv("LEDGER_ORIGIN")
	if err != nil {
		return err
	}
	provider, err := requireEnv("LEDGER_PROVIDER_ORIGIN")
	if err != nil {
		return err
	}
	addr, ok := loopbackAddr(origin)
	if !ok {
		return fail("config", "LEDGER_ORIGIN must be a canonical http://127.0.0.1:<port> origin")
	}
	if _, ok := loopbackAddr(provider); !ok {
		return fail("config", "LEDGER_PROVIDER_ORIGIN must be a canonical http://127.0.0.1:<port> origin")
	}
	if origin == provider {
		return fail("config", "LEDGER_ORIGIN and LEDGER_PROVIDER_ORIGIN must differ")
	}
	workerFolderID := os.Getenv("LEDGER_WORKER_FOLDER_ID")
	if workerFolderID != "" && !ledger.ValidDigest(workerFolderID) {
		return fail("config", "LEDGER_WORKER_FOLDER_ID must be 64 lowercase hex")
	}
	if managedEditorialSetting == "1" && workerFolderID == "" {
		return fail("config", "LEDGER_WORKER_FOLDER_ID is required with LEDGER_MANAGED_EDITORIAL")
	}

	store, err := ledger.Open(ctx, root, environment, role, false)
	if err != nil {
		return fail("database", fmt.Sprintf("open failed: %v; verify the synthetic sandbox, environment, database role, PostgreSQL socket and prior `server migrate`", err))
	}
	defer func() { _ = store.DB.Close() }()

	assets, err := web.Assets()
	if err != nil {
		return fail("application", "web assets are missing; build the web client before starting the server")
	}
	app := &ledger.App{
		Store: store, Origin: origin, Provider: provider, WorkerFolderID: workerFolderID, Assets: assets,
		Editorial:        editorialSetting == "1" || modelEditorialSetting == "1",
		EditorialModel:   modelEditorialSetting == "1",
		ManagedEditorial: managedEditorialSetting == "1",
		DiscordPublicKey: os.Getenv("LEDGER_DISCORD_SYNTHETIC_PUBLIC_KEY"),
		DiscordAppID:     os.Getenv("LEDGER_DISCORD_SYNTHETIC_APP_ID"),
	}
	handler, err := app.Handler()
	if err != nil {
		return fail("application", "handler setup failed; check LEDGER_ORIGIN and LEDGER_PROVIDER_ORIGIN")
	}

	if err := app.RunSchedulerTick(ctx, time.Now().UTC()); err != nil {
		log.Printf("server: scheduler tick: %v", err)
	}
	if managedEditorialSetting == "1" {
		if err := app.RunManagedEditorialScanTick(ctx, time.Now().UTC(), scanZone); err != nil {
			log.Printf("server: managed editorial scan tick: %v", err)
		}
	}
	if err := app.MaterializeSchedulerNotifications(ctx, time.Now().UTC()); err != nil {
		log.Printf("server: scheduler notification tick: %v", err)
	}
	tickCtx, stopScheduler := context.WithCancel(ctx)
	tickDone := make(chan struct{})
	go func() {
		defer close(tickDone)
		ticker := time.NewTicker(schedulerTickInterval)
		defer ticker.Stop()
		notificationTicker := time.NewTicker(schedulerNotificationTickInterval)
		defer notificationTicker.Stop()
		for {
			select {
			case <-tickCtx.Done():
				return
			case <-ticker.C:
				if err := app.RunSchedulerTick(tickCtx, time.Now().UTC()); err != nil {
					log.Printf("server: scheduler tick: %v", err)
				}
				if managedEditorialSetting == "1" {
					if err := app.RunManagedEditorialScanTick(tickCtx, time.Now().UTC(), scanZone); err != nil {
						log.Printf("server: managed editorial scan tick: %v", err)
					}
				}
			case <-notificationTicker.C:
				if err := app.MaterializeSchedulerNotifications(tickCtx, time.Now().UTC()); err != nil {
					log.Printf("server: scheduler notification tick: %v", err)
				}
			}
		}
	}()
	defer func() {
		stopScheduler()
		<-tickDone
	}()

	ln, err := net.Listen("tcp4", addr)
	if err != nil {
		return fail("listen", "cannot bind loopback "+addr+"; check port availability")
	}

	srv := &http.Server{
		Addr:              addr,
		Handler:           handler,
		ReadHeaderTimeout: readHeaderTimeout,
		ReadTimeout:       readTimeout,
		WriteTimeout:      writeTimeout,
		IdleTimeout:       idleTimeout,
		MaxHeaderBytes:    maxHeaderBytes,
		ErrorLog:          log.New(os.Stderr, "server: http: ", log.LstdFlags|log.LUTC),
	}
	serveErr := make(chan error, 1)
	go func() { serveErr <- srv.Serve(ln) }()

	select {
	case err := <-serveErr:
		if err != nil && !errors.Is(err, http.ErrServerClosed) {
			return fail("serve", "HTTP server stopped unexpectedly")
		}
		return nil
	case <-ctx.Done():
		shutdownCtx, cancel := context.WithTimeout(context.Background(), shutdownTimeout)
		defer cancel()
		if err := srv.Shutdown(shutdownCtx); err != nil {
			_ = srv.Close()
			return fail("shutdown", "graceful shutdown timed out; connections were closed")
		}
		if err := <-serveErr; err != nil && !errors.Is(err, http.ErrServerClosed) {
			return fail("serve", "HTTP server stopped unexpectedly")
		}
		return nil
	}
}

func main() {
	args := os.Args[1:]
	valid := len(args) == 1 && (args[0] == "migrate" || args[0] == "register-worker" || args[0] == "serve") ||
		len(args) == 2 && args[0] == "rehearse-release"
	if !valid {
		fmt.Fprintln(os.Stderr, "usage: server <migrate|register-worker|serve> | server rehearse-release <manifest>")
		os.Exit(2)
	}

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGTERM, os.Interrupt)
	defer stop()

	if err := run(ctx, args[0], args[1:]...); err != nil {
		var fatal *fatalError
		if errors.As(err, &fatal) {
			fmt.Fprintf(os.Stderr, "server: %s: %s\n", fatal.category, fatal.message)
		} else {
			fmt.Fprintln(os.Stderr, "server: internal: startup failed")
		}
		os.Exit(1)
	}
}
