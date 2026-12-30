// SPDX-License-Identifier: GPL-3.0-or-later
// Source: gm-chronicler@715edf30b9118df47958f99628a29ee92d3ecf08 tree 7b2728c5dd95c71a7721fd1b1623280cb4ed64ed path drive.go (modified by tools/import-chronicler.py)
package chronicler

import (
	"time"

	"gm-ledger/internal/chronicler/driveauth"
)

const driveArchiveLimit = 4 << 30
const driveDownloadTimeout = 15 * time.Minute

// Drive source identity uses an immutable binary revision, never a mutable file download.
type DriveFile struct {
	ID             string   `json:"id"`
	Name           string   `json:"name"`
	MimeType       string   `json:"mimeType"`
	HeadRevisionID string   `json:"headRevisionId"`
	MD5Checksum    string   `json:"md5Checksum"`
	SHA256Checksum string   `json:"sha256Checksum"`
	Size           string   `json:"size"`
	ModifiedTime   string   `json:"modifiedTime"`
	Parents        []string `json:"parents"`
}

type DriveClient struct {
	http   *integrationHTTP
	source *driveauth.Source
}

const driveTrashDestination = "Drive trash"
