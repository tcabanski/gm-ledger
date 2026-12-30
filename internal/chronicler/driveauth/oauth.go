// SPDX-License-Identifier: GPL-3.0-or-later
// Source: gm-chronicler@715edf30b9118df47958f99628a29ee92d3ecf08 tree 7b2728c5dd95c71a7721fd1b1623280cb4ed64ed path internal/driveauth/oauth.go (modified by tools/import-chronicler.py)

// Package driveauth provides installed-client Google OAuth and guarded Drive trashing.
package driveauth

import (
	"net/http"
	"sync"
	"time"
)

const (
	authorizeURL = "https://accounts.google.com/o/oauth2/v2/auth"
	tokenURL     = "https://oauth2.googleapis.com/token"
	driveScope   = "https://www.googleapis.com/auth/drive"
	refreshEarly = time.Minute
)

var googleHTTP = &http.Client{
	Timeout: 30 * time.Second,
	CheckRedirect: func(*http.Request, []*http.Request) error {
		return http.ErrUseLastResponse
	},
}

// Source supplies access tokens and persists refreshed credentials. Share one
// Source per token file within a process.
type Source struct {
	mu     sync.Mutex
	client credentials
	path   string
	token  savedToken
	dirty  bool
}

type callbackResult struct {
	code   string
	denied bool
}
