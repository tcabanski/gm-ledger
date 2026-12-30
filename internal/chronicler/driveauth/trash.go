// SPDX-License-Identifier: GPL-3.0-or-later
// Source: gm-chronicler@715edf30b9118df47958f99628a29ee92d3ecf08 tree 7b2728c5dd95c71a7721fd1b1623280cb4ed64ed path internal/driveauth/trash.go (modified by tools/import-chronicler.py)

package driveauth

const filesURL = "https://www.googleapis.com/drive/v3/files/"
const fileFields = "id,name,mimeType,parents,sha256Checksum,trashed,shared,ownedByMe,capabilities(canTrash),shortcutDetails"

type driveFile struct {
	ID           string   `json:"id"`
	Name         string   `json:"name"`
	MIME         string   `json:"mimeType"`
	Parents      []string `json:"parents"`
	SHA256       string   `json:"sha256Checksum"`
	Trashed      *bool    `json:"trashed"`
	Shared       *bool    `json:"shared"`
	OwnedByMe    bool     `json:"ownedByMe"`
	Capabilities struct {
		CanTrash bool `json:"canTrash"`
	} `json:"capabilities"`
	ShortcutDetails *struct{} `json:"shortcutDetails"`
}
