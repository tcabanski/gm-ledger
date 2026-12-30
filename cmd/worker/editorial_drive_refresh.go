// SPDX-License-Identifier: GPL-3.0-or-later

package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"strings"
	"sync"
	"time"
)

const (
	managedDriveTokenOriginEnv     = "LEDGER_EDITORIAL_DRIVE_TEST_TOKEN_ORIGIN"
	managedDriveTokenURL           = "https://oauth2.googleapis.com/token"
	managedDriveTokenHost          = "oauth2.googleapis.com:443"
	managedDriveTokenTimeout       = 15 * time.Second
	managedDriveTokenDialTimeout   = 5 * time.Second
	managedDriveTokenHeaderTimeout = 10 * time.Second
	managedDriveTokenResponseLimit = 16 << 10
	managedDriveScopeLimit         = 1024
	managedDriveTokenExpirySkew    = time.Minute
	managedDriveTokenMaxLifetime   = 24 * time.Hour
)

type managedDriveRefreshConfig struct {
	ClientIDEnv     string `json:"clientIdEnv"`
	ClientSecretEnv string `json:"clientSecretEnv"`
	RefreshTokenEnv string `json:"refreshTokenEnv"`
}

type managedDriveTokenResponse struct {
	AccessToken string `json:"access_token"`
	ExpiresIn   int64  `json:"expires_in"`
	TokenType   string `json:"token_type"`
	Scope       string `json:"scope"`
}

type managedDriveTokenCacheEntry struct {
	key       string
	token     string
	expiresAt time.Time
}

var (
	managedDriveTokenMu    sync.Mutex
	managedDriveTokenCache managedDriveTokenCacheEntry
	managedDriveNow        = time.Now
)

func (c *managedDriveConfig) validRefreshConfig() bool {
	refresh := c.Refresh
	if refresh == nil || c.TokenEnv != "" {
		return false
	}
	names := [3]string{refresh.ClientIDEnv, refresh.ClientSecretEnv, refresh.RefreshTokenEnv}
	for i, name := range names {
		if !validManagedDriveEnvName(name) {
			return false
		}
		for j := 0; j < i; j++ {
			if names[j] == name {
				return false
			}
		}
	}
	return true
}

func managedDriveTokenOrigin() (target, dialAddr string, loopback bool, err error) {
	raw := os.Getenv(managedDriveTokenOriginEnv)
	if raw == "" {
		return managedDriveTokenURL, managedDriveTokenHost, false, nil
	}
	addr, ok := loopbackAddr(raw)
	if !ok {
		return "", "", false, errors.New("drive token origin invalid")
	}
	return raw + "/token", addr, true, nil
}

func managedDriveCacheKey(target, clientID, clientSecret, refreshToken string) string {
	hash := sha256.New()
	for _, part := range []string{target, clientID, clientSecret, refreshToken} {
		_, _ = hash.Write([]byte(part))
		_, _ = hash.Write([]byte{0})
	}
	return hex.EncodeToString(hash.Sum(nil))
}

func validManagedDriveTokenScope(raw string) bool {
	if raw == "" {
		return true
	}
	if len(raw) > managedDriveScopeLimit {
		return false
	}
	for i := 0; i < len(raw); i++ {
		ch := raw[i]
		if ch < 0x20 || ch == 0x7f ||
			(ch == ' ' && (i == 0 || i == len(raw)-1 || raw[i-1] == ' ')) {
			return false
		}
	}
	for _, scope := range strings.Split(raw, " ") {
		if !strings.HasSuffix(scope, ".readonly") {
			return false
		}
	}
	return true
}

func (c *managedDriveConfig) refreshToken(ctx context.Context) (string, error) {
	if !c.validConfig() || c.Refresh == nil {
		return "", errors.New("drive configuration invalid")
	}
	if ctx == nil {
		ctx = context.Background()
	}
	refresh := c.Refresh
	clientID := os.Getenv(refresh.ClientIDEnv)
	clientSecret := os.Getenv(refresh.ClientSecretEnv)
	refreshToken := os.Getenv(refresh.RefreshTokenEnv)
	if !validManagedDriveToken(clientID) || !validManagedDriveToken(clientSecret) || !validManagedDriveToken(refreshToken) {
		return "", errors.New("drive credentials unavailable")
	}
	target, dialAddr, loopback, err := managedDriveTokenOrigin()
	if err != nil {
		return "", err
	}
	key := managedDriveCacheKey(target, clientID, clientSecret, refreshToken)

	managedDriveTokenMu.Lock()
	defer managedDriveTokenMu.Unlock()
	now := managedDriveNow()
	if managedDriveTokenCache.key == key && validManagedDriveToken(managedDriveTokenCache.token) &&
		now.Before(managedDriveTokenCache.expiresAt) {
		return managedDriveTokenCache.token, nil
	}
	if err := ctx.Err(); err != nil {
		return "", err
	}

	form := url.Values{
		"grant_type":    {"refresh_token"},
		"client_id":     {clientID},
		"client_secret": {clientSecret},
		"refresh_token": {refreshToken},
	}
	requestCtx, cancel := context.WithTimeout(ctx, managedDriveTokenTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(requestCtx, http.MethodPost, target, strings.NewReader(form.Encode()))
	if err != nil {
		return "", errors.New("drive token request invalid")
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Accept", "application/json")

	dialer := &net.Dialer{Timeout: managedDriveTokenDialTimeout, KeepAlive: 30 * time.Second}
	transport := &http.Transport{
		Proxy: nil,
		DialContext: func(ctx context.Context, network, address string) (net.Conn, error) {
			if (network != "tcp" && network != "tcp4") || address != dialAddr {
				return nil, errors.New("drive token dial rejected")
			}
			if loopback {
				return dialer.DialContext(ctx, "tcp4", address)
			}
			return dialer.DialContext(ctx, network, address)
		},
		DisableCompression:    true,
		TLSHandshakeTimeout:   managedDriveTokenDialTimeout,
		ResponseHeaderTimeout: managedDriveTokenHeaderTimeout,
		IdleConnTimeout:       30 * time.Second,
		MaxIdleConns:          1,
		MaxIdleConnsPerHost:   1,
	}
	defer transport.CloseIdleConnections()
	client := &http.Client{
		Transport: transport,
		Timeout:   managedDriveTokenTimeout,
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
	resp, err := client.Do(req)
	if err != nil {
		if ctxErr := requestCtx.Err(); ctxErr != nil {
			return "", ctxErr
		}
		return "", errors.New("drive token request failed")
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, managedDriveTokenResponseLimit+1))
	if err != nil || resp.StatusCode != http.StatusOK || len(body) == 0 || len(body) > managedDriveTokenResponseLimit {
		return "", errors.New("drive token response invalid")
	}
	var result managedDriveTokenResponse
	if err := strictEditorialJSON(body, &result); err != nil {
		return "", errors.New("drive token response invalid")
	}
	if !validManagedDriveToken(result.AccessToken) ||
		!strings.EqualFold(result.TokenType, "Bearer") ||
		result.ExpiresIn < 1 || time.Duration(result.ExpiresIn)*time.Second > managedDriveTokenMaxLifetime ||
		!validManagedDriveTokenScope(result.Scope) {
		return "", errors.New("drive token response invalid")
	}
	expiresAt := now.Add(time.Duration(result.ExpiresIn)*time.Second - managedDriveTokenExpirySkew)
	managedDriveTokenCache = managedDriveTokenCacheEntry{key: key, token: result.AccessToken, expiresAt: expiresAt}
	return result.AccessToken, nil
}
