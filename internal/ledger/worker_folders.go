// SPDX-License-Identifier: GPL-3.0-or-later

package ledger

import (
	"context"
	"database/sql"
)

func (a App) workerFolderIDs() []string {
	seen := make(map[string]bool)
	out := make([]string, 0, 1+len(a.WorkerFolderIDs))
	for _, folderID := range append([]string{a.WorkerFolderID}, a.WorkerFolderIDs...) {
		if folderID == "" || seen[folderID] {
			continue
		}
		seen[folderID] = true
		out = append(out, folderID)
	}
	return out
}

func (a App) workerFolderAllowed(folderID string) bool {
	for _, allowed := range a.workerFolderIDs() {
		if folderID == allowed {
			return true
		}
	}
	return false
}

func (a App) hasWorkerFolder() bool {
	return len(a.workerFolderIDs()) > 0
}

func workerFolderMatchesDigest(environment, folderID, label string) bool {
	return isLowerHexDigest(folderID) && digest(environment+"\n"+label) == folderID
}

func workerFolderIn(folderIDs []string, folderID string) bool {
	if folderID == "" {
		return false
	}
	for _, allowed := range folderIDs {
		if folderID == allowed {
			return true
		}
	}
	return false
}

func validWorkerFolders(ctx context.Context, tx *sql.Tx, environment string, folderIDs []string) ([]string, error) {
	if len(folderIDs) == 0 {
		return nil, nil
	}
	rows, err := tx.QueryContext(ctx, `
		select id, label
		from worker_folder
		where worker_id = $1 and id = ANY($2::text[])`,
		campaignWorkerID, folderIDs)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var id, label string
		if err := rows.Scan(&id, &label); err != nil {
			return nil, err
		}
		if workerFolderIn(folderIDs, id) && workerFolderMatchesDigest(environment, id, label) {
			out = append(out, id)
		}
	}
	return out, rows.Err()
}
