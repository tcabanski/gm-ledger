// SPDX-License-Identifier: GPL-3.0-or-later

package main

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/signal"
	"path"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"
	"unicode"
	"unicode/utf8"

	"gm-ledger/internal/editorial"
	"gm-ledger/internal/ledger"
)

const (
	markerName             = ".gm-ledger-synthetic"
	hostedMarkerName       = ".gm-ledger-hosted"
	hostedTranscribeEnv    = "LEDGER_HOSTED_TRANSCRIBE"
	workerTokenFileEnv     = "LEDGER_WORKER_TOKEN_FILE"
	maxWorkerTokenFileSize = 1 << 10
	heartbeatPeriod        = time.Second
	pollPeriod             = 250 * time.Millisecond
	requestTimeout         = 4 * time.Second
	dialTimeout            = time.Second
	retryAttempts          = 3
	maxJSONBody            = 64 << 10
	maxMarkerBytes         = 1 << 10
)

var (
	environmentPattern       = regexp.MustCompile(`^synthetic-[a-z0-9-]{1,40}$`)
	hostedEnvironmentPattern = regexp.MustCompile(`^hosted-[a-z0-9-]{1,40}$`)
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

type workerEventRequest struct {
	Attempt int64  `json:"attempt"`
	Seq     int64  `json:"seq"`
	Stage   string `json:"stage"`
}

type inspectionResultInput struct {
	GlossaryPresent  *bool `json:"glossaryPresent"`
	NotesPresent     *bool `json:"notesPresent"`
	RosterConsistent *bool `json:"rosterConsistent"`
	CastCount        *int  `json:"castCount"`
}

type workerSettleRequest struct {
	Attempt int64                  `json:"attempt"`
	Result  *inspectionResultInput `json:"result"`
}

type campaignInput struct {
	FolderID string       `json:"folderId"`
	Cast     []castMember `json:"cast"`
}

type castMember struct {
	ID        string  `json:"id"`
	Character string  `json:"character"`
	DiscordID *string `json:"discordId"`
}

type workerFolderSpec struct {
	label    string
	folderID string
}

type worker struct {
	base     string
	token    string
	env      string
	label    string
	folderID string
	folders  []workerFolderSpec
	rootPath string
	root     *os.Root
	client   *http.Client
	logger   *log.Logger
}

func (w *worker) knownFolders() []workerFolderSpec {
	if len(w.folders) > 0 {
		return w.folders
	}
	if w.label == "" {
		return nil
	}
	folderID := w.folderID
	if folderID == "" && w.env != "" {
		folderID = digest(w.env + "\n" + w.label)
	}
	return []workerFolderSpec{{label: w.label, folderID: folderID}}
}

func (w *worker) folderForID(folderID string) (workerFolderSpec, bool) {
	if folderID == "" {
		return workerFolderSpec{}, false
	}
	for _, folder := range w.knownFolders() {
		if folder.folderID != folderID || !validLabel(folder.label) {
			continue
		}
		if w.env != "" && folder.folderID != digest(w.env+"\n"+folder.label) {
			continue
		}
		return folder, true
	}
	return workerFolderSpec{}, false
}

func (w *worker) folderForLabel(label string) (workerFolderSpec, bool) {
	for _, folder := range w.knownFolders() {
		if folder.label != label || !validLabel(folder.label) {
			continue
		}
		if w.env != "" && folder.folderID != digest(w.env+"\n"+folder.label) {
			continue
		}
		return folder, true
	}
	return workerFolderSpec{}, false
}

func (w *worker) claimedFolder(folderID, label string) (workerFolderSpec, bool) {
	if folderID != "" {
		folder, ok := w.folderForID(folderID)
		if !ok || (label != "" && folder.label != label) {
			return workerFolderSpec{}, false
		}
		return folder, true
	}
	// Legacy single-folder workers omit folder IDs. Multi-folder workers must
	// always be routed by the server-supplied exact folder ID.
	if len(w.folders) > 0 {
		return workerFolderSpec{}, false
	}
	folder, ok := w.folderForLabel(w.label)
	if !ok || (label != "" && folder.label != label) {
		return workerFolderSpec{}, false
	}
	return folder, true
}

func workerFolderLabels(primary, rawExtra string) ([]string, error) {
	if !validLabel(primary) {
		return nil, fail("config", "LEDGER_FOLDER_LABEL must be a single safe path component")
	}
	labels := []string{primary}
	if rawExtra == "" {
		return labels, nil
	}
	trimmed := strings.TrimSpace(rawExtra)
	if !strings.HasPrefix(trimmed, "[") {
		return nil, fail("config", "LEDGER_FOLDER_LABELS must be a JSON array of safe path components")
	}
	var extra []string
	if err := json.Unmarshal([]byte(rawExtra), &extra); err != nil || extra == nil {
		return nil, fail("config", "LEDGER_FOLDER_LABELS must be a JSON array of safe path components")
	}
	seen := map[string]bool{primary: true}
	for _, label := range extra {
		if !validLabel(label) || seen[label] {
			return nil, fail("config", "LEDGER_FOLDER_LABELS must be a JSON array of unique safe path components")
		}
		seen[label] = true
		labels = append(labels, label)
	}
	return labels, nil
}

func buildWorkerFolders(environment string, labels []string, root *os.Root) ([]workerFolderSpec, error) {
	specs := make([]workerFolderSpec, 0, len(labels))
	for _, label := range labels {
		if err := validateFolder(root, label); err != nil {
			return nil, err
		}
		specs = append(specs, workerFolderSpec{label: label, folderID: digest(environment + "\n" + label)})
	}
	return specs, nil
}

type fatalError struct {
	category string
	message  string
}

func (e *fatalError) Error() string { return e.category + ": " + e.message }

func fail(category, message string) error {
	return &fatalError{category: category, message: message}
}

func requireEnv(name string) (string, error) {
	v := os.Getenv(name)
	if v == "" {
		return "", fail("config", "missing "+name)
	}
	return v, nil
}

func loopbackAddr(raw string) (string, bool) {
	const prefix = "http://"
	if !strings.HasPrefix(raw, prefix) {
		return "", false
	}
	host, port, err := net.SplitHostPort(strings.TrimPrefix(raw, prefix))
	if err != nil || host != "127.0.0.1" {
		return "", false
	}
	n, err := strconv.Atoi(port)
	if err != nil || n < 1 || n > 65535 || strconv.Itoa(n) != port {
		return "", false
	}
	if raw != prefix+host+":"+port {
		return "", false
	}
	return host + ":" + port, true
}

func validLabel(s string) bool {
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

func requireOwnerOnly(info os.FileInfo, label string) error {
	if info.Mode().Perm() != 0o700 {
		return fmt.Errorf("%s must be owner-only (0700)", label)
	}
	stat, ok := info.Sys().(*syscall.Stat_t)
	if !ok || int(stat.Uid) != os.Geteuid() {
		return fmt.Errorf("%s must be owned by the current user", label)
	}
	return nil
}

func requireOwnerOnlyFile(info os.FileInfo, label string) error {
	if info.Mode().Perm() != 0o600 {
		return fmt.Errorf("%s must be owner-only (0600)", label)
	}
	stat, ok := info.Sys().(*syscall.Stat_t)
	if !ok || int(stat.Uid) != os.Geteuid() {
		return fmt.Errorf("%s must be owned by the current user", label)
	}
	return nil
}

func validateRoot(raw, environment string) (string, error) {
	if hostedEnvironmentPattern.MatchString(environment) {
		return validateHostedRoot(raw, environment)
	}
	if raw == "" || !filepath.IsAbs(raw) || raw == string(filepath.Separator) || filepath.Clean(raw) != raw {
		return "", fail("config", "LEDGER_SANDBOX must be absolute and canonical")
	}
	resolved, err := filepath.EvalSymlinks(raw)
	if err != nil || resolved != raw {
		return "", fail("config", "LEDGER_SANDBOX must not contain symlinks")
	}
	info, err := os.Lstat(raw)
	if err != nil {
		return "", fail("config", "cannot inspect LEDGER_SANDBOX")
	}
	if info.Mode()&os.ModeSymlink != 0 || !info.IsDir() {
		return "", fail("config", "LEDGER_SANDBOX must be a directory, not a symlink")
	}
	if err := requireOwnerOnly(info, "sandbox root"); err != nil {
		return "", fail("config", err.Error())
	}
	markerPath := filepath.Join(raw, markerName)
	markerInfo, err := os.Lstat(markerPath)
	if err != nil {
		return "", fail("config", "synthetic marker is missing")
	}
	if markerInfo.Mode()&os.ModeSymlink != 0 || !markerInfo.Mode().IsRegular() {
		return "", fail("config", "synthetic marker must be a regular file")
	}
	marker, err := os.ReadFile(markerPath)
	if err != nil || len(marker) > maxMarkerBytes || strings.TrimRight(string(marker), "\r\n") != environment {
		return "", fail("config", "synthetic marker does not match LEDGER_ENV")
	}
	return raw, nil
}

func validateHostedRoot(raw, environment string) (string, error) {
	if raw == "" || !filepath.IsAbs(raw) || raw == string(filepath.Separator) || filepath.Clean(raw) != raw {
		return "", fail("config", "LEDGER_SANDBOX must be absolute and canonical")
	}
	resolved, err := filepath.EvalSymlinks(raw)
	if err != nil || resolved != raw {
		return "", fail("config", "LEDGER_SANDBOX must not contain symlinks")
	}
	info, err := os.Lstat(raw)
	if err != nil {
		return "", fail("config", "cannot inspect LEDGER_SANDBOX")
	}
	if info.Mode()&os.ModeSymlink != 0 || !info.IsDir() {
		return "", fail("config", "LEDGER_SANDBOX must be a directory, not a symlink")
	}
	if err := requireOwnerOnly(info, "sandbox root"); err != nil {
		return "", fail("config", err.Error())
	}
	markerPath := filepath.Join(raw, hostedMarkerName)
	markerInfo, err := os.Lstat(markerPath)
	if err != nil {
		return "", fail("config", "hosted marker is missing")
	}
	if markerInfo.Mode()&os.ModeSymlink != 0 || !markerInfo.Mode().IsRegular() {
		return "", fail("config", "hosted marker must be a regular file")
	}
	if err := requireOwnerOnlyFile(markerInfo, "hosted marker"); err != nil {
		return "", fail("config", err.Error())
	}
	marker, err := os.ReadFile(markerPath)
	if err != nil || len(marker) == 0 || len(marker) > maxMarkerBytes || strings.TrimRight(string(marker), "\r\n") != environment {
		return "", fail("config", "hosted marker does not match LEDGER_ENV")
	}
	return raw, nil
}

func loadHostedWorkerTokenFile(path string) (string, error) {
	const label = "worker token file"
	if path == "" || !filepath.IsAbs(path) || path == string(filepath.Separator) || filepath.Clean(path) != path {
		return "", fail("config", label+" path must be absolute and canonical")
	}
	resolved, err := filepath.EvalSymlinks(path)
	if err != nil || resolved != path {
		return "", fail("config", label+" must not contain symlinks")
	}
	info, err := os.Lstat(path)
	if err != nil || info.Mode()&os.ModeSymlink != 0 || !info.Mode().IsRegular() {
		return "", fail("config", label+" must be a regular file")
	}
	if err := requireOwnerOnlyFile(info, label); err != nil {
		return "", fail("config", err.Error())
	}
	if info.Size() <= 0 || info.Size() > maxWorkerTokenFileSize {
		return "", fail("config", label+" has invalid size")
	}
	f, err := os.Open(path)
	if err != nil {
		return "", fail("config", label+" is unavailable")
	}
	defer func() { _ = f.Close() }()
	opened, err := f.Stat()
	if err != nil || !os.SameFile(info, opened) {
		return "", fail("config", label+" changed while opening")
	}
	if err := requireOwnerOnlyFile(opened, label); err != nil {
		return "", fail("config", err.Error())
	}
	data, err := io.ReadAll(io.LimitReader(f, maxWorkerTokenFileSize+1))
	if err != nil || len(data) == 0 || len(data) > maxWorkerTokenFileSize {
		return "", fail("config", label+" has invalid size")
	}
	token := strings.TrimRight(string(data), "\r\n")
	if !ledger.ValidDigest(token) {
		return "", fail("config", label+" must contain 64 lowercase hex")
	}
	return token, nil
}

func validateFolder(root *os.Root, label string) error {
	sourceInfo, err := root.Lstat("source")
	if err != nil {
		return fail("source", "source directory is missing")
	}
	if sourceInfo.Mode()&os.ModeSymlink != 0 || !sourceInfo.IsDir() {
		return fail("source", "source must be a directory, not a symlink")
	}
	folderRel := path.Join("source", label)
	folderInfo, err := root.Lstat(folderRel)
	if err != nil {
		return fail("source", "configured folder is missing")
	}
	if folderInfo.Mode()&os.ModeSymlink != 0 || !folderInfo.IsDir() {
		return fail("source", "configured folder must be a directory, not a symlink")
	}
	return nil
}

func presentRegular(root *os.Root, name string) (bool, error) {
	info, err := root.Lstat(name)
	if errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	if info.Mode()&os.ModeSymlink != 0 {
		return false, errors.New("symlink not allowed")
	}
	if !info.Mode().IsRegular() {
		return false, errors.New("not a regular file")
	}
	return true, nil
}

func rosterConsistent(cast []castMember) bool {
	if len(cast) == 0 {
		return false
	}
	ids := make(map[string]bool, len(cast))
	names := make(map[string]bool, len(cast))
	for _, member := range cast {
		if member.ID == "" || len([]rune(member.ID)) > 128 || ids[member.ID] {
			return false
		}
		ids[member.ID] = true
		name := strings.TrimSpace(member.Character)
		if name == "" || len([]rune(name)) > 120 {
			return false
		}
		key := strings.ToLower(name)
		if names[key] {
			return false
		}
		names[key] = true
	}
	return true
}

func (w *worker) inspect(cast []castMember) (*inspectionResultInput, error) {
	return w.inspectFolder(w.label, cast)
}

func (w *worker) inspectFolder(label string, cast []castMember) (*inspectionResultInput, error) {
	if err := validateFolder(w.root, label); err != nil {
		return nil, err
	}
	folderRel := path.Join("source", label)
	glossary, err := presentRegular(w.root, path.Join(folderRel, "Glossary.md"))
	if err != nil {
		return nil, err
	}
	notes, err := presentRegular(w.root, path.Join(folderRel, "Session Notes.md"))
	if err != nil {
		return nil, err
	}
	consistent := rosterConsistent(cast)
	count := len(cast)
	glossaryPresent, notesPresent := glossary, notes
	return &inspectionResultInput{
		GlossaryPresent:  &glossaryPresent,
		NotesPresent:     &notesPresent,
		RosterConsistent: &consistent,
		CastCount:        &count,
	}, nil
}

func newRequestID() (string, error) {
	var b [32]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", err
	}
	return hex.EncodeToString(b[:]), nil
}

func digest(s string) string {
	sum := sha256.Sum256([]byte(s))
	return hex.EncodeToString(sum[:])
}

func (w *worker) do(ctx context.Context, method, requestPath string, payload []byte) (int, []byte, error) {
	var lastErr error
	for attempt := 0; attempt < retryAttempts; attempt++ {
		if attempt > 0 {
			delay := time.Duration(attempt*attempt) * 100 * time.Millisecond
			timer := time.NewTimer(delay)
			select {
			case <-ctx.Done():
				timer.Stop()
				return 0, nil, ctx.Err()
			case <-timer.C:
			}
		}
		status, body, err := w.doOnce(ctx, method, requestPath, payload)
		if err == nil && !transientStatus(status) {
			return status, body, nil
		}
		if err != nil {
			if ctx.Err() != nil {
				return 0, nil, ctx.Err()
			}
			lastErr = err
			continue
		}
		lastErr = fmt.Errorf("transient HTTP status %d", status)
	}
	if lastErr == nil {
		lastErr = errors.New("request failed")
	}
	return 0, nil, lastErr
}

func transientStatus(status int) bool {
	switch status {
	case http.StatusInternalServerError, http.StatusBadGateway, http.StatusServiceUnavailable, http.StatusGatewayTimeout:
		return true
	}
	return false
}

func (w *worker) doOnce(ctx context.Context, method, requestPath string, payload []byte) (int, []byte, error) {
	return w.doOnceWithHeaders(ctx, method, requestPath, payload, nil)
}

func (w *worker) doOnceWithHeaders(ctx context.Context, method, requestPath string, payload []byte, headers map[string]string) (int, []byte, error) {
	var body io.Reader
	if payload != nil {
		body = bytes.NewReader(payload)
	}
	req, err := http.NewRequestWithContext(ctx, method, w.base+requestPath, body)
	if err != nil {
		return 0, nil, err
	}
	req.Header.Set("Authorization", "Bearer "+w.token)
	req.Header.Set("X-Ledger-Environment", w.env)
	if payload != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	req.Header.Set("Accept", "application/json")
	for name, value := range headers {
		req.Header.Set(name, value)
	}
	resp, err := w.client.Do(req)
	if err != nil {
		return 0, nil, err
	}
	defer func() { _ = resp.Body.Close() }()
	data, err := io.ReadAll(io.LimitReader(resp.Body, maxJSONBody+1))
	if err != nil {
		return 0, nil, err
	}
	if len(data) > maxJSONBody {
		return 0, nil, errors.New("response too large")
	}
	return resp.StatusCode, data, nil
}

func (w *worker) heartbeat(ctx context.Context) error {
	var firstErr error
	for _, folder := range w.knownFolders() {
		payload, err := json.Marshal(workerHeartbeat{FolderID: folder.folderID, Label: folder.label})
		if err != nil {
			return err
		}
		status, _, err := w.do(ctx, http.MethodPost, "/api/worker/v1/heartbeat", payload)
		if err == nil && status != http.StatusNoContent {
			err = fmt.Errorf("heartbeat status %d", status)
		}
		if err != nil && firstErr == nil {
			firstErr = err
		}
	}
	return firstErr
}

func (w *worker) claim(ctx context.Context) (*workerJob, error) {
	requestID, err := newRequestID()
	if err != nil {
		return nil, err
	}
	payload, err := json.Marshal(workerClaim{RequestID: requestID})
	if err != nil {
		return nil, err
	}
	status, body, err := w.do(ctx, http.MethodPost, "/api/worker/v1/claim", payload)
	if err != nil {
		return nil, err
	}
	if status == http.StatusNoContent {
		return nil, nil
	}
	if status != http.StatusOK {
		return nil, fmt.Errorf("claim status %d", status)
	}
	var job workerJob
	dec := json.NewDecoder(bytes.NewReader(body))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&job); err != nil || job.ID == "" || len(job.ID) > 128 || job.Attempt < 1 || len(job.Input) == 0 {
		return nil, errors.New("invalid claim response")
	}
	var extra any
	if err := dec.Decode(&extra); err != io.EOF {
		return nil, errors.New("invalid claim response")
	}
	return &job, nil
}

func (w *worker) processJob(ctx context.Context, job *workerJob) {
	var input campaignInput
	if err := json.Unmarshal(job.Input, &input); err != nil {
		w.logger.Printf("job rejected: invalid input")
		return
	}
	folder, ok := w.folderForID(input.FolderID)
	if !ok {
		w.logger.Printf("job rejected: folder mismatch")
		return
	}
	jobPath := "/api/worker/v1/jobs/" + url.PathEscape(job.ID)
	eventPayload, err := json.Marshal(workerEventRequest{Attempt: job.Attempt, Seq: 1, Stage: "inspect"})
	if err != nil {
		return
	}
	status, _, err := w.do(ctx, http.MethodPost, jobPath+"/events", eventPayload)
	if err != nil {
		if ctx.Err() == nil {
			w.logger.Printf("event delivery failed")
		}
		return
	}
	if status == http.StatusConflict {
		w.logger.Printf("generation stopped: conflict")
		return
	}
	if status != http.StatusOK {
		w.logger.Printf("event rejected: status %d", status)
		return
	}

	result, err := w.inspectFolder(folder.label, input.Cast)
	if err != nil {
		w.logger.Printf("inspection rejected: unsafe or unavailable source")
		return
	}
	settlePayload, err := json.Marshal(workerSettleRequest{Attempt: job.Attempt, Result: result})
	if err != nil {
		return
	}
	status, _, err = w.do(ctx, http.MethodPost, jobPath+"/settle", settlePayload)
	if err != nil {
		if ctx.Err() == nil {
			w.logger.Printf("settle delivery failed")
		}
		return
	}
	if status == http.StatusConflict {
		w.logger.Printf("generation stopped: conflict")
		return
	}
	if status != http.StatusOK {
		w.logger.Printf("settle rejected: status %d", status)
	}
}

func sleepContext(ctx context.Context, d time.Duration) bool {
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-timer.C:
		return true
	}
}

func run(ctx context.Context) error {
	runtime := os.Getenv("LEDGER_RUNTIME")
	if runtime == "hosted" {
		return runHosted(ctx)
	}
	if runtime != "" {
		return fail("config", "LEDGER_RUNTIME must be hosted when set")
	}
	return runSynthetic(ctx)
}

func runSynthetic(ctx context.Context) error {
	editorialActive, err := syntheticEditorialEnabled()
	if err != nil {
		return err
	}
	modelEditorial, err := modelEditorialEnabled()
	if err != nil {
		return err
	}
	managedEditorial, err := managedEditorialEnabled()
	if err != nil {
		return err
	}
	if editorialActive && modelEditorial {
		return fail("config", "LEDGER_SYNTHETIC_EDITORIAL and LEDGER_MODEL_EDITORIAL are mutually exclusive")
	}
	if managedEditorial && !modelEditorial {
		return fail("config", "LEDGER_MANAGED_EDITORIAL requires LEDGER_MODEL_EDITORIAL=1")
	}
	rootPath, err := requireEnv("LEDGER_SANDBOX")
	if err != nil {
		return err
	}
	environment, err := requireEnv("LEDGER_ENV")
	if err != nil {
		return err
	}
	if !environmentPattern.MatchString(environment) {
		return fail("config", "LEDGER_ENV must be synthetic-<lowercase>")
	}
	label, err := requireEnv("LEDGER_FOLDER_LABEL")
	if err != nil {
		return err
	}
	labels, err := workerFolderLabels(label, os.Getenv("LEDGER_FOLDER_LABELS"))
	if err != nil {
		return err
	}
	origin, err := requireEnv("LEDGER_ORIGIN")
	if err != nil {
		return err
	}
	addr, ok := loopbackAddr(origin)
	if !ok {
		return fail("config", "LEDGER_ORIGIN must be a canonical http://127.0.0.1:<port> origin")
	}
	token, err := requireEnv("LEDGER_WORKER_TOKEN")
	if err != nil {
		return err
	}
	if strings.ContainsAny(token, " \t\r\n") {
		return fail("config", "LEDGER_WORKER_TOKEN must not contain whitespace")
	}
	if _, err := validateRoot(rootPath, environment); err != nil {
		return err
	}
	root, err := os.OpenRoot(rootPath)
	if err != nil {
		return fail("config", "cannot open sandbox root")
	}
	defer func() { _ = root.Close() }()
	folders, err := buildWorkerFolders(environment, labels, root)
	if err != nil {
		return err
	}

	transport := &http.Transport{
		Proxy: nil,
		DialContext: func(ctx context.Context, network, address string) (net.Conn, error) {
			if (network != "tcp" && network != "tcp4") || address != addr {
				return nil, errors.New("unexpected dial target")
			}
			dialer := net.Dialer{Timeout: dialTimeout, KeepAlive: 30 * time.Second}
			return dialer.DialContext(ctx, "tcp4", addr)
		},
		TLSHandshakeTimeout:   requestTimeout,
		ResponseHeaderTimeout: requestTimeout,
		IdleConnTimeout:       30 * time.Second,
		MaxIdleConns:          2,
		MaxIdleConnsPerHost:   2,
	}
	defer transport.CloseIdleConnections()
	client := &http.Client{
		Timeout:   requestTimeout,
		Transport: transport,
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}

	w := &worker{
		base:     origin,
		token:    token,
		env:      environment,
		label:    folders[0].label,
		folderID: folders[0].folderID,
		folders:  folders,
		rootPath: rootPath,
		root:     root,
		client:   client,
		logger:   log.New(os.Stderr, "worker: ", log.LstdFlags|log.LUTC),
	}
	return w.runLoop(ctx, editorialActive, modelEditorial, managedEditorial)
}

func (w *worker) runLoop(ctx context.Context, editorialActive, modelEditorial, managedEditorial bool) error {
	if editorialActive || modelEditorial {
		if err := w.initEditorialState(); err != nil {
			return fail("config", "editorial state must be an owner-only directory without links")
		}
	}
	var modelSetup *editorialModelSetup
	var managedSetup *managedEditorialSetup
	if modelEditorial {
		var err error
		if managedEditorial {
			managedSetup, err = w.loadManagedEditorialSetup()
			if err != nil {
				return err
			}
		} else {
			modelSetup, err = w.loadEditorialModelSetup()
			if err != nil {
				return err
			}
		}
		if err := w.initModelState(); err != nil {
			return fail("config", "model state must be an owner-only directory without links")
		}
	}
	var modelWG sync.WaitGroup
	defer modelWG.Wait()

	hbCtx, cancelHeartbeat := context.WithCancel(ctx)
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		if err := w.heartbeat(hbCtx); err != nil && hbCtx.Err() == nil {
			w.logger.Printf("heartbeat failed")
		}
		ticker := time.NewTicker(heartbeatPeriod)
		defer ticker.Stop()
		for {
			select {
			case <-hbCtx.Done():
				return
			case <-ticker.C:
				if err := w.heartbeat(hbCtx); err != nil && hbCtx.Err() == nil {
					w.logger.Printf("heartbeat failed")
				}
			}
		}
	}()
	defer func() {
		cancelHeartbeat()
		wg.Wait()
	}()

	var editClaims chan *editorial.EditClaim
	if managedEditorial {
		scanCtx, cancelScans := context.WithCancel(ctx)
		var scanWG sync.WaitGroup
		scanWG.Add(1)
		go func() {
			defer scanWG.Done()
			w.pollManagedScans(scanCtx, managedSetup)
		}()
		defer func() {
			cancelScans()
			scanWG.Wait()
		}()
		editClaims = make(chan *editorial.EditClaim)
		editCtx, cancelEdits := context.WithCancel(ctx)
		var editWG sync.WaitGroup
		editWG.Add(1)
		go func() {
			defer editWG.Done()
			w.pollEditorialWebEdits(editCtx, managedSetup, editClaims)
		}()
		defer func() {
			cancelEdits()
			editWG.Wait()
		}()
	}

	var modelDone chan struct{}
	for {
		if ctx.Err() != nil {
			return nil
		}
		if editorialActive {
			w.pollEditorial(ctx)
		} else if modelEditorial {
			w.pollEditorialPreview(ctx)
			if managedEditorial {
				w.pollEditorialModelView(ctx, managedSetup, nil)
				w.pollEditorialEditStatus(ctx)
			}
		}
		if modelEditorial && modelDone != nil {
			select {
			case <-modelDone:
				modelDone = nil
			default:
			}
		}
		if modelEditorial && modelDone == nil && managedEditorial && editClaims != nil {
			select {
			case editClaim := <-editClaims:
				done := make(chan struct{})
				modelDone = done
				modelWG.Add(1)
				go func(claim *editorial.EditClaim, done chan struct{}) {
					defer modelWG.Done()
					defer close(done)
					w.processEditorialWebEdit(ctx, managedSetup, claim)
				}(editClaim, done)
			default:
			}
		}
		if modelEditorial && modelDone == nil {
			var claim *editorial.Claim
			var claimErr error
			if managedEditorial {
				claim, claimErr = w.claimManagedEditorialModelJob(ctx, managedSetup)
			} else {
				claim, claimErr = w.claimEditorialModelJob(ctx, modelSetup)
			}
			if claimErr != nil {
				if ctx.Err() != nil {
					return nil
				}
				w.logger.Printf("editorial claim failed")
			} else if claim != nil {
				done := make(chan struct{})
				modelDone = done
				modelWG.Add(1)
				go func(claim *editorial.Claim, done chan struct{}) {
					defer modelWG.Done()
					defer close(done)
					if managedEditorial {
						w.processManagedModelEditorialClaim(ctx, managedSetup, claim)
					} else {
						w.processModelEditorialClaim(ctx, modelSetup, claim)
					}
				}(claim, done)
			}
		}
		job, err := w.claim(ctx)
		if err != nil {
			if ctx.Err() != nil {
				return nil
			}
			w.logger.Printf("claim failed")
			if !sleepContext(ctx, pollPeriod) {
				return nil
			}
			continue
		}
		if job == nil {
			if !sleepContext(ctx, pollPeriod) {
				return nil
			}
			continue
		}
		w.processJob(ctx, job)
		if !sleepContext(ctx, pollPeriod) {
			return nil
		}
	}
}

func hostedManagedOptIn() (bool, error) {
	model := os.Getenv(modelEditorialFlagEnv)
	managed := os.Getenv(managedEditorialFlagEnv)
	if model == "" && managed == "" {
		return false, nil
	}
	if model != "1" {
		return false, fail("config", "LEDGER_MODEL_EDITORIAL must be 1 with LEDGER_MANAGED_EDITORIAL=1 in hosted runtime")
	}
	if managed != "1" {
		return false, fail("config", "LEDGER_MANAGED_EDITORIAL must be 1 with LEDGER_MODEL_EDITORIAL=1 in hosted runtime")
	}
	return true, nil
}

func rejectHostedSyntheticEnv() error {
	for _, name := range []string{
		"LEDGER_SYNTHETIC_EDITORIAL",
		"LEDGER_EDITORIAL_MODEL_SETTINGS",
		"LEDGER_EDITORIAL_PREFLIGHT",
		"LEDGER_EDITORIAL_DRIVE_TEST_ORIGIN",
		"LEDGER_EDITORIAL_DRIVE_TEST_TOKEN_ORIGIN",
		"LEDGER_WORKER_TOKEN",
		"LEDGER_M4_REHEARSAL",
		"LEDGER_M4_REHEARSAL_ENV",
		"LEDGER_PROVIDER_ORIGIN",
		"LEDGER_DISCORD_SYNTHETIC_PUBLIC_KEY",
		"LEDGER_DISCORD_SYNTHETIC_APP_ID",
	} {
		if os.Getenv(name) != "" {
			return fail("config", name+" is not supported with LEDGER_RUNTIME=hosted")
		}
	}
	if os.Getenv(modelEditorialFlagEnv) != "1" || os.Getenv(managedEditorialFlagEnv) != "1" {
		for _, name := range []string{modelEditorialEndpointEnv, modelEditorialCredentialEnv} {
			if os.Getenv(name) != "" {
				return fail("config", name+" is not supported with LEDGER_RUNTIME=hosted")
			}
		}
	}
	return nil
}

func hostedWorkerDialAddr(target string) string {
	if strings.Contains(target, ":") {
		return target
	}
	return target + ":443"
}

func newHostedWorkerTransport(dialAddr string) *http.Transport {
	return &http.Transport{
		Proxy: nil,
		DialContext: func(ctx context.Context, network, address string) (net.Conn, error) {
			if (network != "tcp" && network != "tcp4" && network != "tcp6") || address != dialAddr {
				return nil, errors.New("unexpected dial target")
			}
			dialer := net.Dialer{Timeout: dialTimeout, KeepAlive: 30 * time.Second}
			return dialer.DialContext(ctx, network, dialAddr)
		},
		TLSHandshakeTimeout:   requestTimeout,
		ResponseHeaderTimeout: requestTimeout,
		IdleConnTimeout:       30 * time.Second,
		MaxIdleConns:          2,
		MaxIdleConnsPerHost:   2,
	}
}

func newHostedWorkerClient(target string) (*http.Client, func()) {
	transport := newHostedWorkerTransport(hostedWorkerDialAddr(target))
	client := &http.Client{
		Timeout:   requestTimeout,
		Transport: transport,
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
	return client, transport.CloseIdleConnections
}

func runHostedTranscribe(ctx context.Context, args []string) error {
	if os.Getenv(hostedTranscribeEnv) != "1" {
		return fail("config", hostedTranscribeEnv+" must be 1 for hosted transcribe")
	}
	if err := rejectHostedSyntheticEnv(); err != nil {
		return err
	}
	environment := os.Getenv("LEDGER_ENV")
	if !hostedEnvironmentPattern.MatchString(environment) {
		return fail("config", "LEDGER_ENV must be hosted-<lowercase>")
	}
	rootPath := os.Getenv("LEDGER_SANDBOX")
	if _, err := validateHostedRoot(rootPath, environment); err != nil {
		return err
	}
	return runTranscribe(ctx, args)
}

func runHosted(ctx context.Context, args ...string) error {
	if len(args) > 0 {
		if args[0] != "transcribe" || len(args) < 2 {
			return fail("config", "hosted worker supports only transcribe subcommand")
		}
		if os.Getenv(hostedTranscribeEnv) != "1" {
			return fail("config", hostedTranscribeEnv+" must be 1 for hosted transcribe")
		}
		return runHostedTranscribe(ctx, args[1:])
	}
	if os.Getenv(hostedTranscribeEnv) != "" {
		return fail("config", hostedTranscribeEnv+" is not supported with LEDGER_RUNTIME=hosted daemon")
	}
	managedEditorial, err := hostedManagedOptIn()
	if err != nil {
		return err
	}
	if err := rejectHostedSyntheticEnv(); err != nil {
		return err
	}
	rootPath, err := requireEnv("LEDGER_SANDBOX")
	if err != nil {
		return err
	}
	environment, err := requireEnv("LEDGER_ENV")
	if err != nil {
		return err
	}
	if !hostedEnvironmentPattern.MatchString(environment) {
		return fail("config", "LEDGER_ENV must be hosted-<lowercase>")
	}
	label, err := requireEnv("LEDGER_FOLDER_LABEL")
	if err != nil {
		return err
	}
	labels, err := workerFolderLabels(label, os.Getenv("LEDGER_FOLDER_LABELS"))
	if err != nil {
		return err
	}
	origin, err := requireEnv("LEDGER_ORIGIN")
	if err != nil {
		return err
	}
	target, err := ledger.ValidateHostedOrigin(origin)
	if err != nil {
		return fail("config", "LEDGER_ORIGIN must be a canonical https DNS origin")
	}
	tokenPath, err := requireEnv(workerTokenFileEnv)
	if err != nil {
		return err
	}
	token, err := loadHostedWorkerTokenFile(tokenPath)
	if err != nil {
		return err
	}
	if _, err := validateHostedRoot(rootPath, environment); err != nil {
		return err
	}
	root, err := os.OpenRoot(rootPath)
	if err != nil {
		return fail("config", "cannot open sandbox root")
	}
	defer func() { _ = root.Close() }()
	folders, err := buildWorkerFolders(environment, labels, root)
	if err != nil {
		return err
	}

	client, closeIdle := newHostedWorkerClient(target)
	defer closeIdle()
	w := &worker{
		base:     origin,
		token:    token,
		env:      environment,
		label:    folders[0].label,
		folderID: folders[0].folderID,
		folders:  folders,
		rootPath: rootPath,
		root:     root,
		client:   client,
		logger:   log.New(os.Stderr, "worker: ", log.LstdFlags|log.LUTC),
	}

	return w.runLoop(ctx, false, managedEditorial, managedEditorial)
}

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGTERM, os.Interrupt)
	defer stop()

	args := os.Args[1:]
	var err error
	if os.Getenv("LEDGER_RUNTIME") == "hosted" && len(args) > 0 {
		if args[0] == "transcribe" && len(args) >= 2 {
			err = runHosted(ctx, args...)
		} else {
			err = fail("config", "hosted worker supports only transcribe subcommand")
		}
	} else {
		switch {
		case len(args) == 0:
			err = run(ctx)
		case len(args) >= 2 && args[0] == "transcribe":
			err = runTranscribe(ctx, args[1:])
		case len(args) == 2 && args[0] == "editorial":
			err = runEditorial(ctx, args[1])
		case len(args) == 2 && args[0] == "release-preview":
			err = runReleasePreview(args[1])
		case (len(args) == 3 || len(args) == 4) && args[0] == "release-apply":
			edition := ""
			if len(args) == 4 {
				edition = args[3]
			}
			err = runReleaseApply(args[1], args[2], edition)
		default:
			fmt.Fprintln(os.Stderr, "worker: usage: worker [transcribe --campaign <label> --input <audio.zip> --output <new-dir> --guild <id> --channel <id> --recording <id> --digest <sha256> --start <RFC3339>] [editorial <absolute-manifest.json>] [release-preview <absolute-manifest.json>] [release-apply <absolute-manifest.json> <preview-hash> [edition]]")
			os.Exit(2)
		}
	}
	if err != nil {
		var fatal *fatalError
		if errors.As(err, &fatal) {
			fmt.Fprintf(os.Stderr, "worker: %s: %s\n", fatal.category, fatal.message)
		} else {
			fmt.Fprintln(os.Stderr, "worker: internal: startup failed")
		}
		os.Exit(1)
	}
}
