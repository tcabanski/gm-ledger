// SPDX-License-Identifier: GPL-3.0-or-later

package ledger

import (
	"bytes"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"io/fs"
	"mime"
	"net"
	"net/http"
	"path"
	"strconv"
	"strings"
	"time"
)

const maxJSONBytes = 16 << 10

type DiscordOAuthConfig struct {
	ClientID     string
	ClientSecret string
}

type App struct {
	Store                    *Store
	Origin, Provider         string
	WorkerFolderID           string
	WorkerFolderIDs          []string
	Assets                   fs.FS
	DiscordOAuth             *DiscordOAuthConfig
	DiscordPublicKey         string
	DiscordAppID             string
	Notify                   NotificationSender
	Editorial                bool
	EditorialModel           bool
	ModelEditorial           bool
	ManagedEditorial         bool
	HostedPublish            *HostedPublishConfig
	editorialRelay           *editorialRelay
	editorialModelViewRelay  *editorialModelViewRelay
	editorialEditRelay       *editorialEditRelay
	editorialEditStatusRelay *editorialEditStatusRelay
}

func (a App) editorialModelMode() bool {
	return a.EditorialModel || a.ModelEditorial
}

func (a *App) Handler() (http.Handler, error) {
	if a == nil || a.Store == nil {
		return nil, errors.New("ledger: app store is required")
	}
	if a.ManagedEditorial && !a.editorialModelMode() {
		return nil, errors.New("ledger: managed editorial requires model editorial")
	}
	if a.HostedPublish != nil {
		if !a.ManagedEditorial {
			return nil, errors.New("ledger: hosted publish requires managed editorial")
		}
		if err := a.HostedPublish.Validate(); err != nil {
			return nil, err
		}
	}
	if a.Assets == nil {
		return nil, errors.New("ledger: web assets are required")
	}
	info, err := fs.Stat(a.Assets, "index.html")
	if err != nil || info.IsDir() {
		return nil, errors.New("ledger: web assets are missing index.html")
	}
	hosted := a.DiscordOAuth != nil
	var host string
	if hosted {
		if err := validateDiscordOAuthConfig(a.DiscordOAuth); err != nil {
			return nil, err
		}
		host, err = ValidateHostedOrigin(a.Origin)
		if err != nil {
			return nil, err
		}
		if a.Provider != "" {
			return nil, errors.New("ledger: hosted OAuth must not configure a synthetic provider")
		}
		if a.DiscordPublicKey != "" || a.DiscordAppID != "" {
			return nil, errors.New("ledger: hosted OAuth must not configure Discord interactions")
		}
	} else {
		host, err = validateOrigin(a.Origin)
		if err != nil {
			return nil, err
		}
		if _, err := validateOrigin(a.Provider); err != nil {
			return nil, err
		}
		if a.Origin == a.Provider {
			return nil, errors.New("ledger: Origin and Provider must differ")
		}
	}
	for _, folderID := range append([]string{a.WorkerFolderID}, a.WorkerFolderIDs...) {
		if folderID != "" && !ValidDigest(folderID) {
			return nil, errors.New("ledger: worker folder ID must be 64 lowercase hex")
		}
	}
	if !hosted && a.DiscordPublicKey != "" {
		if _, err := parseDiscordPublicKey(a.DiscordPublicKey); err != nil {
			return nil, err
		}
		if !validDiscordAppID(a.DiscordAppID) {
			return nil, errors.New("ledger: Discord application ID is required with a public key")
		}
	}

	app := *a
	mux := http.NewServeMux()
	mux.HandleFunc("GET /health", func(w http.ResponseWriter, _ *http.Request) {
		send(w, http.StatusOK, map[string]string{"status": "ok"})
	})
	mux.HandleFunc("GET /{$}", app.index)
	mux.HandleFunc("GET /campaigns/{id}", app.index)
	mux.HandleFunc("GET /schedule", app.index)
	mux.HandleFunc("GET /schedule/new", app.index)
	mux.HandleFunc("GET /schedule/{id}", app.index)
	mux.HandleFunc("GET /assets", http.NotFound)
	mux.HandleFunc("GET /assets/{path...}", app.asset)
	mux.HandleFunc("GET /THIRD_PARTY_NOTICES.txt", app.notices)
	mux.HandleFunc("GET /auth/login", app.login)
	mux.HandleFunc("GET /auth/callback", app.callback)
	mux.HandleFunc("POST /auth/logout", app.logout)
	mux.HandleFunc("GET /api/me", app.me)
	mux.HandleFunc("GET /api/roles/act-as", app.listActAs)
	mux.HandleFunc("POST /api/roles/act-as", app.actAs)
	mux.HandleFunc("POST /api/roles/stop", app.stopActing)
	legacyNotFound := func(w http.ResponseWriter, _ *http.Request) {
		fail(w, http.StatusNotFound, "not_found")
	}
	if hosted {
		mux.HandleFunc("GET /api/campaigns", legacyNotFound)
		mux.HandleFunc("GET /api/campaigns/{id}", legacyNotFound)
	} else {
		mux.HandleFunc("GET /api/campaigns", app.listCampaigns)
		mux.HandleFunc("GET /api/campaigns/{id}", app.getCampaign)
	}
	mux.HandleFunc("POST /api/campaigns", app.createCampaign)
	mux.HandleFunc("PUT /api/campaigns/{id}", app.updateCampaign)
	app.mountScheduleCampaigns(mux)
	app.mountScheduleSettings(mux)
	app.mountScheduleRules(mux)
	app.mountScheduleSlots(mux)
	app.mountScheduleCast(mux)
	app.mountScheduleAttendance(mux)
	app.mountScheduleNotify(mux)
	app.mountScheduleNotifySend(mux)
	app.mountScheduleKeys(mux)
	app.mountScheduleLegacy(mux)
	app.mountHostedPublish(mux)
	if app.Editorial || app.editorialModelMode() {
		app.editorialRelay = newEditorialRelay()
		app.mountEditorialQueue(mux)
		if app.ManagedEditorial {
			app.editorialModelViewRelay = newEditorialModelViewRelay()
			app.editorialEditRelay = newEditorialEditRelay()
			app.editorialEditStatusRelay = newEditorialEditStatusRelay()
			app.mountEditorialModelView(mux)
			app.mountEditorialEdit(mux)
			app.mountManagedScan(mux)
			app.mountManagedScanSchedule(mux)
		}
		mux.HandleFunc("GET /api/campaigns/{id}/slots/{slot}/editorial/preview", app.previewEditorial)
		mux.HandleFunc("GET /api/campaigns/{id}/slots/{slot}/editorial/pdf", app.downloadEditorialPDF)
		mux.HandleFunc("POST /api/worker/v1/editorial/preview/claim", app.claimEditorialPreview)
		mux.HandleFunc("POST /api/worker/v1/editorial/preview/{request}", app.settleEditorialPreview)
	}
	if !hosted && app.DiscordPublicKey != "" {
		mux.HandleFunc("POST /api/discord/interactions", app.discordInteraction)
	}
	if !hosted {
		mux.HandleFunc("GET /api/campaigns/{id}/inspection", app.getInspection)
		mux.HandleFunc("POST /api/campaigns/{id}/inspection", app.enqueueInspection)
	}
	mux.HandleFunc("GET /api/folders", app.listFolders)
	mux.HandleFunc("POST /api/worker/v1/heartbeat", app.heartbeat)
	mux.HandleFunc("POST /api/worker/v1/claim", app.claim)
	mux.HandleFunc("GET /api/worker/v1/jobs/{id}", app.getWorkerJob)
	mux.HandleFunc("POST /api/worker/v1/jobs/{id}/renew", app.renewWorkerJob)
	mux.HandleFunc("POST /api/worker/v1/jobs/{id}/events", app.postWorkerEvent)
	mux.HandleFunc("POST /api/worker/v1/jobs/{id}/settle", app.settleWorkerJob)
	return guard(mux, host, hosted), nil
}

func (a *App) index(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	serveFile(w, r, a.Assets, "index.html")
}

func (a *App) asset(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue("path")
	name = "assets/" + name
	if !fs.ValidPath(name) || strings.HasSuffix(name, "/") {
		http.NotFound(w, r)
		return
	}
	serveFile(w, r, a.Assets, name)
}

func (a *App) notices(w http.ResponseWriter, r *http.Request) {
	serveFile(w, r, a.Assets, "THIRD_PARTY_NOTICES.txt")
}

func serveFile(w http.ResponseWriter, r *http.Request, content fs.FS, name string) {
	info, err := fs.Stat(content, name)
	if err != nil || info.IsDir() {
		http.NotFound(w, r)
		return
	}
	data, err := fs.ReadFile(content, name)
	if err != nil {
		http.NotFound(w, r)
		return
	}
	if ct := mime.TypeByExtension(path.Ext(name)); ct != "" {
		w.Header().Set("Content-Type", ct)
	}
	http.ServeContent(w, r, name, time.Time{}, bytes.NewReader(data))
}

func validateOrigin(raw string) (string, error) {
	const prefix = "http://"
	if !strings.HasPrefix(raw, prefix) {
		return "", errors.New("ledger: origin must be http://127.0.0.1:<port>")
	}
	host, port, err := net.SplitHostPort(strings.TrimPrefix(raw, prefix))
	if err != nil || host != "127.0.0.1" {
		return "", errors.New("ledger: origin must be http://127.0.0.1:<port>")
	}
	n, err := strconv.Atoi(port)
	if err != nil || n < 1 || n > 65535 || strconv.Itoa(n) != port {
		return "", errors.New("ledger: origin port must be numeric 1-65535")
	}
	if raw != prefix+host+":"+port {
		return "", errors.New("ledger: origin must be canonical")
	}
	return host + ":" + port, nil
}

func ValidateHostedOrigin(raw string) (string, error) {
	const prefix = "https://"
	const invalid = "ledger: origin must be a canonical https DNS origin"
	if !strings.HasPrefix(raw, prefix) {
		return "", errors.New(invalid)
	}
	rest := strings.TrimPrefix(raw, prefix)
	if rest == "" || len(rest) > 260 {
		return "", errors.New(invalid)
	}
	for i := 0; i < len(rest); i++ {
		c := rest[i]
		if !((c >= 'a' && c <= 'z') || (c >= '0' && c <= '9') || c == '.' || c == '-' || c == ':') {
			return "", errors.New(invalid)
		}
	}
	host, port := rest, ""
	if strings.Contains(rest, ":") {
		if strings.Count(rest, ":") != 1 {
			return "", errors.New(invalid)
		}
		host, port, _ = strings.Cut(rest, ":")
		n, err := strconv.Atoi(port)
		if err != nil || n < 1 || n > 65535 || strconv.Itoa(n) != port || n == 443 {
			return "", errors.New("ledger: hosted origin port must be canonical nondefault 1-65535")
		}
	}
	if err := validateHostedDNSHost(host); err != nil {
		return "", err
	}
	if port != "" {
		return host + ":" + port, nil
	}
	return host, nil
}

func validateHostedDNSHost(host string) error {
	const invalid = "ledger: origin must be a canonical https DNS origin"
	if host == "" || len(host) > 253 || net.ParseIP(host) != nil {
		return errors.New(invalid)
	}
	labels := strings.Split(host, ".")
	if len(labels) < 2 {
		return errors.New(invalid)
	}
	lastLetter := false
	for i, label := range labels {
		if len(label) < 1 || len(label) > 63 ||
			label[0] == '-' || label[len(label)-1] == '-' {
			return errors.New(invalid)
		}
		for j := 0; j < len(label); j++ {
			c := label[j]
			if !((c >= 'a' && c <= 'z') || (c >= '0' && c <= '9') || c == '-') {
				return errors.New(invalid)
			}
			if i == len(labels)-1 && c >= 'a' && c <= 'z' {
				lastLetter = true
			}
		}
	}
	if !lastLetter {
		return errors.New(invalid)
	}
	return nil
}

func guard(next http.Handler, host string, hosted ...bool) http.Handler {
	isHosted := len(hosted) > 0 && hosted[0]
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h := w.Header()
		h.Set("Content-Security-Policy", "frame-ancestors 'none'; script-src 'self'")
		if isHosted {
			h.Set("Strict-Transport-Security", "max-age=31536000; includeSubDomains")
		}
		p := r.URL.Path
		if p == "/api" || strings.HasPrefix(p, "/api/") ||
			p == "/auth" || strings.HasPrefix(p, "/auth/") {
			h.Set("Cache-Control", "no-store")
		}
		if r.Host != host {
			fail(w, http.StatusBadRequest, "invalid_host")
			return
		}
		next.ServeHTTP(w, r)
	})
}

func readJSON(w http.ResponseWriter, r *http.Request, dst any) error {
	return readJSONLimit(w, r, dst, maxJSONBytes)
}

func readJSONLimit(w http.ResponseWriter, r *http.Request, dst any, limit int64) error {
	r.Body = http.MaxBytesReader(w, r.Body, limit)
	dec := json.NewDecoder(r.Body)
	dec.DisallowUnknownFields()
	if err := dec.Decode(dst); err != nil {
		return err
	}
	var extra any
	if err := dec.Decode(&extra); err != io.EOF {
		if err == nil {
			return errors.New("ledger: unexpected trailing JSON")
		}
		return err
	}
	return nil
}

func send(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func fail(w http.ResponseWriter, status int, code string) {
	send(w, status, map[string]string{"error": code})
}

func id() string {
	var b [32]byte
	if _, err := rand.Read(b[:]); err != nil {
		panic(err)
	}
	return hex.EncodeToString(b[:])
}

func digest(s string) string {
	sum := sha256.Sum256([]byte(s))
	return hex.EncodeToString(sum[:])
}
