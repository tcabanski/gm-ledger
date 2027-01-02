// SPDX-License-Identifier: GPL-3.0-or-later

package ledger

import (
	"context"
	"crypto/subtle"
	"database/sql"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
)

const (
	oauthClientID   = "gm-ledger"
	stateCookieName = "ledger_oauth_state"
	sessionCookie   = "ledger_session"
	stateTTL        = 10 * time.Minute
	sessionTTL      = 12 * time.Hour
	providerTimeout = 5 * time.Second

	discordAuthorizeEndpoint = "https://discord.com/oauth2/authorize"
	discordTokenEndpoint     = "https://discord.com/api/oauth2/token"
	discordUserEndpoint      = "https://discord.com/api/users/@me"

	maxOAuthStateField    = 256
	maxOAuthCodeField     = 4096
	maxOAuthCallbackQuery = 8 << 10
)

var (
	errNoSession     = errors.New("ledger: no session")
	errRoleForbidden = errors.New("ledger: role forbidden")
	oauthHTTP        = &http.Client{
		Timeout: providerTimeout,
		Transport: &http.Transport{
			Proxy:               nil,
			DialContext:         (&net.Dialer{Timeout: providerTimeout, KeepAlive: 30 * time.Second}).DialContext,
			TLSHandshakeTimeout: providerTimeout,
			IdleConnTimeout:     30 * time.Second,
			MaxIdleConns:        2,
		},
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
)

type sessionInfo struct {
	real      string
	realName  string
	effective string
	name      string
	mode      string
	csrf      string
	operator  bool
	liveGrant bool
	expires   time.Time
}

func validateDiscordOAuthConfig(c *DiscordOAuthConfig) error {
	if c == nil || !validOAuthCredential(c.ClientID) || !validOAuthCredential(c.ClientSecret) {
		return errors.New("ledger: Discord OAuth client credentials are required")
	}
	return nil
}

func validOAuthCredential(raw string) bool {
	if raw == "" || len(raw) > 1024 {
		return false
	}
	for i := 0; i < len(raw); i++ {
		if raw[i] < 0x20 || raw[i] == 0x7f {
			return false
		}
	}
	return true
}

func (a App) authConfig() (redirectURI, providerBase string, err error) {
	if a.DiscordOAuth != nil {
		if err := validateDiscordOAuthConfig(a.DiscordOAuth); err != nil {
			return "", "", err
		}
		if _, err := ValidateHostedOrigin(a.Origin); err != nil {
			return "", "", err
		}
		if a.Provider != "" {
			return "", "", errors.New("ledger: hosted OAuth must not configure a synthetic provider")
		}
		if a.DiscordPublicKey != "" || a.DiscordAppID != "" {
			return "", "", errors.New("ledger: hosted OAuth must not configure Discord interactions")
		}
		return a.Origin + "/auth/callback", "", nil
	}
	if _, err := validateOrigin(a.Origin); err != nil {
		return "", "", err
	}
	host, err := validateOrigin(a.Provider)
	if err != nil {
		return "", "", err
	}
	providerBase = "http://" + host
	if a.Origin == providerBase {
		return "", "", errors.New("ledger: Origin and Provider must differ")
	}
	return a.Origin + "/auth/callback", providerBase, nil
}

func (a App) login(w http.ResponseWriter, r *http.Request) {
	redirectURI, providerBase, err := a.authConfig()
	if err != nil || a.Store == nil || a.Store.DB == nil {
		fail(w, http.StatusInternalServerError, "internal_error")
		return
	}
	hosted := a.DiscordOAuth != nil

	q := r.URL.Query()
	playerMode := false
	switch q.Get("mode") {
	case "", "normal":
	case "player":
		playerMode = true
	default:
		fail(w, http.StatusBadRequest, "invalid_request")
		return
	}
	if q.Get("player") == "1" || q.Get("player") == "true" ||
		q.Get("player_mode") == "1" || q.Get("player_mode") == "true" ||
		q.Get("as") == "player" {
		playerMode = true
	}

	state := id()
	ctx, cancel := context.WithTimeout(r.Context(), operationTimeout)
	defer cancel()
	expires := time.Now().UTC().Add(stateTTL)
	if _, err := a.Store.DB.ExecContext(ctx,
		`insert into oauth_state (state_hash, expires_at, player_mode) values ($1, $2, $3)`,
		digest(state), expires, playerMode,
	); err != nil {
		fail(w, http.StatusInternalServerError, "internal_error")
		return
	}

	http.SetCookie(w, &http.Cookie{
		Name:     stateCookieName,
		Value:    state,
		Path:     "/auth/callback",
		Expires:  expires,
		MaxAge:   int(stateTTL.Seconds()),
		HttpOnly: true,
		Secure:   hosted,
		SameSite: http.SameSiteLaxMode,
	})
	authorizeQuery := url.Values{}
	authorizeQuery.Set("response_type", "code")
	authorizeQuery.Set("redirect_uri", redirectURI)
	authorizeQuery.Set("state", state)
	authorizeURL := providerBase + "/authorize?"
	if hosted {
		authorizeQuery.Set("client_id", a.DiscordOAuth.ClientID)
		authorizeQuery.Set("scope", "identify")
		authorizeURL = discordAuthorizeEndpoint + "?"
	} else {
		authorizeQuery.Set("client_id", oauthClientID)
	}
	http.Redirect(w, r, authorizeURL+authorizeQuery.Encode(), http.StatusFound)
}

func (a App) callback(w http.ResponseWriter, r *http.Request) {
	redirectURI, providerBase, err := a.authConfig()
	if err != nil || a.Store == nil || a.Store.DB == nil {
		fail(w, http.StatusInternalServerError, "internal_error")
		return
	}
	hosted := a.DiscordOAuth != nil
	if len(r.URL.RawQuery) > maxOAuthCallbackQuery {
		fail(w, http.StatusBadRequest, "invalid_request")
		return
	}

	q := r.URL.Query()
	states, codes := q["state"], q["code"]

	cookie, cookieErr := r.Cookie(stateCookieName)
	http.SetCookie(w, expiredCookie(stateCookieName, "/auth/callback", hosted))
	if cookieErr != nil || len(states) != 1 || len(codes) != 1 ||
		states[0] == "" || codes[0] == "" ||
		len(states[0]) > maxOAuthStateField || len(codes[0]) > maxOAuthCodeField ||
		len(cookie.Value) > maxOAuthStateField ||
		subtle.ConstantTimeCompare([]byte(cookie.Value), []byte(states[0])) != 1 {
		fail(w, http.StatusBadRequest, "invalid_request")
		return
	}

	ctx, cancel := context.WithTimeout(r.Context(), operationTimeout)
	defer cancel()
	var consumed string
	var playerMode bool
	err = a.Store.DB.QueryRowContext(ctx,
		`delete from oauth_state where state_hash = $1 and expires_at > now() returning state_hash, player_mode`,
		digest(states[0]),
	).Scan(&consumed, &playerMode)
	if errors.Is(err, sql.ErrNoRows) {
		fail(w, http.StatusBadRequest, "invalid_request")
		return
	}
	if err != nil {
		fail(w, http.StatusInternalServerError, "internal_error")
		return
	}

	var accountID, name string
	if hosted {
		accessToken, err := exchangeDiscordCode(ctx, a.DiscordOAuth, codes[0], redirectURI)
		if err != nil {
			fail(w, http.StatusBadGateway, "oauth_failed")
			return
		}
		accountID, name, err = fetchDiscordUser(ctx, accessToken)
		if err != nil {
			fail(w, http.StatusBadGateway, "oauth_failed")
			return
		}
		if !validDiscordSnowflake(accountID) {
			fail(w, http.StatusBadGateway, "oauth_failed")
			return
		}
	} else {
		accessToken, err := exchangeCode(ctx, providerBase, codes[0], redirectURI)
		if err != nil {
			fail(w, http.StatusBadGateway, "oauth_failed")
			return
		}
		accountID, name, err = fetchUser(ctx, providerBase, accessToken)
		if err != nil {
			fail(w, http.StatusBadGateway, "oauth_failed")
			return
		}
		if accountID != "fixture-operator" && accountID != "fixture-outsider" {
			fail(w, http.StatusForbidden, "forbidden")
			return
		}
	}
	if name == "" || len([]rune(name)) > 200 {
		fail(w, http.StatusBadGateway, "oauth_failed")
		return
	}

	token, csrf := id(), id()
	expires := time.Now().UTC().Add(sessionTTL)
	tx, err := a.Store.DB.BeginTx(ctx, nil)
	if err != nil {
		fail(w, http.StatusInternalServerError, "internal_error")
		return
	}
	defer func() { _ = tx.Rollback() }()

	if _, err = tx.ExecContext(ctx,
		`insert into account (id, name) values ($1, $2)
		 on conflict (id) do update set name = excluded.name`,
		accountID, name,
	); err != nil {
		fail(w, http.StatusInternalServerError, "internal_error")
		return
	}
	if old, err := r.Cookie(sessionCookie); err == nil && old.Value != "" {
		if _, err = tx.ExecContext(ctx,
			`delete from login_session where token_hash = $1`,
			digest(old.Value),
		); err != nil {
			fail(w, http.StatusInternalServerError, "internal_error")
			return
		}
	}
	mode := "normal"
	if playerMode {
		mode = "player"
	}
	if _, err = tx.ExecContext(ctx,
		`insert into login_session (token_hash, account_id, csrf, expires_at, mode) values ($1, $2, $3, $4, $5)`,
		digest(token), accountID, csrf, expires, mode,
	); err != nil {
		fail(w, http.StatusInternalServerError, "internal_error")
		return
	}
	if err = tx.Commit(); err != nil {
		fail(w, http.StatusInternalServerError, "internal_error")
		return
	}

	http.SetCookie(w, &http.Cookie{
		Name:     sessionCookie,
		Value:    token,
		Path:     "/",
		Expires:  expires,
		MaxAge:   int(sessionTTL.Seconds()),
		HttpOnly: true,
		Secure:   hosted,
		SameSite: http.SameSiteLaxMode,
	})
	http.Redirect(w, r, a.Origin+"/", http.StatusSeeOther)
}

func (a App) logout(w http.ResponseWriter, r *http.Request) {
	if _, ok := a.authorize(w, r, false, true); !ok {
		return
	}
	cookie, err := r.Cookie(sessionCookie)
	if err != nil || cookie.Value == "" || a.Store == nil || a.Store.DB == nil {
		fail(w, http.StatusUnauthorized, "unauthorized")
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), operationTimeout)
	defer cancel()
	if _, err := a.Store.DB.ExecContext(ctx,
		`delete from login_session where token_hash = $1`,
		digest(cookie.Value),
	); err != nil {
		fail(w, http.StatusInternalServerError, "internal_error")
		return
	}
	http.SetCookie(w, expiredCookie(sessionCookie, "/", a.DiscordOAuth != nil))
	w.WriteHeader(http.StatusNoContent)
}

func (a App) me(w http.ResponseWriter, r *http.Request) {
	s, err := a.loadSession(r)
	if errors.Is(err, errNoSession) {
		send(w, http.StatusUnauthorized, map[string]any{
			"error":  "unauthorized",
			"hosted": a.hostedMode(),
		})
		return
	}
	if errors.Is(err, errRoleForbidden) {
		send(w, http.StatusForbidden, map[string]any{
			"error":  "forbidden",
			"hosted": a.hostedMode(),
		})
		return
	}
	if err != nil {
		fail(w, http.StatusInternalServerError, "internal_error")
		return
	}
	view := meView(s)
	a.addMeView(view, s)
	send(w, http.StatusOK, view)
}

func (a App) authorize(w http.ResponseWriter, r *http.Request, operator, mutation bool) (string, bool) {
	s, ok := a.liveRole(w, r, mutation)
	if !ok {
		return "", false
	}
	if operator && !s.operator {
		fail(w, http.StatusForbidden, "forbidden")
		return "", false
	}
	return s.effective, true
}

func (a App) loadSession(r *http.Request) (sessionInfo, error) {
	cookie, err := r.Cookie(sessionCookie)
	if err != nil || cookie.Value == "" {
		return sessionInfo{}, errNoSession
	}
	if a.Store == nil || a.Store.DB == nil {
		return sessionInfo{}, errors.New("ledger: store unavailable")
	}
	ctx, cancel := context.WithTimeout(r.Context(), operationTimeout)
	defer cancel()
	var s sessionInfo
	var grant, gm bool
	err = a.Store.DB.QueryRowContext(ctx, `
		select s.account_id, ra.name, coalesce(s.acting_account_id, s.account_id), ea.name,
			s.mode, s.csrf, s.expires_at,
			exists (select 1 from operator_grant g where g.account_id = s.account_id),
			exists (select 1 from campaign c where c.gm_id = s.acting_account_id)
		from login_session s
		join account ra on ra.id = s.account_id
		join account ea on ea.id = coalesce(s.acting_account_id, s.account_id)
		where s.token_hash = $1
			and s.expires_at > now()`,
		digest(cookie.Value),
	).Scan(&s.real, &s.realName, &s.effective, &s.name,
		&s.mode, &s.csrf, &s.expires, &grant, &gm)
	if errors.Is(err, sql.ErrNoRows) {
		return sessionInfo{}, errNoSession
	}
	if err != nil {
		return sessionInfo{}, err
	}
	s.liveGrant = grant
	switch s.mode {
	case "normal":
		s.operator = grant
	case "player":
		s.operator = false
	case "acting":
		if !grant || !gm {
			return sessionInfo{}, errRoleForbidden
		}
		s.operator = false
	default:
		return sessionInfo{}, errRoleForbidden
	}
	return s, nil
}

func csrfFromRequest(r *http.Request) string {
	for _, name := range []string{"X-CSRF-Token", "X-CSRF", "X-CSRFToken"} {
		if v := r.Header.Get(name); v != "" {
			return v
		}
	}
	return ""
}

func secureEqual(got, want string) bool {
	if got == "" || want == "" {
		return false
	}
	return subtle.ConstantTimeCompare([]byte(digest(got)), []byte(digest(want))) == 1
}

func expiredCookie(name, path string, secure ...bool) *http.Cookie {
	return &http.Cookie{
		Name:     name,
		Value:    "",
		Path:     path,
		Expires:  time.Unix(1, 0).UTC(),
		MaxAge:   -1,
		HttpOnly: true,
		Secure:   len(secure) > 0 && secure[0],
		SameSite: http.SameSiteLaxMode,
	}
}

func validDiscordSnowflake(raw string) bool {
	n, err := strconv.ParseUint(raw, 10, 64)
	return err == nil && n > 0 && strconv.FormatUint(n, 10) == raw
}

func exchangeDiscordCode(ctx context.Context, cfg *DiscordOAuthConfig, code, redirectURI string) (string, error) {
	if err := validateDiscordOAuthConfig(cfg); err != nil {
		return "", err
	}
	form := url.Values{}
	form.Set("grant_type", "authorization_code")
	form.Set("code", code)
	form.Set("redirect_uri", redirectURI)
	form.Set("client_id", cfg.ClientID)
	form.Set("client_secret", cfg.ClientSecret)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost,
		discordTokenEndpoint, strings.NewReader(form.Encode()))
	if err != nil {
		return "", errors.New("ledger: Discord token request invalid")
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Accept", "application/json")
	resp, err := oauthHTTP.Do(req)
	if err != nil {
		return "", errors.New("ledger: Discord token exchange failed")
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return "", errors.New("ledger: Discord token exchange failed")
	}
	var body struct {
		AccessToken string `json:"access_token"`
	}
	if err := decodeBounded(resp.Body, &body); err != nil {
		return "", errors.New("ledger: Discord token response invalid")
	}
	if body.AccessToken == "" {
		return "", errors.New("ledger: Discord token response invalid")
	}
	return body.AccessToken, nil
}

func fetchDiscordUser(ctx context.Context, token string) (string, string, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, discordUserEndpoint, nil)
	if err != nil {
		return "", "", errors.New("ledger: Discord user request invalid")
	}
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Accept", "application/json")
	resp, err := oauthHTTP.Do(req)
	if err != nil {
		return "", "", errors.New("ledger: Discord user request failed")
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return "", "", errors.New("ledger: Discord user request failed")
	}
	var body struct {
		ID         string `json:"id"`
		Username   string `json:"username"`
		GlobalName string `json:"global_name"`
	}
	if err := decodeBounded(resp.Body, &body); err != nil {
		return "", "", errors.New("ledger: Discord user response invalid")
	}
	if !validDiscordSnowflake(body.ID) {
		return "", "", errors.New("ledger: Discord user response invalid")
	}
	name := body.GlobalName
	if name == "" {
		name = body.Username
	}
	if name == "" || len([]rune(name)) > 200 {
		return "", "", errors.New("ledger: Discord user response invalid")
	}
	return body.ID, name, nil
}

func exchangeCode(ctx context.Context, providerBase, code, redirectURI string) (string, error) {
	form := url.Values{}
	form.Set("grant_type", "authorization_code")
	form.Set("code", code)
	form.Set("redirect_uri", redirectURI)
	form.Set("client_id", oauthClientID)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost,
		providerBase+"/token", strings.NewReader(form.Encode()))
	if err != nil {
		return "", err
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Accept", "application/json")
	resp, err := oauthHTTP.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return "", errors.New("ledger: token exchange failed")
	}
	var body struct {
		AccessToken string `json:"access_token"`
	}
	if err := decodeBounded(resp.Body, &body); err != nil {
		return "", err
	}
	if body.AccessToken == "" {
		return "", errors.New("ledger: missing access token")
	}
	return body.AccessToken, nil
}

func fetchUser(ctx context.Context, providerBase, token string) (string, string, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet,
		providerBase+"/userinfo", nil)
	if err != nil {
		return "", "", err
	}
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Accept", "application/json")
	resp, err := oauthHTTP.Do(req)
	if err != nil {
		return "", "", err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return "", "", errors.New("ledger: userinfo failed")
	}
	var body struct {
		ID   string `json:"id"`
		Name string `json:"name"`
	}
	if err := decodeBounded(resp.Body, &body); err != nil {
		return "", "", err
	}
	return body.ID, body.Name, nil
}

func decodeBounded(body io.Reader, dst any) error {
	data, err := io.ReadAll(io.LimitReader(body, maxJSONBytes+1))
	if err != nil {
		return err
	}
	if len(data) > maxJSONBytes {
		return errors.New("ledger: provider response too large")
	}
	return json.Unmarshal(data, dst)
}
