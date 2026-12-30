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
	"strconv"
	"strings"
	"time"
)

const (
	managedDriveTestOriginEnv  = "LEDGER_EDITORIAL_DRIVE_TEST_ORIGIN"
	managedDriveAPIBase        = "https://www.googleapis.com/drive/v3"
	managedDriveZipMIME        = "application/zip"
	managedDriveListPageSize   = "64"
	managedDriveListLimit      = 64
	managedDriveListMaxPages   = 64
	managedDriveJSONLimit      = 1 << 20
	managedDriveTokenLimit     = 8 << 10
	managedDrivePageTokenLimit = 4 << 10
	managedDriveListTimeout    = 30 * time.Second
	managedDriveRevisionLimit  = 2 * time.Minute
	managedDriveDialTimeout    = 5 * time.Second
	managedDriveHeaderTimeout  = 15 * time.Second
	managedDriveFields         = "nextPageToken,files(id,name,mimeType,parents,headRevisionId,size,sha256Checksum)"
)

type managedDriveConfig struct {
	FolderID string                     `json:"folderId"`
	TokenEnv string                     `json:"tokenEnv,omitempty"`
	Refresh  *managedDriveRefreshConfig `json:"refresh,omitempty"`
}

type managedDriveFile struct {
	ID             string
	Name           string
	MimeType       string
	HeadRevisionID string
	ParentID       string
	Size           int64
	SHA256         string
}

type managedDriveRawFile struct {
	ID             string   `json:"id"`
	Name           string   `json:"name"`
	MimeType       string   `json:"mimeType"`
	HeadRevisionID string   `json:"headRevisionId"`
	Parents        []string `json:"parents"`
	Size           string   `json:"size"`
	SHA256Checksum string   `json:"sha256Checksum"`
	Trashed        *bool    `json:"trashed"`
}

type managedDriveListResponse struct {
	NextPageToken string                 `json:"nextPageToken"`
	Files         *[]managedDriveRawFile `json:"files"`
}

func validManagedDriveID(value string) bool {
	if value == "" || len(value) > 200 {
		return false
	}
	for i := 0; i < len(value); i++ {
		c := value[i]
		if (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') ||
			(c >= '0' && c <= '9') || c == '-' || c == '_' {
			continue
		}
		return false
	}
	return true
}

func validManagedDriveEnvName(value string) bool {
	if value == "" || len(value) > 128 {
		return false
	}
	for i := 0; i < len(value); i++ {
		c := value[i]
		if (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || c == '_' ||
			(i > 0 && c >= '0' && c <= '9') {
			continue
		}
		return false
	}
	return true
}

func validManagedDriveToken(token string) bool {
	if token == "" || len(token) > managedDriveTokenLimit || strings.TrimSpace(token) != token {
		return false
	}
	for i := 0; i < len(token); i++ {
		if token[i] <= 0x20 || token[i] == 0x7f {
			return false
		}
	}
	return true
}

func validManagedDrivePageToken(token string) bool {
	if token == "" || len(token) > managedDrivePageTokenLimit || strings.TrimSpace(token) != token {
		return false
	}
	for i := 0; i < len(token); i++ {
		if token[i] <= 0x20 || token[i] == 0x7f {
			return false
		}
	}
	return true
}

func parseManagedDriveSize(raw string) (int64, error) {
	if raw == "" || len(raw) > 19 || raw[0] == '0' {
		return 0, errors.New("drive file size invalid")
	}
	for i := 0; i < len(raw); i++ {
		if raw[i] < '0' || raw[i] > '9' {
			return 0, errors.New("drive file size invalid")
		}
	}
	size, err := strconv.ParseInt(raw, 10, 64)
	if err != nil || size < 1 || size > editorialArchiveLimit {
		return 0, errors.New("drive file size invalid")
	}
	return size, nil
}

func (c *managedDriveConfig) validConfig() bool {
	if c == nil || !validManagedDriveID(c.FolderID) {
		return false
	}
	if c.Refresh != nil {
		return c.validRefreshConfig()
	}
	return validManagedDriveEnvName(c.TokenEnv)
}

// TokenEnv preserves the launcher-provided current access token path. Refresh
// obtains short-lived tokens from the refresh credentials held by the worker.
func (c *managedDriveConfig) validate() (string, error) {
	return c.token(context.Background())
}

func (c *managedDriveConfig) token(ctx context.Context) (string, error) {
	if !c.validConfig() {
		return "", errors.New("drive configuration invalid")
	}
	if c.Refresh != nil {
		return c.refreshToken(ctx)
	}
	token := os.Getenv(c.TokenEnv)
	if !validManagedDriveToken(token) {
		return "", errors.New("drive token unavailable")
	}
	return token, nil
}

func managedDriveOrigin() (base, dialAddr string, loopback bool, err error) {
	if raw := os.Getenv(managedDriveTestOriginEnv); raw != "" {
		addr, ok := loopbackAddr(raw)
		if !ok {
			return "", "", false, errors.New("drive test origin invalid")
		}
		return raw, addr, true, nil
	}
	return managedDriveAPIBase, "www.googleapis.com:443", false, nil
}

func (c *managedDriveConfig) newRequest(ctx context.Context, timeout time.Duration, method, requestPath string, query url.Values, accept string) (*http.Request, *http.Client, func(), error) {
	if ctx == nil {
		ctx = context.Background()
	}
	token, err := c.token(ctx)
	if err != nil {
		return nil, nil, nil, err
	}
	base, dialAddr, loopback, err := managedDriveOrigin()
	if err != nil {
		return nil, nil, nil, err
	}
	target := base + requestPath
	if len(query) > 0 {
		target += "?" + query.Encode()
	}
	requestCtx, cancel := context.WithTimeout(ctx, timeout)
	req, err := http.NewRequestWithContext(requestCtx, method, target, nil)
	if err != nil {
		cancel()
		return nil, nil, nil, errors.New("drive request invalid")
	}
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Accept", accept)

	dialer := &net.Dialer{Timeout: managedDriveDialTimeout, KeepAlive: 30 * time.Second}
	transport := &http.Transport{
		Proxy: nil,
		DialContext: func(ctx context.Context, network, address string) (net.Conn, error) {
			if (network != "tcp" && network != "tcp4") || address != dialAddr {
				return nil, errors.New("unexpected drive dial target")
			}
			if loopback {
				return dialer.DialContext(ctx, "tcp4", address)
			}
			return dialer.DialContext(ctx, network, address)
		},
		DisableCompression:    true,
		TLSHandshakeTimeout:   managedDriveDialTimeout,
		ResponseHeaderTimeout: managedDriveHeaderTimeout,
		IdleConnTimeout:       30 * time.Second,
		MaxIdleConns:          2,
		MaxIdleConnsPerHost:   2,
	}
	client := &http.Client{
		Transport: transport,
		Timeout:   timeout,
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
	cleanup := func() {
		cancel()
		transport.CloseIdleConnections()
	}
	return req, client, cleanup, nil
}

func (c *managedDriveConfig) validateFile(f managedDriveFile) error {
	if c == nil || !validManagedDriveID(c.FolderID) || !validManagedDriveID(f.ID) ||
		!validManagedDriveID(f.HeadRevisionID) || f.ParentID != c.FolderID ||
		f.MimeType != managedDriveZipMIME || f.Size < 1 || f.Size > editorialArchiveLimit ||
		!validEditorialModelDigest(f.SHA256) {
		return errors.New("drive file invalid")
	}
	return nil
}

func (c *managedDriveConfig) list(ctx context.Context) ([]managedDriveFile, error) {
	if c == nil || !validManagedDriveID(c.FolderID) {
		return nil, errors.New("drive configuration invalid")
	}
	if ctx == nil {
		ctx = context.Background()
	}
	listCtx, cancel := context.WithTimeout(ctx, managedDriveListTimeout)
	defer cancel()
	files := make([]managedDriveFile, 0)
	seenIDs := make(map[string]bool)
	seenTokens := make(map[string]bool)
	pageToken := ""
	queryText := "'" + c.FolderID + "' in parents and trashed = false and mimeType = '" + managedDriveZipMIME + "'"
	for page := 0; ; page++ {
		if page >= managedDriveListMaxPages {
			return nil, errors.New("drive list limit exceeded")
		}
		if err := listCtx.Err(); err != nil {
			return nil, err
		}
		query := url.Values{
			"fields":   {managedDriveFields},
			"pageSize": {managedDriveListPageSize},
			"q":        {queryText},
		}
		if pageToken != "" {
			query.Set("pageToken", pageToken)
		}
		req, client, cleanup, err := c.newRequest(listCtx, managedDriveListTimeout, http.MethodGet, "/files", query, "application/json")
		if err != nil {
			return nil, err
		}
		resp, err := client.Do(req)
		if err != nil {
			requestErr := req.Context().Err()
			cleanup()
			if requestErr != nil {
				return nil, requestErr
			}
			return nil, errors.New("drive request failed")
		}
		body, readErr := io.ReadAll(io.LimitReader(resp.Body, managedDriveJSONLimit+1))
		_ = resp.Body.Close()
		cleanup()
		if readErr != nil {
			if requestErr := listCtx.Err(); requestErr != nil {
				return nil, requestErr
			}
			return nil, errors.New("drive response unavailable")
		}
		if resp.StatusCode != http.StatusOK || len(body) == 0 || len(body) > managedDriveJSONLimit {
			return nil, errors.New("drive response invalid")
		}
		var result managedDriveListResponse
		if err := strictEditorialJSON(body, &result); err != nil || result.Files == nil {
			return nil, errors.New("drive response invalid")
		}
		if len(*result.Files) > managedDriveListLimit-len(files) {
			return nil, errors.New("drive list limit exceeded")
		}
		for _, raw := range *result.Files {
			if raw.Trashed != nil && *raw.Trashed {
				return nil, errors.New("drive file invalid")
			}
			if !validManagedDriveID(raw.ID) || !validManagedDriveID(raw.HeadRevisionID) ||
				len(raw.Parents) != 1 || raw.Parents[0] != c.FolderID ||
				raw.MimeType != managedDriveZipMIME ||
				!validEditorialModelDigest(raw.SHA256Checksum) {
				return nil, errors.New("drive file invalid")
			}
			size, err := parseManagedDriveSize(raw.Size)
			if err != nil {
				return nil, err
			}
			if seenIDs[raw.ID] {
				return nil, errors.New("drive file duplicate")
			}
			seenIDs[raw.ID] = true
			file := managedDriveFile{
				ID:             raw.ID,
				Name:           raw.Name,
				MimeType:       raw.MimeType,
				HeadRevisionID: raw.HeadRevisionID,
				ParentID:       raw.Parents[0],
				Size:           size,
				SHA256:         raw.SHA256Checksum,
			}
			if err := c.validateFile(file); err != nil {
				return nil, err
			}
			files = append(files, file)
		}
		if result.NextPageToken == "" {
			return files, nil
		}
		if !validManagedDrivePageToken(result.NextPageToken) || seenTokens[result.NextPageToken] {
			return nil, errors.New("drive page token invalid")
		}
		if len(files) >= managedDriveListLimit {
			return nil, errors.New("drive list limit exceeded")
		}
		seenTokens[result.NextPageToken] = true
		pageToken = result.NextPageToken
	}
}

func (c *managedDriveConfig) writeRevision(ctx context.Context, f managedDriveFile, dst io.Writer) (digest string, bytes int64, err error) {
	if c == nil || dst == nil || c.validateFile(f) != nil {
		return "", 0, errors.New("drive revision invalid")
	}
	if ctx == nil {
		ctx = context.Background()
	}
	requestPath := "/files/" + url.PathEscape(f.ID) + "/revisions/" + url.PathEscape(f.HeadRevisionID)
	req, client, cleanup, err := c.newRequest(ctx, managedDriveRevisionLimit, http.MethodGet,
		requestPath, url.Values{"alt": {"media"}}, managedDriveZipMIME)
	if err != nil {
		return "", 0, err
	}
	defer cleanup()
	resp, err := client.Do(req)
	if err != nil {
		if requestErr := req.Context().Err(); requestErr != nil {
			return "", 0, requestErr
		}
		return "", 0, errors.New("drive request failed")
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return "", 0, errors.New("drive response status invalid")
	}
	if resp.ContentLength >= 0 && resp.ContentLength != f.Size {
		return "", 0, errors.New("drive size mismatch")
	}
	hash := sha256.New()
	buf := make([]byte, 32<<10)
	var total int64
	for {
		if err := req.Context().Err(); err != nil {
			return "", 0, err
		}
		n, readErr := resp.Body.Read(buf)
		if n > 0 {
			total += int64(n)
			if total > f.Size || total > editorialArchiveLimit {
				return "", 0, errors.New("drive size mismatch")
			}
			written, writeErr := dst.Write(buf[:n])
			if writeErr != nil || written != n {
				return "", 0, errors.New("drive write failed")
			}
			_, _ = hash.Write(buf[:n])
		}
		if readErr == io.EOF {
			break
		}
		if readErr != nil {
			if requestErr := req.Context().Err(); requestErr != nil {
				return "", 0, requestErr
			}
			return "", 0, errors.New("drive response unavailable")
		}
	}
	if total != f.Size {
		return "", 0, errors.New("drive size mismatch")
	}
	digest = hex.EncodeToString(hash.Sum(nil))
	if digest != f.SHA256 {
		return "", 0, errors.New("drive digest mismatch")
	}
	return digest, total, nil
}
