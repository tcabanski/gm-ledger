// SPDX-License-Identifier: GPL-3.0-or-later

package ledger

import (
	"context"
	"database/sql"
	"errors"
	"io"
	"net/http"
	"time"
)

func (a App) liveRole(w http.ResponseWriter, r *http.Request, mutation bool) (sessionInfo, bool) {
	s, err := a.loadSession(r)
	if errors.Is(err, errNoSession) {
		fail(w, http.StatusUnauthorized, "unauthorized")
		return sessionInfo{}, false
	}
	if errors.Is(err, errRoleForbidden) {
		fail(w, http.StatusForbidden, "forbidden")
		return sessionInfo{}, false
	}
	if err != nil {
		fail(w, http.StatusInternalServerError, "internal_error")
		return sessionInfo{}, false
	}
	if mutation && (r.Header.Get("Origin") != a.Origin || !secureEqual(csrfFromRequest(r), s.csrf)) {
		fail(w, http.StatusForbidden, "forbidden")
		return sessionInfo{}, false
	}
	return s, true
}

func meView(s sessionInfo) map[string]any {
	return map[string]any{
		"account": map[string]any{
			"id":       s.effective,
			"name":     s.name,
			"operator": s.operator,
		},
		"mode":               s.mode,
		"operator":           s.operator,
		"liveGrant":          s.liveGrant,
		"effectiveAccountId": s.effective,
		"realAccountId":      s.real,
		"effective": map[string]any{
			"id":       s.effective,
			"name":     s.name,
			"operator": s.operator,
		},
		"realAccount": map[string]any{
			"id":   s.real,
			"name": s.realName,
		},
		"csrf": s.csrf,
	}
}

// addMeView adds session information and operator-only hosted availability
// flags. The flags expose no credentials or endpoints.
func (a App) addMeView(view map[string]any, s sessionInfo) {
	view["hosted"] = a.hostedMode()
	view["managedEditorial"] = a.ManagedEditorial
	if s.mode == "normal" && s.operator && s.liveGrant {
		view["hostedNotifications"] = a.hostedMode() && a.Notify != nil
		view["hostedPublishing"] = a.hostedMode() && a.HostedPublish != nil
	}
}

func (a App) listActAs(w http.ResponseWriter, r *http.Request) {
	s, ok := a.liveRole(w, r, false)
	if !ok {
		return
	}
	if s.mode != "normal" || !s.liveGrant {
		fail(w, http.StatusForbidden, "forbidden")
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), operationTimeout)
	defer cancel()
	rows, err := a.Store.DB.QueryContext(ctx, `
		select a.id, a.name
		from account a
		where exists (select 1 from campaign c where c.gm_id = a.id)
		order by lower(a.name), a.id`)
	if err != nil {
		fail(w, http.StatusInternalServerError, "internal_error")
		return
	}
	defer rows.Close()
	type accountView struct {
		ID   string `json:"id"`
		Name string `json:"name"`
	}
	accounts := []accountView{}
	for rows.Next() {
		var v accountView
		if err := rows.Scan(&v.ID, &v.Name); err != nil {
			fail(w, http.StatusInternalServerError, "internal_error")
			return
		}
		accounts = append(accounts, v)
	}
	if err := rows.Err(); err != nil {
		fail(w, http.StatusInternalServerError, "internal_error")
		return
	}
	send(w, http.StatusOK, map[string]any{"accounts": accounts})
}

func (a App) actAs(w http.ResponseWriter, r *http.Request) {
	s, ok := a.liveRole(w, r, true)
	if !ok {
		return
	}
	if s.mode != "normal" || !s.liveGrant {
		fail(w, http.StatusForbidden, "forbidden")
		return
	}
	var in struct {
		AccountID string `json:"accountId"`
	}
	if err := readJSON(w, r, &in); err != nil || in.AccountID == "" || len([]rune(in.AccountID)) > 128 {
		fail(w, http.StatusUnprocessableEntity, "invalid_request")
		return
	}
	cookie, err := r.Cookie(sessionCookie)
	if err != nil || cookie.Value == "" {
		fail(w, http.StatusUnauthorized, "unauthorized")
		return
	}

	ctx, cancel := context.WithTimeout(r.Context(), operationTimeout)
	defer cancel()
	tx, err := a.Store.DB.BeginTx(ctx, nil)
	if err != nil {
		fail(w, http.StatusInternalServerError, "internal_error")
		return
	}
	defer func() { _ = tx.Rollback() }()

	var realID, realName, mode string
	var expires time.Time
	var grant bool
	err = tx.QueryRowContext(ctx, `
		select s.account_id, a.name, s.mode, s.expires_at,
			exists (select 1 from operator_grant g where g.account_id = s.account_id)
		from login_session s
		join account a on a.id = s.account_id
		where s.token_hash = $1 and s.expires_at > now()
		for update of s`, digest(cookie.Value),
	).Scan(&realID, &realName, &mode, &expires, &grant)
	if errors.Is(err, sql.ErrNoRows) {
		fail(w, http.StatusUnauthorized, "unauthorized")
		return
	}
	if err != nil {
		fail(w, http.StatusInternalServerError, "internal_error")
		return
	}
	if mode != "normal" || !grant {
		fail(w, http.StatusForbidden, "forbidden")
		return
	}
	var targetName string
	err = tx.QueryRowContext(ctx, `
		select a.name
		from account a
		where a.id = $1
			and exists (select 1 from campaign c where c.gm_id = a.id)`,
		in.AccountID,
	).Scan(&targetName)
	if errors.Is(err, sql.ErrNoRows) {
		fail(w, http.StatusForbidden, "forbidden")
		return
	}
	if err != nil {
		fail(w, http.StatusInternalServerError, "internal_error")
		return
	}

	token, csrf := id(), id()
	res, err := tx.ExecContext(ctx, `
		update login_session
		set token_hash = $1, csrf = $2, mode = 'acting', acting_account_id = $3
		where token_hash = $4 and expires_at > now()`,
		digest(token), csrf, in.AccountID, digest(cookie.Value),
	)
	if err != nil {
		fail(w, http.StatusInternalServerError, "internal_error")
		return
	}
	if n, err := res.RowsAffected(); err != nil || n != 1 {
		fail(w, http.StatusUnauthorized, "unauthorized")
		return
	}
	if _, err := tx.ExecContext(ctx, `
		insert into acting_audit (real_account_id, effective_account_id, action)
		values ($1, $2, 'role.act_as')`,
		realID, in.AccountID,
	); err != nil {
		fail(w, http.StatusInternalServerError, "internal_error")
		return
	}
	if err := tx.Commit(); err != nil {
		fail(w, http.StatusInternalServerError, "internal_error")
		return
	}

	setRotatedSessionCookie(w, token, expires, a.DiscordOAuth != nil)
	view := meView(sessionInfo{
		real:      realID,
		realName:  realName,
		effective: in.AccountID,
		name:      targetName,
		mode:      "acting",
		csrf:      csrf,
		liveGrant: true,
		expires:   expires,
	})
	a.addMeView(view, sessionInfo{mode: "acting", liveGrant: true})
	send(w, http.StatusOK, view)
}

func (a App) stopActing(w http.ResponseWriter, r *http.Request) {
	s, ok := a.liveRole(w, r, true)
	if !ok {
		return
	}
	if s.mode != "acting" || !s.liveGrant {
		fail(w, http.StatusForbidden, "forbidden")
		return
	}
	var in map[string]any
	if err := readJSON(w, r, &in); err != nil {
		if !errors.Is(err, io.EOF) {
			fail(w, http.StatusUnprocessableEntity, "invalid_request")
			return
		}
	} else if in == nil || len(in) != 0 {
		fail(w, http.StatusUnprocessableEntity, "invalid_request")
		return
	}
	cookie, err := r.Cookie(sessionCookie)
	if err != nil || cookie.Value == "" {
		fail(w, http.StatusUnauthorized, "unauthorized")
		return
	}

	ctx, cancel := context.WithTimeout(r.Context(), operationTimeout)
	defer cancel()
	tx, err := a.Store.DB.BeginTx(ctx, nil)
	if err != nil {
		fail(w, http.StatusInternalServerError, "internal_error")
		return
	}
	defer func() { _ = tx.Rollback() }()

	var realID, realName, mode string
	var expires time.Time
	var acting sql.NullString
	var grant, gm bool
	err = tx.QueryRowContext(ctx, `
		select s.account_id, a.name, s.mode, s.expires_at, s.acting_account_id,
			exists (select 1 from operator_grant g where g.account_id = s.account_id),
			exists (select 1 from campaign c where c.gm_id = s.acting_account_id)
		from login_session s
		join account a on a.id = s.account_id
		where s.token_hash = $1 and s.expires_at > now()
		for update of s`, digest(cookie.Value),
	).Scan(&realID, &realName, &mode, &expires, &acting, &grant, &gm)
	if errors.Is(err, sql.ErrNoRows) {
		fail(w, http.StatusUnauthorized, "unauthorized")
		return
	}
	if err != nil {
		fail(w, http.StatusInternalServerError, "internal_error")
		return
	}
	if mode != "acting" || !acting.Valid || !grant || !gm {
		fail(w, http.StatusForbidden, "forbidden")
		return
	}

	token, csrf := id(), id()
	res, err := tx.ExecContext(ctx, `
		update login_session
		set token_hash = $1, csrf = $2, mode = 'normal', acting_account_id = null
		where token_hash = $3 and expires_at > now()`,
		digest(token), csrf, digest(cookie.Value),
	)
	if err != nil {
		fail(w, http.StatusInternalServerError, "internal_error")
		return
	}
	if n, err := res.RowsAffected(); err != nil || n != 1 {
		fail(w, http.StatusUnauthorized, "unauthorized")
		return
	}
	if _, err := tx.ExecContext(ctx, `
		insert into acting_audit (real_account_id, effective_account_id, action)
		values ($1, $2, 'role.stop')`,
		realID, acting.String,
	); err != nil {
		fail(w, http.StatusInternalServerError, "internal_error")
		return
	}
	if err := tx.Commit(); err != nil {
		fail(w, http.StatusInternalServerError, "internal_error")
		return
	}

	setRotatedSessionCookie(w, token, expires, a.DiscordOAuth != nil)
	stopped := sessionInfo{
		real:      realID,
		realName:  realName,
		effective: realID,
		name:      realName,
		mode:      "normal",
		csrf:      csrf,
		operator:  true,
		liveGrant: true,
		expires:   expires,
	}
	view := meView(stopped)
	a.addMeView(view, stopped)
	send(w, http.StatusOK, view)
}

func setRotatedSessionCookie(w http.ResponseWriter, token string, expires time.Time, secure ...bool) {
	maxAge := int(time.Until(expires).Seconds())
	if maxAge < 1 {
		maxAge = 1
	}
	http.SetCookie(w, &http.Cookie{
		Name:     sessionCookie,
		Value:    token,
		Path:     "/",
		Expires:  expires.UTC(),
		MaxAge:   maxAge,
		HttpOnly: true,
		Secure:   len(secure) > 0 && secure[0],
		SameSite: http.SameSiteLaxMode,
	})
}
