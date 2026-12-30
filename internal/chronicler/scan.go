// SPDX-License-Identifier: GPL-3.0-or-later
// Source: gm-chronicler@715edf30b9118df47958f99628a29ee92d3ecf08 tree 7b2728c5dd95c71a7721fd1b1623280cb4ed64ed path scan.go (modified by tools/import-chronicler.py)
package chronicler

import (
	"context"
	"io"
	"io/fs"
)

type scanEntry struct {
	Name         string
	ModifiedTime string
	File         DriveFile
	Local        bool
	LocalInfo    fs.FileInfo
}

type scanBackend interface {
	list(context.Context) ([]scanEntry, error)
	freeze(context.Context, scanEntry, io.Writer) (string, error)
}

type driveScanBackend struct {
	drive  *DriveClient
	folder string
}

type scanFound struct {
	source Source
	path   string
	file   DriveFile
	digest string
	local  bool
}
