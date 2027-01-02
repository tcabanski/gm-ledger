// SPDX-License-Identifier: GPL-3.0-or-later

package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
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
	discordClientIDFileEnv            = "LEDGER_DISCORD_CLIENT_ID_FILE"
	discordClientSecretFileEnv        = "LEDGER_DISCORD_CLIENT_SECRET_FILE"
	discordBotTokenFileEnv            = "LEDGER_DISCORD_BOT_TOKEN_FILE"
	hostedNotificationsEnv            = "LEDGER_HOSTED_NOTIFICATIONS"
	hostedPublishEnv                  = "LEDGER_HOSTED_PUBLISH"
	calendarTokenFileEnv              = "LEDGER_CALENDAR_TOKEN_FILE"
	foundryTokenFileEnv               = "LEDGER_FOUNDRY_TOKEN_FILE"
	foundryBaseEnv                    = "LEDGER_FOUNDRY_BASE"
	maxOAuthCredentialFileBytes       = 1024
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

func workerFolderConfig() (string, []string, error) {
	primary := os.Getenv("LEDGER_WORKER_FOLDER_ID")
	if primary != "" && !ledger.ValidDigest(primary) {
		return "", nil, fail("config", "LEDGER_WORKER_FOLDER_ID must be 64 lowercase hex")
	}
	raw := os.Getenv("LEDGER_WORKER_FOLDER_IDS")
	if raw == "" {
		return primary, nil, nil
	}
	parts := strings.Split(raw, ",")
	ids := make([]string, 0, len(parts))
	for _, part := range parts {
		id := strings.TrimSpace(part)
		if !ledger.ValidDigest(id) {
			return "", nil, fail("config", "LEDGER_WORKER_FOLDER_IDS must be comma-separated 64 lowercase hex IDs")
		}
		ids = append(ids, id)
	}
	return primary, ids, nil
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

func hostedListenAddr(raw string) (string, bool) {
	host, port, err := net.SplitHostPort(raw)
	if err != nil || host != "127.0.0.1" {
		return "", false
	}
	n, err := strconv.Atoi(port)
	if err != nil || n < 1 || n > 65535 || strconv.Itoa(n) != port {
		return "", false
	}
	if raw != host+":"+port {
		return "", false
	}
	return raw, true
}

func loadOwnerOnlyCredentialFile(path, label string) (string, error) {
	if path == "" || !filepath.IsAbs(path) || path == string(filepath.Separator) || filepath.Clean(path) != path {
		return "", fail("config", label+" path must be absolute and canonical")
	}
	resolved, err := filepath.EvalSymlinks(path)
	if err != nil || resolved != path {
		return "", fail("config", label+" must not contain symlinks")
	}
	info, err := os.Lstat(path)
	if err != nil || info.Mode()&os.ModeSymlink != 0 || !info.Mode().IsRegular() {
		return "", fail("config", label+" must be a regular file")
	}
	if err := checkOwnerOnlyFile(info, label); err != nil {
		return "", err
	}
	if info.Size() <= 0 || info.Size() > maxOAuthCredentialFileBytes {
		return "", fail("config", label+" has invalid size")
	}
	f, err := os.Open(path)
	if err != nil {
		return "", fail("config", label+" is unavailable")
	}
	defer func() { _ = f.Close() }()
	opened, err := f.Stat()
	if err != nil || !os.SameFile(info, opened) {
		return "", fail("config", label+" changed while opening")
	}
	if err := checkOwnerOnlyFile(opened, label); err != nil {
		return "", err
	}
	data, err := io.ReadAll(io.LimitReader(f, maxOAuthCredentialFileBytes+1))
	if err != nil || len(data) == 0 || len(data) > maxOAuthCredentialFileBytes {
		return "", fail("config", label+" has invalid size")
	}
	value := strings.TrimRight(string(data), "\r\n")
	if strings.TrimSpace(value) == "" {
		return "", fail("config", label+" is blank")
	}
	if len(value) > maxOAuthCredentialFileBytes {
		return "", fail("config", label+" has invalid size")
	}
	for i := 0; i < len(value); i++ {
		if value[i] < 0x20 || value[i] == 0x7f {
			return "", fail("config", label+" is invalid")
		}
	}
	return value, nil
}

func checkOwnerOnlyFile(info os.FileInfo, label string) error {
	if info.Mode().Perm() != 0o600 {
		return fail("config", label+" must be owner-only (0600)")
	}
	stat, ok := info.Sys().(*syscall.Stat_t)
	if !ok || int(stat.Uid) != os.Geteuid() {
		return fail("config", label+" must be owned by the current user")
	}
	return nil
}

func editorialScanZone() (string, error) {
	scanZone := os.Getenv("LEDGER_EDITORIAL_SCAN_TZ")
	if scanZone == "" {
		scanZone = "UTC"
	}
	if scanZone == "Local" {
		return "", fail("config", "LEDGER_EDITORIAL_SCAN_TZ must be an IANA timezone")
	}
	if _, err := time.LoadLocation(scanZone); err != nil {
		return "", fail("config", "LEDGER_EDITORIAL_SCAN_TZ must be an IANA timezone")
	}
	return scanZone, nil
}

func hostedEditorialOptIn() (bool, error) {
	if os.Getenv("LEDGER_SYNTHETIC_EDITORIAL") != "" {
		return false, fail("config", "LEDGER_SYNTHETIC_EDITORIAL is not supported with LEDGER_RUNTIME=hosted")
	}
	model := os.Getenv("LEDGER_MODEL_EDITORIAL")
	managed := os.Getenv("LEDGER_MANAGED_EDITORIAL")
	if model == "" && managed == "" {
		return false, nil
	}
	if model != "1" {
		return false, fail("config", "LEDGER_MODEL_EDITORIAL must be 1 with LEDGER_MANAGED_EDITORIAL=1 in hosted runtime")
	}
	if managed != "1" {
		return false, fail("config", "LEDGER_MANAGED_EDITORIAL must be 1 with LEDGER_MODEL_EDITORIAL=1 in hosted runtime")
	}
	return true, nil
}

func hostedNotificationConfig() (string, error) {
	enabled := os.Getenv(hostedNotificationsEnv)
	tokenPath := os.Getenv(discordBotTokenFileEnv)
	if enabled == "" && tokenPath == "" {
		return "", nil
	}
	if enabled == "" {
		if os.Getenv(hostedPublishEnv) == "1" {
			return tokenPath, nil
		}
		return "", fail("config", discordBotTokenFileEnv+" requires "+hostedNotificationsEnv+"=1 in hosted runtime")
	}
	if enabled != "1" {
		return "", fail("config", hostedNotificationsEnv+" must be 1 in hosted runtime")
	}
	if tokenPath == "" {
		return "", fail("config", "missing "+discordBotTokenFileEnv)
	}
	return tokenPath, nil
}

func hostedPublishConfig(managedEditorial bool) (*ledger.HostedPublishConfig, error) {
	enabled := os.Getenv(hostedPublishEnv)
	calendarPath := os.Getenv(calendarTokenFileEnv)
	foundryPath := os.Getenv(foundryTokenFileEnv)
	foundryBase := os.Getenv(foundryBaseEnv)
	if enabled == "" && calendarPath == "" && foundryPath == "" && foundryBase == "" {
		return nil, nil
	}
	if enabled != "1" {
		return nil, fail("config", hostedPublishEnv+" must be 1 in hosted runtime")
	}
	if !managedEditorial {
		return nil, fail("config", hostedPublishEnv+"=1 requires hosted managed editorial")
	}
	discordPath := os.Getenv(discordBotTokenFileEnv)
	if discordPath == "" {
		return nil, fail("config", "missing "+discordBotTokenFileEnv)
	}
	discordToken, err := loadOwnerOnlyCredentialFile(discordPath, "Discord bot token file")
	if err != nil {
		return nil, err
	}
	cfg := &ledger.HostedPublishConfig{DiscordToken: discordToken}
	if calendarPath != "" {
		calendarToken, err := loadOwnerOnlyCredentialFile(calendarPath, "Calendar token file")
		if err != nil {
			return nil, err
		}
		cfg.CalendarToken = calendarToken
	}
	if (foundryPath == "") != (foundryBase == "") {
		return nil, fail("config", foundryBaseEnv+" and "+foundryTokenFileEnv+" must be configured together")
	}
	if foundryPath != "" {
		foundryToken, err := loadOwnerOnlyCredentialFile(foundryPath, "Foundry token file")
		if err != nil {
			return nil, err
		}
		cfg.FoundryToken = foundryToken
		cfg.FoundryBase = foundryBase
	}
	if err := cfg.Validate(); err != nil {
		return nil, fail("config", "hosted publish configuration is invalid")
	}
	return cfg, nil
}

func runHosted(ctx context.Context, cmd string, args ...string) error {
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
	managedEditorial, err := hostedEditorialOptIn()
	if err != nil {
		return err
	}
	if _, err := editorialScanZone(); err != nil {
		return err
	}
	if _, err := hostedNotificationConfig(); err != nil {
		return err
	}
	if _, err := hostedPublishConfig(managedEditorial); err != nil {
		return err
	}
	for _, name := range []string{"LEDGER_PROVIDER_ORIGIN", "LEDGER_DISCORD_SYNTHETIC_PUBLIC_KEY", "LEDGER_DISCORD_SYNTHETIC_APP_ID", "LEDGER_EDITORIAL_DRIVE_TEST_ORIGIN", "LEDGER_EDITORIAL_DRIVE_TEST_TOKEN_ORIGIN"} {
		if os.Getenv(name) != "" {
			return fail("config", name+" is not allowed with LEDGER_RUNTIME=hosted")
		}
	}
	workerFolderID, workerFolderIDs, err := workerFolderConfig()
	if err != nil {
		return err
	}
	if managedEditorial && workerFolderID == "" && len(workerFolderIDs) == 0 {
		return fail("config", "LEDGER_WORKER_FOLDER_ID is required with hosted managed editorial")
	}

	switch cmd {
	case "migrate":
		store, err := ledger.OpenHosted(ctx, root, environment, role, true)
		if err != nil {
			return fail("database", fmt.Sprintf("hosted migrate failed: %v; verify the hosted marker/0700 root, environment, database role and PostgreSQL socket", err))
		}
		if err := store.DB.Close(); err != nil {
			return fail("database", "hosted database close failed")
		}
		return nil
	case "register-worker":
		tokenHash, err := requireEnv("LEDGER_WORKER_TOKEN_HASH")
		if err != nil {
			return err
		}
		if !ledger.ValidDigest(tokenHash) {
			return fail("config", "LEDGER_WORKER_TOKEN_HASH must be 64 lowercase hex")
		}
		store, err := ledger.OpenHosted(ctx, root, environment, role, false)
		if err != nil {
			return fail("database", fmt.Sprintf("hosted open failed: %v; verify the hosted marker/0700 root, environment, database role, PostgreSQL socket and prior hosted migrate", err))
		}
		defer func() { _ = store.DB.Close() }()
		if err := ledger.RegisterWorker(ctx, store, tokenHash); err != nil {
			return fail("database", fmt.Sprintf("worker registration failed: %v", err))
		}
		return nil
	case "grant-operator":
		if len(args) != 1 {
			return fail("config", "usage: server grant-operator <DiscordID>")
		}
		if !ledger.ValidDiscordID(args[0]) {
			return fail("config", "DiscordID must be a canonical positive snowflake")
		}
		store, err := ledger.OpenHosted(ctx, root, environment, role, false)
		if err != nil {
			return fail("database", fmt.Sprintf("hosted open failed: %v; verify the hosted marker/0700 root, environment, database role, PostgreSQL socket and prior hosted migrate", err))
		}
		defer func() { _ = store.DB.Close() }()
		if err := ledger.GrantOperator(ctx, store, args[0]); err != nil {
			return fail("database", fmt.Sprintf("operator grant failed: %v", err))
		}
		return nil
	case "serve":
		if len(args) != 0 {
			return fail("config", "usage: server serve")
		}
		return runHostedServe(ctx, root, environment, role)
	default:
		return fail("config", "unsupported hosted command")
	}
}

func runHostedServe(ctx context.Context, root, environment, role string) error {
	origin, err := requireEnv("LEDGER_ORIGIN")
	if err != nil {
		return err
	}
	if _, err := ledger.ValidateHostedOrigin(origin); err != nil {
		return fail("config", "LEDGER_ORIGIN must be a canonical https DNS origin")
	}
	listenRaw, err := requireEnv("LEDGER_LISTEN")
	if err != nil {
		return err
	}
	listenAddr, ok := hostedListenAddr(listenRaw)
	if !ok {
		return fail("config", "LEDGER_LISTEN must be a canonical 127.0.0.1:<port> listen address")
	}
	clientIDPath, err := requireEnv(discordClientIDFileEnv)
	if err != nil {
		return err
	}
	clientSecretPath, err := requireEnv(discordClientSecretFileEnv)
	if err != nil {
		return err
	}
	clientID, err := loadOwnerOnlyCredentialFile(clientIDPath, "Discord client ID file")
	if err != nil {
		return err
	}
	clientSecret, err := loadOwnerOnlyCredentialFile(clientSecretPath, "Discord client secret file")
	if err != nil {
		return err
	}
	notificationTokenPath, err := hostedNotificationConfig()
	if err != nil {
		return err
	}
	var notify ledger.NotificationSender
	notificationsEnabled := os.Getenv(hostedNotificationsEnv) == "1"
	if notificationsEnabled {
		token, err := loadOwnerOnlyCredentialFile(notificationTokenPath, "Discord bot token file")
		if err != nil {
			return err
		}
		notify, err = ledger.NewDiscordNotificationSender(token)
		if err != nil {
			return fail("config", "Discord bot token file is invalid")
		}
	}
	workerFolderID, workerFolderIDs, err := workerFolderConfig()
	if err != nil {
		return err
	}
	managedEditorial, err := hostedEditorialOptIn()
	if err != nil {
		return err
	}
	if managedEditorial && workerFolderID == "" && len(workerFolderIDs) == 0 {
		return fail("config", "LEDGER_WORKER_FOLDER_ID is required with hosted managed editorial")
	}
	publishConfig, err := hostedPublishConfig(managedEditorial)
	if err != nil {
		return err
	}
	scanZone, err := editorialScanZone()
	if err != nil {
		return err
	}

	store, err := ledger.OpenHosted(ctx, root, environment, role, false)
	if err != nil {
		return fail("database", fmt.Sprintf("hosted open failed: %v; verify the hosted marker/0700 root, environment, database role, PostgreSQL socket and prior hosted migrate", err))
	}
	defer func() { _ = store.DB.Close() }()
	assets, err := web.Assets()
	if err != nil {
		return fail("application", "web assets are missing; build the web client before starting the server")
	}
	app := &ledger.App{
		Store:            store,
		Origin:           origin,
		WorkerFolderID:   workerFolderID,
		WorkerFolderIDs:  workerFolderIDs,
		Assets:           assets,
		DiscordOAuth:     &ledger.DiscordOAuthConfig{ClientID: clientID, ClientSecret: clientSecret},
		Notify:           notify,
		EditorialModel:   managedEditorial,
		ManagedEditorial: managedEditorial,
		HostedPublish:    publishConfig,
	}
	handler, err := app.Handler()
	if err != nil {
		return fail("application", "hosted handler setup failed; check LEDGER_ORIGIN and Discord OAuth credential files")
	}

	if err := app.RunSchedulerTick(ctx, time.Now().UTC()); err != nil {
		log.Printf("server: scheduler tick: %v", err)
	}
	if managedEditorial {
		if err := app.RunManagedEditorialScanTick(ctx, time.Now().UTC(), scanZone); err != nil {
			log.Printf("server: managed editorial scan tick: %v", err)
		}
	}
	if notificationsEnabled {
		if err := app.RunSchedulerNotificationTick(ctx, time.Now().UTC()); err != nil {
			log.Printf("server: scheduler notification tick failed")
		}
	}
	tickCtx, stopScheduler := context.WithCancel(ctx)
	tickDone := make(chan struct{})
	go func() {
		defer close(tickDone)
		schedulerTicker := time.NewTicker(schedulerTickInterval)
		defer schedulerTicker.Stop()
		var notificationTicker *time.Ticker
		var notificationTick <-chan time.Time
		if notificationsEnabled {
			notificationTicker = time.NewTicker(schedulerNotificationTickInterval)
			defer notificationTicker.Stop()
			notificationTick = notificationTicker.C
		}
		for {
			select {
			case <-tickCtx.Done():
				return
			case <-schedulerTicker.C:
				if err := app.RunSchedulerTick(tickCtx, time.Now().UTC()); err != nil {
					log.Printf("server: scheduler tick: %v", err)
				}
				if managedEditorial {
					if err := app.RunManagedEditorialScanTick(tickCtx, time.Now().UTC(), scanZone); err != nil {
						log.Printf("server: managed editorial scan tick: %v", err)
					}
				}
			case <-notificationTick:
				if err := app.RunSchedulerNotificationTick(tickCtx, time.Now().UTC()); err != nil {
					log.Printf("server: scheduler notification tick failed")
				}
			}
		}
	}()
	defer func() {
		stopScheduler()
		<-tickDone
	}()

	listener, err := net.Listen("tcp4", listenAddr)
	if err != nil {
		return fail("serve", "cannot listen on LEDGER_LISTEN")
	}
	srv := &http.Server{
		Handler:           handler,
		ReadHeaderTimeout: readHeaderTimeout,
		ReadTimeout:       readTimeout,
		WriteTimeout:      writeTimeout,
		IdleTimeout:       idleTimeout,
		MaxHeaderBytes:    maxHeaderBytes,
	}
	serveErr := make(chan error, 1)
	go func() { serveErr <- srv.Serve(listener) }()
	select {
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
	case err := <-serveErr:
		if err != nil && !errors.Is(err, http.ErrServerClosed) {
			return fail("serve", "HTTP server stopped unexpectedly")
		}
		return nil
	}
}

func run(ctx context.Context, cmd string, args ...string) error {
	runtime := os.Getenv("LEDGER_RUNTIME")
	if runtime == "hosted" {
		return runHosted(ctx, cmd, args...)
	}
	if runtime != "" {
		return fail("config", "LEDGER_RUNTIME must be hosted when set")
	}
	if cmd == "grant-operator" {
		return fail("config", "grant-operator requires LEDGER_RUNTIME=hosted")
	}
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
	scanZone, err := editorialScanZone()
	if err != nil {
		return err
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
	workerFolderID, workerFolderIDs, err := workerFolderConfig()
	if err != nil {
		return err
	}
	if managedEditorialSetting == "1" && workerFolderID == "" && len(workerFolderIDs) == 0 {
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
		Store: store, Origin: origin, Provider: provider, WorkerFolderID: workerFolderID, WorkerFolderIDs: workerFolderIDs, Assets: assets,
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
		len(args) == 2 && (args[0] == "rehearse-release" || args[0] == "grant-operator")
	if !valid {
		fmt.Fprintln(os.Stderr, "usage: server <migrate|register-worker|serve> | server grant-operator <DiscordID> | server rehearse-release <manifest>")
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
