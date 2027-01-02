// SPDX-License-Identifier: GPL-3.0-or-later

package ledger

import (
	"context"
	"crypto/subtle"
	"database/sql"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"unicode"
	"unicode/utf8"
)

const (
	workerOfflineSeconds = 8
	claimEmptyReceiptMax = 256
)

type workerHeartbeat struct {
	FolderID string `json:"folderId"`
	Label    string `json:"label"`
}

type workerClaim struct {
	RequestID string `json:"requestId"`
}

type workerJob struct {
	ID      string          `json:"id"`
	Attempt int64           `json:"attempt"`
	Input   json.RawMessage `json:"input"`
}

func isLowerHexDigest(s string) bool {
	if len(s) != 64 {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		if (c < '0' || c > '9') && (c < 'a' || c > 'f') {
			return false
		}
	}
	return true
}

func safeWorkerLabel(s string) bool {
	if s == "" || !utf8.ValidString(s) || len([]rune(s)) > 120 ||
		strings.Trim(s, " ") != s || s == "." || s == ".." || strings.HasPrefix(s, ".") {
		return false
	}
	for _, r := range s {
		if r == '/' || r == '\\' || unicode.IsControl(r) {
			return false
		}
	}
	return true
}

// authorizeWorker authenticates the fixed synthetic worker inside the caller's
// transaction. Every protocol operation locks this worker row first so
// heartbeat and claim cannot deadlock with each other.
func (a App) authorizeWorker(w http.ResponseWriter, r *http.Request, ctx context.Context, tx *sql.Tx) bool {
	values := r.Header.Values("Authorization")
	if len(values) != 1 || !strings.HasPrefix(values[0], "Bearer ") {
		fail(w, http.StatusUnauthorized, "unauthorized")
		return false
	}
	token := strings.TrimPrefix(values[0], "Bearer ")
	if token == "" || strings.ContainsAny(token, " \t\r\n") {
		fail(w, http.StatusUnauthorized, "unauthorized")
		return false
	}

	var tokenHash, environment string
	err := tx.QueryRowContext(ctx, `
		select token_hash, environment
		from worker
		where id = $1
		for update`,
		campaignWorkerID,
	).Scan(&tokenHash, &environment)
	if errors.Is(err, sql.ErrNoRows) {
		fail(w, http.StatusUnauthorized, "unauthorized")
		return false
	}
	if err != nil {
		fail(w, http.StatusInternalServerError, "internal_error")
		return false
	}
	if subtle.ConstantTimeCompare([]byte(tokenHash), []byte(digest(token))) != 1 {
		fail(w, http.StatusUnauthorized, "unauthorized")
		return false
	}
	envValues := r.Header.Values("X-Ledger-Environment")
	if len(envValues) != 1 || envValues[0] != environment || environment != a.Store.Environment {
		fail(w, http.StatusForbidden, "forbidden")
		return false
	}
	return true
}

func (a App) heartbeat(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := context.WithTimeout(r.Context(), operationTimeout)
	defer cancel()
	tx, err := a.Store.DB.BeginTx(ctx, nil)
	if err != nil {
		fail(w, http.StatusInternalServerError, "internal_error")
		return
	}
	defer func() { _ = tx.Rollback() }()

	if !a.authorizeWorker(w, r, ctx, tx) {
		return
	}
	var in workerHeartbeat
	if err := readJSON(w, r, &in); err != nil {
		fail(w, http.StatusUnprocessableEntity, "invalid_request")
		return
	}
	if !isLowerHexDigest(in.FolderID) || !safeWorkerLabel(in.Label) {
		fail(w, http.StatusUnprocessableEntity, "invalid_request")
		return
	}
	if !a.workerFolderAllowed(in.FolderID) || !workerFolderMatchesDigest(a.Store.Environment, in.FolderID, in.Label) {
		fail(w, http.StatusUnprocessableEntity, "invalid_folder")
		return
	}

	if _, err := tx.ExecContext(ctx, `
		update worker set last_seen = now() where id = $1`,
		campaignWorkerID,
	); err != nil {
		fail(w, http.StatusInternalServerError, "internal_error")
		return
	}
	if _, err := tx.ExecContext(ctx, `
		insert into worker_folder (worker_id, id, label, seen_at)
		values ($1, $2, $3, now())
		on conflict (worker_id, id) do update
		set label = excluded.label, seen_at = now()`,
		campaignWorkerID, in.FolderID, in.Label,
	); err != nil {
		fail(w, http.StatusInternalServerError, "internal_error")
		return
	}
	if err := tx.Commit(); err != nil {
		fail(w, http.StatusInternalServerError, "internal_error")
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (a App) claim(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := context.WithTimeout(r.Context(), operationTimeout)
	defer cancel()
	tx, err := a.Store.DB.BeginTx(ctx, nil)
	if err != nil {
		fail(w, http.StatusInternalServerError, "internal_error")
		return
	}
	defer func() { _ = tx.Rollback() }()

	if !a.authorizeWorker(w, r, ctx, tx) {
		return
	}
	var in workerClaim
	if err := readJSON(w, r, &in); err != nil || !isLowerHexDigest(in.RequestID) {
		fail(w, http.StatusUnprocessableEntity, "invalid_request")
		return
	}

	var recorded string
	err = tx.QueryRowContext(ctx, `
		select response::text
		from claim_receipt
		where worker_id = $1 and request_id = $2`,
		campaignWorkerID, in.RequestID,
	).Scan(&recorded)
	if err == nil {
		if err := tx.Commit(); err != nil {
			fail(w, http.StatusInternalServerError, "internal_error")
			return
		}
		if strings.TrimSpace(recorded) == "null" {
			w.WriteHeader(http.StatusNoContent)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(recorded))
		return
	}
	if !errors.Is(err, sql.ErrNoRows) {
		fail(w, http.StatusInternalServerError, "internal_error")
		return
	}

	validFolders, err := validWorkerFolders(ctx, tx, a.Store.Environment, a.workerFolderIDs())
	if err != nil {
		fail(w, http.StatusInternalServerError, "internal_error")
		return
	}
	var jobID, input string
	err = tx.QueryRowContext(ctx, `
		select j.id, j.input::text
		from job j
		join campaign c on c.id = j.campaign_id
		join worker_folder f on f.worker_id = j.worker_id and f.id = c.folder_id
		join worker w on w.id = j.worker_id
		where j.worker_id = $1
			and c.worker_id = $1
			and w.environment = $2
			and f.id = ANY($3::text[])
			and c.folder_id = ANY($3::text[])
			and j.revision = c.revision
			and (
				j.status = 'queued'
				or (j.status in ('leased', 'running') and j.deadline is not null and j.deadline <= clock_timestamp())
			)
		order by j.created_at, j.id
		for update of j skip locked
		limit 1`,
		campaignWorkerID, a.Store.Environment, validFolders,
	).Scan(&jobID, &input)
	if errors.Is(err, sql.ErrNoRows) {
		// Persist JSON null so a replayed empty poll returns the same outcome.
		// Empty receipts are capped; older IDs may poll again after eviction.
		if _, err := tx.ExecContext(ctx, `
			insert into claim_receipt (worker_id, request_id, response)
			values ($1, $2, 'null'::jsonb)`,
			campaignWorkerID, in.RequestID,
		); err != nil {
			fail(w, http.StatusInternalServerError, "internal_error")
			return
		}
		if _, err := tx.ExecContext(ctx, `
			delete from claim_receipt
			where worker_id = $1
				and response = 'null'::jsonb
				and ctid not in (
					select ctid
					from claim_receipt
					where worker_id = $1 and response = 'null'::jsonb
					order by ctid desc
					limit $2
				)`,
			campaignWorkerID, claimEmptyReceiptMax,
		); err != nil {
			fail(w, http.StatusInternalServerError, "internal_error")
			return
		}
		if err := tx.Commit(); err != nil {
			fail(w, http.StatusInternalServerError, "internal_error")
			return
		}
		w.WriteHeader(http.StatusNoContent)
		return
	}
	if err != nil {
		fail(w, http.StatusInternalServerError, "internal_error")
		return
	}

	var attempt int64
	err = tx.QueryRowContext(ctx, `
		update job
		set status = 'leased',
			attempt = attempt + 1,
			deadline = clock_timestamp() + ($2::int * interval '1 second')
		where id = $1
		returning attempt`,
		jobID, workerOfflineSeconds,
	).Scan(&attempt)
	if err != nil {
		fail(w, http.StatusInternalServerError, "internal_error")
		return
	}

	response, err := json.Marshal(workerJob{ID: jobID, Attempt: attempt, Input: json.RawMessage(input)})
	if err != nil {
		fail(w, http.StatusInternalServerError, "internal_error")
		return
	}
	var recordedResponse string
	err = tx.QueryRowContext(ctx, `
		insert into claim_receipt (worker_id, request_id, response)
		values ($1, $2, $3::jsonb)
		returning response::text`,
		campaignWorkerID, in.RequestID, string(response),
	).Scan(&recordedResponse)
	if err != nil {
		fail(w, http.StatusInternalServerError, "internal_error")
		return
	}
	if err := tx.Commit(); err != nil {
		fail(w, http.StatusInternalServerError, "internal_error")
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write([]byte(recordedResponse))
}
