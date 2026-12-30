// SPDX-License-Identifier: GPL-3.0-or-later

package ledger

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"
	"time"
)

const legacyKeyPrefix = "gms_"

var legacyKeyScopes = []string{
	"schedule:read",
	"workflow:read",
	"processing:write",
	"notes:write",
	"content:write",
}

func validLegacyScope(scope string) bool {
	for _, allowed := range legacyKeyScopes {
		if scope == allowed {
			return true
		}
	}
	return false
}

func normalizeLegacyKeyScopes(scope string, scopes []string) ([]string, bool) {
	if scope != "" && len(scopes) > 0 {
		return nil, false
	}
	input := make([]string, 0, len(scopes)+1)
	if scope != "" {
		input = append(input, scope)
	}
	input = append(input, scopes...)
	if len(input) == 0 || len(input) > len(legacyKeyScopes) {
		return nil, false
	}
	seen := make(map[string]bool, len(input))
	out := make([]string, 0, len(input))
	for _, value := range input {
		if !validLegacyScope(value) || seen[value] {
			return nil, false
		}
		seen[value] = true
		out = append(out, value)
	}
	return out, true
}

func newLegacyKeyToken() string {
	return legacyKeyPrefix + id()
}

type schedulerKeyInput struct {
	Name      string   `json:"name"`
	Label     string   `json:"label"`
	Scope     string   `json:"scope"`
	Scopes    []string `json:"scopes"`
	ExpiresAt *string  `json:"expiresAt"`
}

type schedulerKeyView struct {
	ID        string   `json:"id"`
	Name      string   `json:"name"`
	Scope     string   `json:"scope,omitempty"`
	Scopes    []string `json:"scopes"`
	CreatedAt string   `json:"createdAt"`
	ExpiresAt *string  `json:"expiresAt"`
	RevokedAt *string  `json:"revokedAt"`
	RotatedAt *string  `json:"rotatedAt"`
	Active    bool     `json:"active"`
}

type schedulerKeyCreated struct {
	schedulerKeyView
	Key string `json:"key"`
}

func schedulerKeyTime(t time.Time) *string {
	value := t.UTC().Format(time.RFC3339Nano)
	return &value
}

func scanSchedulerKey(s scheduleScanner, now time.Time) (schedulerKeyView, error) {
	var view schedulerKeyView
	var rawScopes string
	var created time.Time
	var expires, revoked, rotated sql.NullTime
	if err := s.Scan(
		&view.ID, &view.Name, &rawScopes, &created, &expires, &revoked, &rotated,
	); err != nil {
		return schedulerKeyView{}, err
	}
	if err := json.Unmarshal([]byte(rawScopes), &view.Scopes); err != nil {
		return schedulerKeyView{}, err
	}
	if view.Scopes == nil {
		view.Scopes = []string{}
	}
	if len(view.Scopes) == 1 {
		view.Scope = view.Scopes[0]
	}
	view.CreatedAt = created.UTC().Format(time.RFC3339Nano)
	if expires.Valid {
		view.ExpiresAt = schedulerKeyTime(expires.Time)
	}
	if revoked.Valid {
		view.RevokedAt = schedulerKeyTime(revoked.Time)
	}
	if rotated.Valid {
		view.RotatedAt = schedulerKeyTime(rotated.Time)
	}
	view.Active = !revoked.Valid && (!expires.Valid || expires.Time.After(now))
	return view, nil
}

const schedulerKeyColumns = `id, name, scopes::text, created_at, expires_at, revoked_at, rotated_at`

func normalizeSchedulerKeyInput(in schedulerKeyInput, now time.Time) (string, []string, any, bool) {
	name := strings.TrimSpace(in.Name)
	if in.Label != "" {
		label := strings.TrimSpace(in.Label)
		if name != "" && name != label {
			return "", nil, nil, false
		}
		name = label
	}
	if len([]rune(name)) > 200 || hasScheduleControl(name) {
		return "", nil, nil, false
	}
	scopes, ok := normalizeLegacyKeyScopes(in.Scope, in.Scopes)
	if !ok {
		return "", nil, nil, false
	}
	var expires any
	if in.ExpiresAt != nil {
		raw := strings.TrimSpace(*in.ExpiresAt)
		if raw == "" {
			return "", nil, nil, false
		}
		parsed, err := time.Parse(time.RFC3339Nano, raw)
		if err != nil || !parsed.After(now) {
			return "", nil, nil, false
		}
		expires = parsed.UTC()
	}
	return name, scopes, expires, true
}

func (a App) mountScheduleKeys(mux *http.ServeMux) {
	mux.HandleFunc("GET /api/scheduler/keys", a.listScheduleKeys)
	mux.HandleFunc("POST /api/scheduler/keys", a.createScheduleKey)
	mux.HandleFunc("POST /api/scheduler/keys/{id}/rotate", a.rotateScheduleKey)
	mux.HandleFunc("DELETE /api/scheduler/keys/{id}", a.deleteScheduleKey)
}

func (a App) listScheduleKeys(w http.ResponseWriter, r *http.Request) {
	actor, ok := a.liveRole(w, r, false)
	if !ok {
		return
	}
	if !isScheduleAdmin(actor) {
		fail(w, http.StatusForbidden, "forbidden")
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), operationTimeout)
	defer cancel()
	tx, err := a.Store.DB.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelRepeatableRead, ReadOnly: true})
	if err != nil {
		fail(w, http.StatusInternalServerError, "internal_error")
		return
	}
	defer func() { _ = tx.Rollback() }()
	rows, err := tx.QueryContext(ctx, `
		select `+schedulerKeyColumns+`
		from api_key
		order by created_at desc, id`)
	if err != nil {
		fail(w, http.StatusInternalServerError, "internal_error")
		return
	}
	defer rows.Close()
	now := time.Now().UTC()
	out := make([]schedulerKeyView, 0)
	for rows.Next() {
		view, err := scanSchedulerKey(rows, now)
		if err != nil {
			fail(w, http.StatusInternalServerError, "internal_error")
			return
		}
		out = append(out, view)
	}
	if err := rows.Err(); err != nil {
		fail(w, http.StatusInternalServerError, "internal_error")
		return
	}
	if err := tx.Commit(); err != nil {
		fail(w, http.StatusInternalServerError, "internal_error")
		return
	}
	send(w, http.StatusOK, out)
}

func (a App) createScheduleKey(w http.ResponseWriter, r *http.Request) {
	actor, ok := a.liveRole(w, r, true)
	if !ok {
		return
	}
	if !isScheduleAdmin(actor) {
		fail(w, http.StatusForbidden, "forbidden")
		return
	}
	var in schedulerKeyInput
	if err := readJSON(w, r, &in); err != nil {
		fail(w, http.StatusUnprocessableEntity, "invalid_request")
		return
	}
	now := time.Now().UTC()
	name, scopes, expires, ok := normalizeSchedulerKeyInput(in, now)
	if !ok {
		fail(w, http.StatusUnprocessableEntity, "invalid_request")
		return
	}
	encodedScopes, err := json.Marshal(scopes)
	if err != nil {
		fail(w, http.StatusInternalServerError, "internal_error")
		return
	}
	raw := newLegacyKeyToken()

	ctx, cancel := context.WithTimeout(r.Context(), operationTimeout)
	defer cancel()
	tx, err := a.Store.DB.BeginTx(ctx, nil)
	if err != nil {
		fail(w, http.StatusInternalServerError, "internal_error")
		return
	}
	defer func() { _ = tx.Rollback() }()
	view, err := scanSchedulerKey(tx.QueryRowContext(ctx, `
		insert into api_key (id, name, token_hash, scopes, created_at, expires_at)
		values ($1, $2, $3, $4::jsonb, $5, $6)
		returning `+schedulerKeyColumns,
		id(), name, digest(raw), string(encodedScopes), now, expires), now)
	if err != nil {
		failSchedule(w, err)
		return
	}
	if err := tx.Commit(); err != nil {
		fail(w, http.StatusInternalServerError, "internal_error")
		return
	}
	send(w, http.StatusCreated, schedulerKeyCreated{schedulerKeyView: view, Key: raw})
}

func (a App) rotateScheduleKey(w http.ResponseWriter, r *http.Request) {
	actor, ok := a.liveRole(w, r, true)
	if !ok {
		return
	}
	if !isScheduleAdmin(actor) {
		fail(w, http.StatusForbidden, "forbidden")
		return
	}
	var in struct {
		ExpiresAt *string `json:"expiresAt"`
	}
	if err := readJSON(w, r, &in); err != nil && !errors.Is(err, io.EOF) {
		fail(w, http.StatusUnprocessableEntity, "invalid_request")
		return
	}
	now := time.Now().UTC()
	var nextExpires any
	if in.ExpiresAt != nil {
		raw := strings.TrimSpace(*in.ExpiresAt)
		parsed, err := time.Parse(time.RFC3339Nano, raw)
		if raw == "" || err != nil || !parsed.After(now) {
			fail(w, http.StatusUnprocessableEntity, "invalid_request")
			return
		}
		nextExpires = parsed.UTC()
	}

	ctx, cancel := context.WithTimeout(r.Context(), operationTimeout)
	defer cancel()
	tx, err := a.Store.DB.BeginTx(ctx, nil)
	if err != nil {
		fail(w, http.StatusInternalServerError, "internal_error")
		return
	}
	defer func() { _ = tx.Rollback() }()
	var revoked, expires sql.NullTime
	err = tx.QueryRowContext(ctx, `
		select revoked_at, expires_at
		from api_key
		where id = $1
		for update`, r.PathValue("id")).Scan(&revoked, &expires)
	if errors.Is(err, sql.ErrNoRows) {
		fail(w, http.StatusNotFound, "not_found")
		return
	}
	if err != nil {
		fail(w, http.StatusInternalServerError, "internal_error")
		return
	}
	if revoked.Valid {
		fail(w, http.StatusConflict, "key_revoked")
		return
	}
	if in.ExpiresAt == nil {
		if expires.Valid && !expires.Time.After(now) {
			fail(w, http.StatusConflict, "key_expired")
			return
		}
		if expires.Valid {
			nextExpires = expires.Time
		}
	}
	raw := newLegacyKeyToken()
	view, err := scanSchedulerKey(tx.QueryRowContext(ctx, `
		update api_key
		set token_hash = $1, rotated_at = $2, expires_at = $3
		where id = $4
		returning `+schedulerKeyColumns,
		digest(raw), now, nextExpires, r.PathValue("id")), now)
	if err != nil {
		failSchedule(w, err)
		return
	}
	if err := tx.Commit(); err != nil {
		fail(w, http.StatusInternalServerError, "internal_error")
		return
	}
	send(w, http.StatusOK, schedulerKeyCreated{schedulerKeyView: view, Key: raw})
}

func (a App) deleteScheduleKey(w http.ResponseWriter, r *http.Request) {
	actor, ok := a.liveRole(w, r, true)
	if !ok {
		return
	}
	if !isScheduleAdmin(actor) {
		fail(w, http.StatusForbidden, "forbidden")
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
	var keyID string
	err = tx.QueryRowContext(ctx, `
		update api_key
		set revoked_at = coalesce(revoked_at, now())
		where id = $1
		returning id`, r.PathValue("id")).Scan(&keyID)
	if errors.Is(err, sql.ErrNoRows) {
		fail(w, http.StatusNotFound, "not_found")
		return
	}
	if err != nil {
		fail(w, http.StatusInternalServerError, "internal_error")
		return
	}
	if err := tx.Commit(); err != nil {
		fail(w, http.StatusInternalServerError, "internal_error")
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// requireLegacyScope accepts only an unexpired, unrevoked legacy API bearer.
// Browser sessions and role grants are deliberately not a fallback.
func (a App) requireLegacyScope(w http.ResponseWriter, r *http.Request, scope string) bool {
	if !validLegacyScope(scope) {
		fail(w, http.StatusForbidden, "forbidden")
		return false
	}
	values := r.Header.Values("Authorization")
	if len(values) != 1 || !strings.HasPrefix(values[0], "Bearer ") {
		fail(w, http.StatusUnauthorized, "unauthorized")
		return false
	}
	token := strings.TrimPrefix(values[0], "Bearer ")
	if !strings.HasPrefix(token, legacyKeyPrefix) || len(token) <= len(legacyKeyPrefix) ||
		strings.ContainsAny(token, " \t\r\n") {
		fail(w, http.StatusUnauthorized, "unauthorized")
		return false
	}
	if a.Store == nil || a.Store.DB == nil {
		fail(w, http.StatusInternalServerError, "internal_error")
		return false
	}
	ctx, cancel := context.WithTimeout(r.Context(), operationTimeout)
	defer cancel()
	var rawScopes string
	err := a.Store.DB.QueryRowContext(ctx, `
		select scopes::text
		from api_key
		where token_hash = $1
			and revoked_at is null
			and (expires_at is null or expires_at > now())`,
		digest(token),
	).Scan(&rawScopes)
	if errors.Is(err, sql.ErrNoRows) {
		fail(w, http.StatusUnauthorized, "unauthorized")
		return false
	}
	if err != nil {
		fail(w, http.StatusInternalServerError, "internal_error")
		return false
	}
	var scopes []string
	if err := json.Unmarshal([]byte(rawScopes), &scopes); err != nil {
		fail(w, http.StatusInternalServerError, "internal_error")
		return false
	}
	for _, granted := range scopes {
		if granted == scope {
			return true
		}
	}
	fail(w, http.StatusForbidden, "forbidden")
	return false
}
