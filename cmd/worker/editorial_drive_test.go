// SPDX-License-Identifier: GPL-3.0-or-later

package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"

	"gm-ledger/internal/editorial"
)

const (
	driveTestFolderID   = "folder_1"
	driveTestTokenEnv   = "LEDGER_TEST_EDITORIAL_DRIVE_TOKEN"
	driveTestToken      = "private-installation-token"
	driveTestFileID     = "file-1"
	driveTestRevisionID = "rev-1"
	driveTestFields     = "nextPageToken,files(id,name,mimeType,parents,headRevisionId,size,sha256Checksum)"
	driveTestQuery      = "'folder_1' in parents and trashed = false and mimeType = 'application/zip'"
)

func driveTestSHA256(data []byte) string {
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

func driveTestArchive() []byte {
	return []byte("PK\x03\x04bounded-drive-fixture-archive")
}

func driveTestSetup(t *testing.T, handler http.HandlerFunc) (*managedDriveConfig, *httptest.Server) {
	t.Helper()
	server := httptest.NewServer(handler)
	t.Cleanup(server.Close)
	t.Setenv(managedDriveTestOriginEnv, server.URL)
	t.Setenv(driveTestTokenEnv, driveTestToken)
	return &managedDriveConfig{FolderID: driveTestFolderID, TokenEnv: driveTestTokenEnv}, server
}

func driveTestFileJSON(t *testing.T, id, head, parent, mime, size, sum string) string {
	t.Helper()
	return fmt.Sprintf(`{"id":%q,"name":"recording.zip","mimeType":%q,"parents":[%q],"headRevisionId":%q,"size":%q,"sha256Checksum":%q}`,
		id, mime, parent, head, size, sum)
}

func driveTestListBody(t *testing.T, next string, files ...string) string {
	t.Helper()
	body := `{"files":[` + strings.Join(files, ",") + `]}`
	if next != "" {
		body = `{"nextPageToken":` + strconv.Quote(next) + `,"files":[` + strings.Join(files, ",") + `]}`
	}
	return body
}

func driveTestCheckRequest(t *testing.T, r *http.Request, path, accept string) bool {
	t.Helper()
	ok := true
	if r.Method != http.MethodGet {
		t.Errorf("method = %q, want GET", r.Method)
		ok = false
	}
	if r.URL.Path != path {
		t.Errorf("path = %q, want %q", r.URL.Path, path)
		ok = false
	}
	if got := r.Header.Get("Authorization"); got != "Bearer "+driveTestToken {
		t.Errorf("authorization = %q", got)
		ok = false
	}
	if got := r.Header.Get("Accept"); got != accept {
		t.Errorf("accept = %q, want %q", got, accept)
		ok = false
	}
	return ok
}

func TestManagedDriveConfigStrictJSONShape(t *testing.T) {
	var cfg managedDriveConfig
	if err := strictEditorialJSON([]byte(`{"folderId":"folder_1","tokenEnv":"LEDGER_TEST_EDITORIAL_DRIVE_TOKEN"}`), &cfg); err != nil {
		t.Fatal(err)
	}
	if cfg.FolderID != driveTestFolderID || cfg.TokenEnv != driveTestTokenEnv {
		t.Fatalf("config = %+v", cfg)
	}
	if err := strictEditorialJSON([]byte(`{"folderId":"folder_1","tokenEnv":"X","extra":true}`), &cfg); err == nil {
		t.Fatal("unknown field must be rejected")
	}
}

func TestManagedDriveListExactRequestsAndCursor(t *testing.T) {
	data := driveTestArchive()
	sum := driveTestSHA256(data)
	first := driveTestFileJSON(t, "file-1", "rev-1", driveTestFolderID, managedDriveZipMIME, strconv.Itoa(len(data)), sum)
	second := driveTestFileJSON(t, "file-2", "rev-2", driveTestFolderID, managedDriveZipMIME, strconv.Itoa(len(data)), sum)
	var calls atomic.Int64
	cfg, _ := driveTestSetup(t, func(w http.ResponseWriter, r *http.Request) {
		if !driveTestCheckRequest(t, r, "/files", "application/json") {
			http.Error(w, "bad request", http.StatusBadRequest)
			return
		}
		query := r.URL.Query()
		if query.Get("q") != driveTestQuery || query.Get("pageSize") != "64" || query.Get("fields") != driveTestFields {
			t.Errorf("list query = %v", query)
			http.Error(w, "bad query", http.StatusBadRequest)
			return
		}
		call := calls.Add(1)
		w.Header().Set("Content-Type", "application/json")
		switch call {
		case 1:
			if len(query) != 3 || query.Has("pageToken") {
				t.Errorf("first page query = %v", query)
				http.Error(w, "bad cursor", http.StatusBadRequest)
				return
			}
			_, _ = w.Write([]byte(driveTestListBody(t, "cursor-1", first)))
		case 2:
			if len(query) != 4 || query.Get("pageToken") != "cursor-1" {
				t.Errorf("second page query = %v", query)
				http.Error(w, "bad cursor", http.StatusBadRequest)
				return
			}
			_, _ = w.Write([]byte(driveTestListBody(t, "", second)))
		default:
			t.Errorf("unexpected request %d", call)
			http.Error(w, "unexpected", http.StatusInternalServerError)
		}
	})
	files, err := cfg.list(context.Background())
	if err != nil {
		t.Fatalf("list: %v", err)
	}
	if calls.Load() != 2 || len(files) != 2 {
		t.Fatalf("calls = %d, files = %+v", calls.Load(), files)
	}
	want := []managedDriveFile{
		{ID: "file-1", Name: "recording.zip", MimeType: managedDriveZipMIME, HeadRevisionID: "rev-1", ParentID: driveTestFolderID, Size: int64(len(data)), SHA256: sum},
		{ID: "file-2", Name: "recording.zip", MimeType: managedDriveZipMIME, HeadRevisionID: "rev-2", ParentID: driveTestFolderID, Size: int64(len(data)), SHA256: sum},
	}
	for i := range want {
		if files[i] != want[i] {
			t.Fatalf("file %d = %+v, want %+v", i, files[i], want[i])
		}
	}
}

func TestManagedDriveWriteRevisionExactRequest(t *testing.T) {
	data := driveTestArchive()
	sum := driveTestSHA256(data)
	var calls atomic.Int64
	cfg, _ := driveTestSetup(t, func(w http.ResponseWriter, r *http.Request) {
		if !driveTestCheckRequest(t, r, "/files/file-1/revisions/rev-1", managedDriveZipMIME) {
			http.Error(w, "bad request", http.StatusBadRequest)
			return
		}
		if len(r.URL.Query()) != 1 || r.URL.Query().Get("alt") != "media" {
			t.Errorf("media query = %v", r.URL.Query())
			http.Error(w, "bad query", http.StatusBadRequest)
			return
		}
		calls.Add(1)
		w.Header().Set("Content-Type", managedDriveZipMIME)
		_, _ = w.Write(data)
	})
	file := managedDriveFile{
		ID: driveTestFileID, Name: "recording.zip", MimeType: managedDriveZipMIME,
		HeadRevisionID: driveTestRevisionID, ParentID: driveTestFolderID,
		Size: int64(len(data)), SHA256: sum,
	}
	var dst bytes.Buffer
	gotDigest, gotBytes, err := cfg.writeRevision(context.Background(), file, &dst)
	if err != nil {
		t.Fatalf("writeRevision: %v", err)
	}
	if calls.Load() != 1 || gotDigest != sum || gotBytes != int64(len(data)) || !bytes.Equal(dst.Bytes(), data) {
		t.Fatalf("calls = %d, digest = %q, bytes = %d, dst = %q", calls.Load(), gotDigest, gotBytes, dst.Bytes())
	}
}

func TestManagedDriveListRejectsMalformedResponses(t *testing.T) {
	data := driveTestArchive()
	sum := driveTestSHA256(data)
	size := strconv.Itoa(len(data))
	valid := driveTestFileJSON(t, "file-1", "rev-1", driveTestFolderID, managedDriveZipMIME, size, sum)
	cases := []struct {
		name   string
		status int
		body   string
	}{
		{"http error", http.StatusInternalServerError, driveTestListBody(t, "", valid)},
		{"not json", http.StatusOK, "private-response-secret"},
		{"unknown field", http.StatusOK, `{"files":[],"extra":true}`},
		{"duplicate key", http.StatusOK, `{"files":[],"files":[]}`},
		{"missing files", http.StatusOK, `{}`},
		{"null files", http.StatusOK, `{"files":null}`},
		{"wrong parent", http.StatusOK, driveTestListBody(t, "", driveTestFileJSON(t, "file-1", "rev-1", "other", managedDriveZipMIME, size, sum))},
		{"multiple parents", http.StatusOK, `{"files":[{"id":"file-1","name":"x.zip","mimeType":"application/zip","parents":["folder_1","other"],"headRevisionId":"rev-1","size":"` + size + `","sha256Checksum":"` + sum + `"}]}`},
		{"pdf mime", http.StatusOK, driveTestListBody(t, "", driveTestFileJSON(t, "file-1", "rev-1", driveTestFolderID, "application/pdf", size, sum))},
		{"missing head revision", http.StatusOK, driveTestListBody(t, "", driveTestFileJSON(t, "file-1", "", driveTestFolderID, managedDriveZipMIME, size, sum))},
		{"unsafe file id", http.StatusOK, driveTestListBody(t, "", driveTestFileJSON(t, "../file", "rev-1", driveTestFolderID, managedDriveZipMIME, size, sum))},
		{"zero size", http.StatusOK, driveTestListBody(t, "", driveTestFileJSON(t, "file-1", "rev-1", driveTestFolderID, managedDriveZipMIME, "0", sum))},
		{"noncanonical size", http.StatusOK, driveTestListBody(t, "", driveTestFileJSON(t, "file-1", "rev-1", driveTestFolderID, managedDriveZipMIME, "01", sum))},
		{"oversized", http.StatusOK, driveTestListBody(t, "", driveTestFileJSON(t, "file-1", "rev-1", driveTestFolderID, managedDriveZipMIME, strconv.FormatInt(editorialArchiveLimit+1, 10), sum))},
		{"uppercase checksum", http.StatusOK, driveTestListBody(t, "", driveTestFileJSON(t, "file-1", "rev-1", driveTestFolderID, managedDriveZipMIME, size, strings.ToUpper(sum)))},
		{"missing checksum", http.StatusOK, driveTestListBody(t, "", driveTestFileJSON(t, "file-1", "rev-1", driveTestFolderID, managedDriveZipMIME, size, ""))},
		{"trashed", http.StatusOK, `{"files":[{"id":"file-1","name":"x.zip","mimeType":"application/zip","parents":["folder_1"],"headRevisionId":"rev-1","size":"` + size + `","sha256Checksum":"` + sum + `","trashed":true}]}`},
		{"duplicate file", http.StatusOK, driveTestListBody(t, "", valid, valid)},
		{"invalid cursor", http.StatusOK, driveTestListBody(t, "bad cursor", valid)},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			cfg, _ := driveTestSetup(t, func(w http.ResponseWriter, r *http.Request) {
				w.WriteHeader(tc.status)
				_, _ = w.Write([]byte(tc.body))
			})
			if _, err := cfg.list(context.Background()); err == nil {
				t.Fatal("malformed response must be rejected")
			}
		})
	}
}

func TestManagedDriveListCursorAndBounds(t *testing.T) {
	data := driveTestArchive()
	sum := driveTestSHA256(data)
	size := strconv.Itoa(len(data))
	t.Run("repeated cursor", func(t *testing.T) {
		var calls atomic.Int64
		file := driveTestFileJSON(t, "file-1", "rev-1", driveTestFolderID, managedDriveZipMIME, size, sum)
		cfg, _ := driveTestSetup(t, func(w http.ResponseWriter, r *http.Request) {
			calls.Add(1)
			_, _ = w.Write([]byte(driveTestListBody(t, "same-cursor", file)))
		})
		if _, err := cfg.list(context.Background()); err == nil {
			t.Fatal("repeated cursor must be rejected")
		}
		if calls.Load() > 2 {
			t.Fatalf("list followed repeated cursor %d times", calls.Load())
		}
	})
	t.Run("too many files", func(t *testing.T) {
		files := make([]string, 65)
		for i := range files {
			files[i] = driveTestFileJSON(t, fmt.Sprintf("file-%d", i), "rev-1", driveTestFolderID, managedDriveZipMIME, size, sum)
		}
		cfg, _ := driveTestSetup(t, func(w http.ResponseWriter, r *http.Request) {
			_, _ = w.Write([]byte(driveTestListBody(t, "", files...)))
		})
		if _, err := cfg.list(context.Background()); err == nil {
			t.Fatal("more than 64 files must be rejected")
		}
	})
	t.Run("cursor with more than limit", func(t *testing.T) {
		files := make([]string, 64)
		for i := range files {
			files[i] = driveTestFileJSON(t, fmt.Sprintf("file-%d", i), "rev-1", driveTestFolderID, managedDriveZipMIME, size, sum)
		}
		cfg, _ := driveTestSetup(t, func(w http.ResponseWriter, r *http.Request) {
			_, _ = w.Write([]byte(driveTestListBody(t, "more", files...)))
		})
		if _, err := cfg.list(context.Background()); err == nil {
			t.Fatal("cursor after list limit must be rejected")
		}
	})
	t.Run("cancelled context", func(t *testing.T) {
		cfg, _ := driveTestSetup(t, func(w http.ResponseWriter, r *http.Request) {
			_, _ = w.Write([]byte(driveTestListBody(t, "")))
		})
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		if _, err := cfg.list(ctx); err == nil {
			t.Fatal("cancelled list must fail")
		}
	})
}

func TestManagedDriveWriteRevisionChecksDigestAndSize(t *testing.T) {
	data := driveTestArchive()
	sum := driveTestSHA256(data)
	validFile := managedDriveFile{
		ID: driveTestFileID, Name: "recording.zip", MimeType: managedDriveZipMIME,
		HeadRevisionID: driveTestRevisionID, ParentID: driveTestFolderID,
		Size: int64(len(data)), SHA256: sum,
	}
	t.Run("wrong digest", func(t *testing.T) {
		cfg, _ := driveTestSetup(t, func(w http.ResponseWriter, r *http.Request) {
			_, _ = w.Write(data)
		})
		file := validFile
		file.SHA256 = strings.Repeat("0", 64)
		var dst bytes.Buffer
		digest, n, err := cfg.writeRevision(context.Background(), file, &dst)
		if err == nil || digest != "" || n != 0 {
			t.Fatalf("digest = %q, bytes = %d, err = %v", digest, n, err)
		}
	})
	t.Run("short body", func(t *testing.T) {
		cfg, _ := driveTestSetup(t, func(w http.ResponseWriter, r *http.Request) {
			_, _ = w.Write(data[:len(data)-1])
		})
		var dst bytes.Buffer
		if _, _, err := cfg.writeRevision(context.Background(), validFile, &dst); err == nil {
			t.Fatal("short body must fail")
		}
	})
	t.Run("long chunked body", func(t *testing.T) {
		cfg, _ := driveTestSetup(t, func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(http.StatusOK)
			if flusher, ok := w.(http.Flusher); ok {
				flusher.Flush()
			}
			_, _ = w.Write(append(append([]byte{}, data...), 'x'))
		})
		var dst bytes.Buffer
		if _, _, err := cfg.writeRevision(context.Background(), validFile, &dst); err == nil {
			t.Fatal("oversized body must fail")
		}
	})
	t.Run("non-200 status", func(t *testing.T) {
		cfg, _ := driveTestSetup(t, func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(http.StatusPartialContent)
			_, _ = w.Write(data)
		})
		var dst bytes.Buffer
		if _, _, err := cfg.writeRevision(context.Background(), validFile, &dst); err == nil {
			t.Fatal("non-200 response must fail")
		}
	})
	t.Run("invalid metadata before request", func(t *testing.T) {
		var calls atomic.Int64
		cfg, _ := driveTestSetup(t, func(w http.ResponseWriter, r *http.Request) {
			calls.Add(1)
			_, _ = w.Write(data)
		})
		file := validFile
		file.ParentID = "other"
		var dst bytes.Buffer
		if _, _, err := cfg.writeRevision(context.Background(), file, &dst); err == nil {
			t.Fatal("wrong parent must fail")
		}
		if calls.Load() != 0 {
			t.Fatal("invalid metadata reached the server")
		}
	})
}

func TestManagedDriveBlocksRedirect(t *testing.T) {
	var targetHits atomic.Int64
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		targetHits.Add(1)
		_, _ = w.Write([]byte("private-response-secret"))
	}))
	defer target.Close()
	cfg, _ := driveTestSetup(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Location", target.URL+"/redirected")
		w.WriteHeader(http.StatusFound)
		_, _ = w.Write([]byte("private-response-secret"))
	})
	if _, err := cfg.list(context.Background()); err == nil {
		t.Fatal("redirecting list must fail")
	} else if strings.Contains(err.Error(), driveTestToken) || strings.Contains(err.Error(), "private-response-secret") {
		t.Fatalf("error leaked private data: %v", err)
	}
	data := driveTestArchive()
	file := managedDriveFile{
		ID: driveTestFileID, MimeType: managedDriveZipMIME, HeadRevisionID: driveTestRevisionID,
		ParentID: driveTestFolderID, Size: int64(len(data)), SHA256: driveTestSHA256(data),
	}
	var dst bytes.Buffer
	if _, _, err := cfg.writeRevision(context.Background(), file, &dst); err == nil {
		t.Fatal("redirecting revision must fail")
	}
	if targetHits.Load() != 0 {
		t.Fatalf("redirect target received %d requests", targetHits.Load())
	}
}

func TestManagedDriveDiscoveryEndToEndPinnedSnapshot(t *testing.T) {
	w, dir, _, _, _ := setupManagedConfigFixture(t)
	data := managedTestZip(t, managedTestRecordingID, managedTestGuildID, managedTestChannelID, managedTestStart, "Pinned drive snapshot.")
	sum := driveTestSHA256(data)
	var listCalls, mediaCalls atomic.Int64
	driveCfg, _ := driveTestSetup(t, func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/files":
			if !driveTestCheckRequest(t, r, "/files", "application/json") {
				http.Error(w, "bad request", http.StatusBadRequest)
				return
			}
			query := r.URL.Query()
			if query.Get("q") != driveTestQuery || query.Get("pageSize") != "64" ||
				query.Get("fields") != driveTestFields || len(query) != 3 || query.Has("pageToken") {
				t.Errorf("list query = %v", query)
				http.Error(w, "bad query", http.StatusBadRequest)
				return
			}
			listCalls.Add(1)
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(driveTestListBody(t, "",
				driveTestFileJSON(t, driveTestFileID, driveTestRevisionID, driveTestFolderID,
					managedDriveZipMIME, strconv.Itoa(len(data)), sum))))
		case "/files/" + driveTestFileID + "/revisions/" + driveTestRevisionID:
			if !driveTestCheckRequest(t, r, "/files/"+driveTestFileID+"/revisions/"+driveTestRevisionID, managedDriveZipMIME) {
				http.Error(w, "bad request", http.StatusBadRequest)
				return
			}
			if len(r.URL.Query()) != 1 || r.URL.Query().Get("alt") != "media" {
				t.Errorf("media query = %v", r.URL.Query())
				http.Error(w, "bad query", http.StatusBadRequest)
				return
			}
			mediaCalls.Add(1)
			w.Header().Set("Content-Type", managedDriveZipMIME)
			_, _ = w.Write(data)
		default:
			http.Error(w, "not found", http.StatusNotFound)
		}
	})
	config := managedTestConfig()
	config.Campaigns[0].InboxDir = ""
	config.Campaigns[0].Drive = driveCfg
	writeManagedTestConfig(t, filepath.Join(dir, managedEditorialConfigName), config)
	setup, err := w.loadManagedEditorialSetup()
	if err != nil {
		t.Fatalf("loadManagedEditorialSetup: %v", err)
	}
	binding := setup.bindings["campaign-one"]
	if binding.InboxDir != "" || binding.Drive == nil || binding.Drive.FolderID != driveTestFolderID ||
		binding.Drive.TokenEnv != driveTestTokenEnv {
		t.Fatalf("drive binding = %+v", binding)
	}
	result := w.discoverManagedRecordings(context.Background(), setup, managedTestInput())
	if !editorial.ValidScanResult(result) || result.Reason != "" || len(result.Candidates) != 1 ||
		result.Candidates[0].Digest != sum {
		t.Fatalf("scan result = %+v", result)
	}
	if listCalls.Load() != 1 || mediaCalls.Load() != 1 {
		t.Fatalf("drive calls = list %d media %d", listCalls.Load(), mediaCalls.Load())
	}
	spool := filepath.Join(dir, managedSpoolDir)
	entries, err := os.ReadDir(spool)
	if err != nil || len(entries) != 1 || entries[0].Name() != sum+".zip" {
		t.Fatalf("spool entries = %v, %v", entries, err)
	}
	stored, err := os.ReadFile(filepath.Join(spool, sum+".zip"))
	if err != nil || !bytes.Equal(stored, data) {
		t.Fatalf("stored spool bytes mismatch: %v", err)
	}
}

func TestManagedDriveDiscoveryCombinedLocalAndDrive(t *testing.T) {
	t.Run("duplicate digest deduped", func(t *testing.T) {
		w, dir := newManagedTestWorker(t)
		cfg, inbox, _ := managedDiscoverySetup(t, w, dir)
		data := managedTestZip(t, managedTestRecordingID, managedTestGuildID, managedTestChannelID, managedTestStart, "Shared recording.")
		sum := driveTestSHA256(data)
		if err := os.WriteFile(filepath.Join(inbox, "session.zip"), data, 0o600); err != nil {
			t.Fatal(err)
		}
		var listCalls, mediaCalls atomic.Int64
		driveCfg, _ := driveTestSetup(t, func(w http.ResponseWriter, r *http.Request) {
			switch r.URL.Path {
			case "/files":
				if !driveTestCheckRequest(t, r, "/files", "application/json") {
					http.Error(w, "bad request", http.StatusBadRequest)
					return
				}
				listCalls.Add(1)
				w.Header().Set("Content-Type", "application/json")
				_, _ = w.Write([]byte(driveTestListBody(t, "",
					driveTestFileJSON(t, driveTestFileID, driveTestRevisionID, driveTestFolderID,
						managedDriveZipMIME, strconv.Itoa(len(data)), sum))))
			case "/files/" + driveTestFileID + "/revisions/" + driveTestRevisionID:
				if !driveTestCheckRequest(t, r, "/files/"+driveTestFileID+"/revisions/"+driveTestRevisionID, managedDriveZipMIME) {
					http.Error(w, "bad request", http.StatusBadRequest)
					return
				}
				mediaCalls.Add(1)
				w.Header().Set("Content-Type", managedDriveZipMIME)
				_, _ = w.Write(data)
			default:
				http.Error(w, "not found", http.StatusNotFound)
			}
		})
		binding := cfg.bindings["campaign-one"]
		binding.Drive = driveCfg
		cfg.bindings["campaign-one"] = binding
		result := w.discoverManagedRecordings(context.Background(), cfg, managedTestInput())
		if !editorial.ValidScanResult(result) || result.Reason != "" || len(result.Candidates) != 1 ||
			result.Candidates[0].Digest != sum {
			t.Fatalf("scan result = %+v", result)
		}
		if listCalls.Load() != 1 || mediaCalls.Load() != 1 {
			t.Fatalf("drive calls = list %d media %d", listCalls.Load(), mediaCalls.Load())
		}
		entries, err := os.ReadDir(filepath.Join(dir, managedSpoolDir))
		if err != nil || len(entries) != 1 || entries[0].Name() != sum+".zip" {
			t.Fatalf("spool entries = %v, %v", entries, err)
		}
	})
	t.Run("different digest same identity ambiguous", func(t *testing.T) {
		w, dir := newManagedTestWorker(t)
		cfg, inbox, _ := managedDiscoverySetup(t, w, dir)
		localData := managedTestZip(t, managedTestRecordingID, managedTestGuildID, managedTestChannelID, managedTestStart, "First take.")
		driveData := managedTestZip(t, managedTestRecordingID, managedTestGuildID, managedTestChannelID, managedTestStart, "Second take.")
		if err := os.WriteFile(filepath.Join(inbox, "session.zip"), localData, 0o600); err != nil {
			t.Fatal(err)
		}
		driveCfg, _ := driveTestSetup(t, func(w http.ResponseWriter, r *http.Request) {
			switch r.URL.Path {
			case "/files":
				w.Header().Set("Content-Type", "application/json")
				_, _ = w.Write([]byte(driveTestListBody(t, "",
					driveTestFileJSON(t, driveTestFileID, driveTestRevisionID, driveTestFolderID,
						managedDriveZipMIME, strconv.Itoa(len(driveData)), driveTestSHA256(driveData)))))
			case "/files/" + driveTestFileID + "/revisions/" + driveTestRevisionID:
				w.Header().Set("Content-Type", managedDriveZipMIME)
				_, _ = w.Write(driveData)
			default:
				http.Error(w, "not found", http.StatusNotFound)
			}
		})
		binding := cfg.bindings["campaign-one"]
		binding.Drive = driveCfg
		cfg.bindings["campaign-one"] = binding
		result := w.discoverManagedRecordings(context.Background(), cfg, managedTestInput())
		if !editorial.ValidScanResult(result) || result.Reason != "ambiguous" || len(result.Candidates) != 0 {
			t.Fatalf("scan result = %+v", result)
		}
		assertManagedSpoolEmpty(t, dir)
	})
}

func TestManagedDriveDiscoveryCleansFailedSnapshot(t *testing.T) {
	w, dir := newManagedTestWorker(t)
	cfg, _, _ := managedDiscoverySetup(t, w, dir)
	data := managedTestZip(t, managedTestRecordingID, managedTestGuildID, managedTestChannelID, managedTestStart, "Wrong bytes.")
	driveCfg, _ := driveTestSetup(t, func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/files":
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(driveTestListBody(t, "",
				driveTestFileJSON(t, driveTestFileID, driveTestRevisionID, driveTestFolderID,
					managedDriveZipMIME, strconv.Itoa(len(data)), strings.Repeat("a", 64)))))
		case "/files/" + driveTestFileID + "/revisions/" + driveTestRevisionID:
			w.Header().Set("Content-Type", managedDriveZipMIME)
			_, _ = w.Write(data)
		default:
			http.Error(w, "not found", http.StatusNotFound)
		}
	})
	binding := cfg.bindings["campaign-one"]
	binding.InboxDir = ""
	binding.Drive = driveCfg
	cfg.bindings["campaign-one"] = binding
	result := w.discoverManagedRecordings(context.Background(), cfg, managedTestInput())
	if result.Reason != "state_unavailable" {
		t.Fatalf("scan result = %+v", result)
	}
	assertManagedSpoolEmpty(t, dir)
}

func TestManagedEditorialSetupDriveBindingSources(t *testing.T) {
	drive := func() *managedDriveConfig {
		return &managedDriveConfig{FolderID: driveTestFolderID, TokenEnv: driveTestTokenEnv}
	}
	cases := []struct {
		name  string
		setup func(*managedEditorialCampaign)
		ok    bool
	}{
		{"drive only", func(c *managedEditorialCampaign) {
			c.InboxDir = ""
			c.Drive = drive()
		}, true},
		{"inbox only", func(c *managedEditorialCampaign) {
			c.InboxDir = "inbox"
			c.Drive = nil
		}, true},
		{"both", func(c *managedEditorialCampaign) {
			c.InboxDir = "inbox"
			c.Drive = drive()
		}, true},
		{"neither", func(c *managedEditorialCampaign) {
			c.InboxDir = ""
			c.Drive = nil
		}, false},
		{"invalid drive folder", func(c *managedEditorialCampaign) {
			c.InboxDir = ""
			c.Drive = &managedDriveConfig{FolderID: "folder/other", TokenEnv: driveTestTokenEnv}
		}, false},
		{"invalid drive token env", func(c *managedEditorialCampaign) {
			c.InboxDir = ""
			c.Drive = &managedDriveConfig{FolderID: driveTestFolderID, TokenEnv: "BAD-NAME"}
		}, false},
		{"missing drive token", func(c *managedEditorialCampaign) {
			c.InboxDir = ""
			c.Drive = &managedDriveConfig{FolderID: driveTestFolderID, TokenEnv: "LEDGER_TEST_MISSING_DRIVE_TOKEN"}
		}, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			w, _, _, _, _ := setupManagedConfigFixture(t)
			t.Setenv(driveTestTokenEnv, driveTestToken)
			config := managedTestConfig()
			tc.setup(&config.Campaigns[0])
			writeManagedTestConfig(t, filepath.Join(w.rootPath, managedEditorialConfigName), config)
			setup, err := w.loadManagedEditorialSetup()
			if tc.ok {
				if err != nil {
					t.Fatalf("loadManagedEditorialSetup: %v", err)
				}
				binding := setup.bindings["campaign-one"]
				if (config.Campaigns[0].InboxDir != "" && binding.InboxDir == "") ||
					(config.Campaigns[0].Drive != nil && binding.Drive == nil) {
					t.Fatalf("binding = %+v", binding)
				}
			} else if err == nil {
				t.Fatal("expected managed configuration rejection")
			}
		})
	}
}

func TestManagedDriveRejectsUnsafeConfiguration(t *testing.T) {
	cfg, _ := driveTestSetup(t, func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(driveTestListBody(t, "")))
	})
	t.Run("invalid folder id", func(t *testing.T) {
		bad := *cfg
		bad.FolderID = "folder/other"
		if _, err := bad.list(context.Background()); err == nil {
			t.Fatal("invalid folder id must fail")
		}
	})
	t.Run("invalid token env name", func(t *testing.T) {
		bad := *cfg
		bad.TokenEnv = "BAD-NAME"
		if _, err := bad.list(context.Background()); err == nil {
			t.Fatal("invalid token env name must fail")
		}
	})
	t.Run("missing token", func(t *testing.T) {
		bad := *cfg
		bad.TokenEnv = "LEDGER_TEST_MISSING_DRIVE_TOKEN"
		if _, err := bad.list(context.Background()); err == nil {
			t.Fatal("missing token must fail")
		}
	})
	t.Run("whitespace token", func(t *testing.T) {
		t.Setenv("LEDGER_TEST_BAD_DRIVE_TOKEN", "token value")
		bad := *cfg
		bad.TokenEnv = "LEDGER_TEST_BAD_DRIVE_TOKEN"
		if _, err := bad.list(context.Background()); err == nil {
			t.Fatal("whitespace token must fail")
		}
	})
	t.Run("non-loopback test origin", func(t *testing.T) {
		for _, origin := range []string{
			"https://www.googleapis.com/drive/v3",
			"http://localhost:1234",
			"http://127.0.0.1:0",
			"http://127.0.0.1:1234/path",
		} {
			t.Setenv(managedDriveTestOriginEnv, origin)
			if _, err := cfg.list(context.Background()); err == nil {
				t.Fatalf("origin %q must fail", origin)
			}
		}
	})
	t.Run("nil config", func(t *testing.T) {
		var nilCfg *managedDriveConfig
		if _, err := nilCfg.list(context.Background()); err == nil {
			t.Fatal("nil list config must fail")
		}
		if _, _, err := nilCfg.writeRevision(context.Background(), managedDriveFile{}, &bytes.Buffer{}); err == nil {
			t.Fatal("nil revision config must fail")
		}
	})
	t.Run("nil destination", func(t *testing.T) {
		if _, _, err := cfg.writeRevision(context.Background(), managedDriveFile{
			ID: driveTestFileID, MimeType: managedDriveZipMIME, HeadRevisionID: driveTestRevisionID,
			ParentID: driveTestFolderID, Size: 1, SHA256: strings.Repeat("a", 64),
		}, nil); err == nil {
			t.Fatal("nil destination must fail")
		}
	})
}
