// SPDX-License-Identifier: GPL-3.0-or-later
// Source: gm-chronicler@715edf30b9118df47958f99628a29ee92d3ecf08 tree 7b2728c5dd95c71a7721fd1b1623280cb4ed64ed path auth.go (modified by tools/import-chronicler.py)
package chronicler

import (
	"time"
)

const (
	sessionCookieName = "gm_chronicler_session"
	oauthStateCookie  = "gm_chronicler_state"
	sessionTTL        = 7 * 24 * time.Hour
	oauthStateTTL     = 10 * time.Minute
	maxOAuthStates    = 1024
	maxSessions       = 2048
	maxAuthResponse   = 64 << 10

	discordAuthorizeEndpoint = "https://discord.com/oauth2/authorize"
	discordTokenEndpoint     = "https://discord.com/api/oauth2/token"
	discordUserEndpoint      = "https://discord.com/api/v10/users/@me"
)

type adminEntry struct {
	ID     string `json:"id"`
	Handle string `json:"handle"`
}

type authSession struct {
	csrf    string
	expires time.Time
}

type requestAuth struct {
	id   string
	csrf string
}

type authContextKey struct{}
