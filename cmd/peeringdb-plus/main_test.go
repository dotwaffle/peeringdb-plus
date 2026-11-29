package main

import (
	"context"
	"encoding/json"
	"net"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/dotwaffle/peeringdb-plus/internal/config"
	"github.com/dotwaffle/peeringdb-plus/internal/database"
	pdbsync "github.com/dotwaffle/peeringdb-plus/internal/sync"
)

// TestDiscoveryBody locks the GET / service-discovery payload to a dynamic
// version (sourced from buildinfo via -ldflags injection) rather than the old
// hardcoded "0.1.0" banner, and guards that it stays valid JSON.
func TestDiscoveryBody(t *testing.T) {
	t.Parallel()
	body := discoveryBody("v9.9.9-test")
	var m map[string]any
	if err := json.Unmarshal([]byte(body), &m); err != nil {
		t.Fatalf("discovery body is not valid JSON: %v\nbody: %s", err, body)
	}
	if m["version"] != "v9.9.9-test" {
		t.Errorf("version = %v, want the passed-in v9.9.9-test (regression: must not be a hardcoded banner)", m["version"])
	}
	if m["name"] != "peeringdb-plus" {
		t.Errorf("name = %v, want peeringdb-plus", m["name"])
	}
	for key, want := range map[string]string{
		"mcp":              "/mcp",
		"mcp_server_card":  "/.well-known/mcp/server-card.json",
		"skill":            "/skills/peeringdb-plus/SKILL.md",
		"skill_well_known": "/.well-known/agent-skills/peeringdb-plus/SKILL.md",
		"skill_index":      "/.well-known/agent-skills/index.json",
		"skill_archive":    "/skills/peeringdb-plus.zip",
		"llms":             "/llms.txt",
	} {
		if got := m[key]; got != want {
			t.Errorf("%s = %v, want %q", key, got, want)
		}
	}
	// The version must interpolate dynamically -- distinct inputs yield distinct
	// bodies -- so the old static "0.1.0" banner can't silently creep back.
	if strings.Contains(discoveryBody("vAAA"), "vBBB") || !strings.Contains(discoveryBody("vBBB"), "vBBB") {
		t.Error("discoveryBody must interpolate the version argument, not hardcode it")
	}
}

// TestFreshnessFromDB verifies the freshness gauge reads sync_status live:
// no successful sync reports no observation, a failed sync is ignored, and a
// successful sync reports its completion time. Backed by a real SQLite DB so
// the read path is exercised end-to-end without a metric reader.
func TestFreshnessFromDB(t *testing.T) {
	t.Parallel()
	ctx := context.Background()

	_, db, err := database.Open(filepath.Join(t.TempDir(), "freshness.db"), false)
	if err != nil {
		t.Fatalf("open db: %v", err)
	}
	t.Cleanup(func() { _ = db.Close() })
	if err := pdbsync.InitStatusTable(ctx, db); err != nil {
		t.Fatalf("init status table: %v", err)
	}

	// No rows yet → no observation.
	if _, ok := freshnessFromDB(ctx, db); ok {
		t.Error("empty sync_status should report no observation")
	}

	// A failure without an earlier success produces no observation.
	failID, err := pdbsync.RecordSyncStart(ctx, db, time.Now(), "incremental")
	if err != nil {
		t.Fatalf("record failed start: %v", err)
	}
	if err := pdbsync.RecordSyncComplete(ctx, db, failID, pdbsync.Status{
		LastSyncAt: time.Now(),
		Status:     "failed",
	}); err != nil {
		t.Fatalf("record failed complete: %v", err)
	}
	if _, ok := freshnessFromDB(ctx, db); ok {
		t.Error("failed sync should report no observation")
	}

	// A successful sync → reports its completion time.
	want := time.Now().Add(-2 * time.Minute).UTC().Truncate(time.Second)
	okID, err := pdbsync.RecordSyncStart(ctx, db, want, "incremental")
	if err != nil {
		t.Fatalf("record success start: %v", err)
	}
	if err := pdbsync.RecordSyncComplete(ctx, db, okID, pdbsync.Status{
		LastSyncAt: want,
		Status:     "success",
	}); err != nil {
		t.Fatalf("record success complete: %v", err)
	}
	got, ok := freshnessFromDB(ctx, db)
	if !ok {
		t.Fatal("successful sync should report an observation")
	}
	if !got.Equal(want) {
		t.Errorf("freshness time = %v, want %v", got, want)
	}

	for _, status := range []string{"running", "failed", "success"} {
		t.Run(status, func(t *testing.T) {
			completed := want.Add(time.Minute)
			id, err := pdbsync.RecordSyncStart(ctx, db, completed, "incremental")
			if err != nil {
				t.Fatal(err)
			}
			if status != "running" {
				if err := pdbsync.RecordSyncComplete(ctx, db, id, pdbsync.Status{
					LastSyncAt: completed,
					Status:     status,
				}); err != nil {
					t.Fatal(err)
				}
			}
			expected := want
			if status == "success" {
				expected = completed
			}
			got, ok := freshnessFromDB(ctx, db)
			if !ok || !got.Equal(expected) {
				t.Errorf("freshness after %s = (%v, %v), want (%v, true)", status, got, ok, expected)
			}
		})
	}
}

func TestSyncReplay_FlyReplica(t *testing.T) {
	// When isPrimaryFn returns false AND FLY_REGION is set, POST /sync
	// replays to the machine named in the LiteFS lease file, which can be
	// in any region of the primary group. Without a known primary, or
	// with a lease file that names this machine, it answers 503.
	tests := []struct {
		name        string
		primaryHost func() string
		wantCode    int
		wantReplay  string
	}{
		{"lease holder known", func() string { return "48e1ddea215398" }, http.StatusTemporaryRedirect, "instance=48e1ddea215398"},
		{"no lease holder", func() string { return "" }, http.StatusServiceUnavailable, ""},
		{"nil lookup", nil, http.StatusServiceUnavailable, ""},
		{"lease file names this machine", func() string { return "d8d3e31b367d18" }, http.StatusServiceUnavailable, ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Setenv("FLY_REGION", "iad")
			t.Setenv("FLY_MACHINE_ID", "d8d3e31b367d18")

			handler := newSyncHandler(t.Context(), SyncHandlerInput{
				IsPrimaryFn: func() bool { return false },
				PrimaryHost: tt.primaryHost,
				SyncToken:   "test-token",
				DefaultMode: config.SyncModeFull,
				SyncFn:      func(_ context.Context, _ config.SyncMode) {},
			})

			req := httptest.NewRequest("POST", "/sync", nil)
			rec := httptest.NewRecorder()
			handler.ServeHTTP(rec, req)

			if rec.Code != tt.wantCode {
				t.Fatalf("want status %d, got %d", tt.wantCode, rec.Code)
			}
			if replay := rec.Header().Get("fly-replay"); replay != tt.wantReplay {
				t.Fatalf("want fly-replay %q, got %q", tt.wantReplay, replay)
			}
		})
	}
}

func TestSyncReplay_LocalNonPrimary(t *testing.T) {
	// When isPrimaryFn returns false AND FLY_REGION is empty (local dev),
	// POST /sync should return 503 "not primary".
	// Ensure FLY_REGION is explicitly unset.
	t.Setenv("FLY_REGION", "")

	handler := newSyncHandler(t.Context(), SyncHandlerInput{
		IsPrimaryFn: func() bool { return false },
		SyncToken:   "test-token",
		DefaultMode: config.SyncModeFull,
		SyncFn:      func(_ context.Context, _ config.SyncMode) {},
	})

	req := httptest.NewRequest("POST", "/sync", nil)
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)

	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("want status %d, got %d", http.StatusServiceUnavailable, rec.Code)
	}
	body := rec.Body.String()
	if !strings.Contains(body, "not primary") {
		t.Fatalf("want body containing %q, got %q", "not primary", body)
	}
}

func TestSyncReplay_PrimaryDirect(t *testing.T) {
	// Table-driven tests for primary behavior (T-1).
	tests := []struct {
		name       string
		token      string
		header     string
		queryMode  string
		wantStatus int
		wantBody   string
	}{
		{
			name:       "valid token returns 202",
			token:      "test-token",
			header:     "test-token",
			wantStatus: http.StatusAccepted,
			wantBody:   `{"status":"accepted"}`,
		},
		{
			name:       "missing token returns 401",
			token:      "test-token",
			header:     "",
			wantStatus: http.StatusUnauthorized,
			wantBody:   "unauthorized",
		},
		{
			name:       "invalid token returns 401",
			token:      "test-token",
			header:     "wrong-token",
			wantStatus: http.StatusUnauthorized,
			wantBody:   "unauthorized",
		},
		{
			name:       "mode override full returns 202",
			token:      "test-token",
			header:     "test-token",
			queryMode:  "full",
			wantStatus: http.StatusAccepted,
			wantBody:   `{"status":"accepted"}`,
		},
		{
			name:       "mode override incremental returns 202",
			token:      "test-token",
			header:     "test-token",
			queryMode:  "incremental",
			wantStatus: http.StatusAccepted,
			wantBody:   `{"status":"accepted"}`,
		},
		{
			name:       "invalid mode returns 400",
			token:      "test-token",
			header:     "test-token",
			queryMode:  "invalid",
			wantStatus: http.StatusBadRequest,
			wantBody:   "invalid mode",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			handler := newSyncHandler(t.Context(), SyncHandlerInput{
				IsPrimaryFn: func() bool { return true },
				SyncToken:   tt.token,
				DefaultMode: config.SyncModeFull,
				SyncFn:      func(_ context.Context, _ config.SyncMode) {},
			})

			path := "/sync"
			if tt.queryMode != "" {
				path += "?mode=" + tt.queryMode
			}
			req := httptest.NewRequest("POST", path, nil)
			if tt.header != "" {
				req.Header.Set("X-Sync-Token", tt.header)
			}
			rec := httptest.NewRecorder()
			handler.ServeHTTP(rec, req)

			if rec.Code != tt.wantStatus {
				t.Fatalf("want status %d, got %d", tt.wantStatus, rec.Code)
			}
			body := rec.Body.String()
			if !strings.Contains(body, tt.wantBody) {
				t.Fatalf("want body containing %q, got %q", tt.wantBody, body)
			}
		})
	}
}

func TestServerProtocols_H2C(t *testing.T) {
	// Verify h2c configuration: HTTP/1.1 + UnencryptedHTTP2 on same port.
	var protocols http.Protocols
	protocols.SetHTTP1(true)
	protocols.SetUnencryptedHTTP2(true)

	if !protocols.HTTP1() {
		t.Fatal("want HTTP1 enabled")
	}
	if !protocols.UnencryptedHTTP2() {
		t.Fatal("want UnencryptedHTTP2 enabled")
	}

	mux := http.NewServeMux()
	mux.HandleFunc("GET /test", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-Proto", r.Proto)
		w.WriteHeader(http.StatusOK)
	})

	srv := &http.Server{
		Handler:   mux,
		Protocols: &protocols,
	}

	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	t.Cleanup(func() { ln.Close() })

	go srv.Serve(ln) //nolint:errcheck // test server
	t.Cleanup(func() { srv.Close() })

	// Make HTTP/2 prior-knowledge (h2c) request. With only
	// UnencryptedHTTP2 set, the transport sends h2c for http:// URLs.
	var clientProtocols http.Protocols
	clientProtocols.SetUnencryptedHTTP2(true)
	h2Client := &http.Client{Transport: &http.Transport{Protocols: &clientProtocols}}
	t.Cleanup(func() { h2Client.CloseIdleConnections() })

	resp, err := h2Client.Get("http://" + ln.Addr().String() + "/test")
	if err != nil {
		t.Fatalf("h2c request: %v", err)
	}
	defer resp.Body.Close()

	if resp.Proto != "HTTP/2.0" {
		t.Fatalf("want proto %q, got %q", "HTTP/2.0", resp.Proto)
	}
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("want status %d, got %d", http.StatusOK, resp.StatusCode)
	}
}

func TestNewStartupPolicy(t *testing.T) {
	p := newStartupPolicy(true)
	if !p.ShouldMigrateSchema || !p.ShouldInitSyncStatus {
		t.Fatalf("primary policy should enable migration + sync status init, got %+v", p)
	}

	p = newStartupPolicy(false)
	if p.ShouldMigrateSchema || p.ShouldInitSyncStatus {
		t.Fatalf("replica policy should disable migration + sync status init, got %+v", p)
	}
}
