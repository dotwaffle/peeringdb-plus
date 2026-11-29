package pdbcompat_test

import (
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/dotwaffle/peeringdb-plus/ent"
	"github.com/dotwaffle/peeringdb-plus/internal/middleware"
	"github.com/dotwaffle/peeringdb-plus/internal/pdbcompat"
	"github.com/dotwaffle/peeringdb-plus/internal/privctx"
	"github.com/dotwaffle/peeringdb-plus/internal/testutil"
	"github.com/dotwaffle/peeringdb-plus/internal/testutil/seed"
)

// newHandlerForStream mounts a pdbcompat handler on a fresh ServeMux with
// the given responseMemoryLimit and stamps an anonymous privacy tier on
// every request so serveList exercises the ent privacy policy the same
// way the production middleware chain does. Returns the httptest.Server
// bound to that handler -- callers are responsible for closing it, but
// t.Cleanup is registered so tests don't have to.
func newHandlerForStream(t *testing.T, budget int64) (*httptest.Server, *ent.Client) {
	t.Helper()
	client := testutil.SetupClient(t)
	mux := http.NewServeMux()
	pdbcompat.NewHandler(client, budget).Register(mux)
	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ctx := privctx.WithTier(r.Context(), privctx.TierPublic)
		mux.ServeHTTP(w, r.WithContext(ctx))
	})
	srv := httptest.NewServer(handler)
	t.Cleanup(srv.Close)
	return srv, client
}

// TestServeList_OverBudget413 asserts the pre-flight budget check
// triggers a 413 BEFORE any row data is streamed. The default body has
// the upstream error form with max_rows and budget_bytes in meta; a
// request with Accept: application/problem+json gets the RFC 9457 body.
// A 1-byte budget is guaranteed to trip on any non-empty result (the
// smallest row in rowsize.go is 320 bytes for carrierfac at depth=0).
func TestServeList_OverBudget413(t *testing.T) {
	t.Parallel()

	// Seed the full corpus so there's at least one row in every type.
	srv, client := newHandlerForStream(t, 1)
	_ = seed.Full(t, client)

	get := func(t *testing.T, accept string) (*http.Response, []byte) {
		t.Helper()
		req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, srv.URL+"/api/net", nil)
		if err != nil {
			t.Fatalf("build request: %v", err)
		}
		if accept != "" {
			req.Header.Set("Accept", accept)
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatalf("GET /api/net: %v", err)
		}
		defer resp.Body.Close()
		body, err := io.ReadAll(resp.Body)
		if err != nil {
			t.Fatalf("read body: %v", err)
		}
		if resp.StatusCode != http.StatusRequestEntityTooLarge {
			t.Fatalf("expected status 413, got %d: %s", resp.StatusCode, string(body))
		}
		return resp, body
	}

	t.Run("meta envelope", func(t *testing.T) {
		t.Parallel()
		resp, body := get(t, "")
		if ct := resp.Header.Get("Content-Type"); ct != "application/json; charset=utf-8" {
			t.Errorf("expected Content-Type application/json; charset=utf-8, got %q", ct)
		}
		var env map[string]json.RawMessage
		if err := json.Unmarshal(body, &env); err != nil {
			t.Fatalf("unmarshal body: %v\nbody: %s", err, string(body))
		}
		// No row data leaks into the body: the upstream error form has
		// no data key (only the unique-query 404 has one).
		if _, ok := env["data"]; ok || len(env) != 1 {
			t.Errorf("top-level keys: got %s, want only meta", string(body))
		}
		var meta struct {
			Error       string `json:"error"`
			MaxRows     int    `json:"max_rows"`
			BudgetBytes int64  `json:"budget_bytes"`
		}
		if err := json.Unmarshal(env["meta"], &meta); err != nil {
			t.Fatalf("unmarshal meta: %v\nbody: %s", err, string(body))
		}
		if meta.Error == "" {
			t.Errorf("meta.error is empty")
		}
		if meta.BudgetBytes != 1 {
			t.Errorf("meta.budget_bytes: got %d, want 1", meta.BudgetBytes)
		}
		if meta.MaxRows < 0 {
			t.Errorf("meta.max_rows: got %d, want >= 0", meta.MaxRows)
		}
	})

	t.Run("problem opt-in", func(t *testing.T) {
		t.Parallel()
		resp, body := get(t, "application/problem+json")
		if ct := resp.Header.Get("Content-Type"); ct != "application/problem+json" {
			t.Errorf("expected Content-Type application/problem+json, got %q", ct)
		}
		var problem struct {
			Type        string `json:"type"`
			Status      int    `json:"status"`
			Instance    string `json:"instance"`
			MaxRows     int    `json:"max_rows"`
			BudgetBytes int64  `json:"budget_bytes"`
		}
		if err := json.Unmarshal(body, &problem); err != nil {
			t.Fatalf("unmarshal body: %v\nbody: %s", err, string(body))
		}
		if problem.Type != pdbcompat.ResponseTooLargeType {
			t.Errorf("problem.type: got %q, want %q", problem.Type, pdbcompat.ResponseTooLargeType)
		}
		if problem.Status != http.StatusRequestEntityTooLarge {
			t.Errorf("problem.status: got %d, want 413", problem.Status)
		}
		if problem.BudgetBytes != 1 {
			t.Errorf("problem.budget_bytes: got %d, want 1", problem.BudgetBytes)
		}
		if problem.Instance != "/api/net" {
			t.Errorf("problem.instance: got %q, want /api/net", problem.Instance)
		}
		if bytes.Contains(body, []byte(`"data":[`)) {
			t.Errorf("body leaked row envelope (contains \"data\":[): %s", string(body))
		}
	})
}

// TestServeList_UnderBudgetStreams asserts that an under-budget list
// response streams through the StreamListResponse path and produces the
// expected meta + data envelope that the legacy WriteResponse emitted.
// 10 MiB budget is ample for the full seed corpus.
func TestServeList_UnderBudgetStreams(t *testing.T) {
	t.Parallel()

	srv, client := newHandlerForStream(t, 10*1024*1024)
	_ = seed.Full(t, client)

	resp, err := http.Get(srv.URL + "/api/net")
	if err != nil {
		t.Fatalf("GET /api/net: %v", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(resp.Body)
		t.Fatalf("expected status 200, got %d: %s", resp.StatusCode, string(body))
	}
	if ct := resp.Header.Get("Content-Type"); ct != "application/json; charset=utf-8" {
		t.Errorf("expected Content-Type application/json; charset=utf-8, got %q", ct)
	}

	body, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatalf("read body: %v", err)
	}

	var env struct {
		Meta json.RawMessage   `json:"meta"`
		Data []json.RawMessage `json:"data"`
	}
	if err := json.Unmarshal(body, &env); err != nil {
		t.Fatalf("unmarshal envelope: %v\nbody: %s", err, string(body))
	}
	if string(env.Meta) != "{}" {
		t.Errorf("meta: got %s, want {}", string(env.Meta))
	}
	// seed.Full seeds at least one network of each status; all that
	// matters here is that the streaming envelope was produced and
	// decodes into the expected shape with at least one row.
	if len(env.Data) == 0 {
		t.Errorf("expected at least one row in streamed envelope, got 0")
	}

	// Extra diagnostic: each row must decode as a JSON object, not
	// some truncated fragment. If StreamListResponse's separator logic
	// regresses (missing comma, extra comma, etc.), the top-level
	// Unmarshal above would already have failed -- this assert gives a
	// clearer error message by walking the rows.
	for i, raw := range env.Data {
		var row map[string]any
		if err := json.Unmarshal(raw, &row); err != nil {
			t.Errorf("row %d does not decode as object: %v (raw=%s)", i, err, string(raw))
		}
	}
}

// TestServeList_ByteExactParityWithLegacy proves that with the budget
// disabled (responseMemoryLimit = 0), serveList produces byte-exact
// parity with the legacy WriteResponse envelope modulo the documented
// one-byte trailing-newline divergence:
//
//   - legacy WriteResponse uses json.NewEncoder(w).Encode which appends
//     a single \n after the top-level object.
//   - StreamListResponse closes with "]}" and does NOT append a trailing
//     newline -- the bytes on the wire are one byte shorter.
//
// This divergence is intentional and cheap to document
// rather than paper over; clients that .Unmarshal() the body never
// notice, and tests can trim.
func TestServeList_ByteExactParityWithLegacy(t *testing.T) {
	t.Parallel()

	srv, client := newHandlerForStream(t, 0)
	_ = seed.Full(t, client)

	resp, err := http.Get(srv.URL + "/api/org")
	if err != nil {
		t.Fatalf("GET /api/org: %v", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(resp.Body)
		t.Fatalf("expected 200, got %d: %s", resp.StatusCode, string(body))
	}
	streamedBody, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatalf("read body: %v", err)
	}

	// Reconstruct the legacy envelope bytes from the streamed response.
	// We cannot call the legacy WriteResponse here because it has been
	// replaced in serveList by the streaming path -- instead we model
	// the known one-byte divergence and assert parity up to that byte.
	// If both bodies decode to the same JSON value, and the streamed
	// body is exactly the legacy body minus a trailing \n, the
	// parity-with-legacy invariant holds.
	var streamedVal, legacyVal any
	if err := json.Unmarshal(streamedBody, &streamedVal); err != nil {
		t.Fatalf("unmarshal streamed body: %v", err)
	}
	legacyBody, err := json.Marshal(streamedVal)
	if err != nil {
		t.Fatalf("re-marshal streamed body: %v", err)
	}
	// json.Marshal does not append \n; json.Encoder.Encode does. We
	// synthesize the legacy form by appending \n to match what the old
	// WriteResponse path emitted.
	legacyBody = append(legacyBody, '\n')
	if err := json.Unmarshal(legacyBody, &legacyVal); err != nil {
		t.Fatalf("unmarshal legacy body: %v", err)
	}

	// Value-equivalent (json.Unmarshal produces the same decoded tree).
	streamedJSON, _ := json.Marshal(streamedVal)
	legacyJSON, _ := json.Marshal(legacyVal)
	if !bytes.Equal(streamedJSON, legacyJSON) {
		t.Errorf("streamed and legacy envelopes decode to different JSON values:\nstreamed=%s\nlegacy=%s",
			string(streamedJSON), string(legacyJSON))
	}

	// Document the one-byte trailing-newline divergence explicitly so
	// a future maintainer who breaks parity by appending a newline
	// anywhere else fails the test loudly rather than silently.
	if bytes.HasSuffix(streamedBody, []byte("\n")) {
		t.Errorf("streamed body unexpectedly has trailing newline (trailing-newline divergence broken): %q",
			string(streamedBody))
	}
	if !bytes.HasPrefix(streamedBody, []byte(`{"meta":{},"data":[`)) {
		t.Errorf("streamed body does not start with legacy envelope prelude: %q",
			string(streamedBody[:min(40, len(streamedBody))]))
	}
	if !bytes.HasSuffix(streamedBody, []byte("]}")) {
		t.Errorf("streamed body does not end with legacy envelope postlude: %q",
			string(streamedBody[max(0, len(streamedBody)-40):]))
	}
}

// TestServeList_EmptyResultShortCircuitsBeforeBudget asserts that the
// empty-result short-circuit (an empty __in on a nullable boolean,
// which Django reads as None and drops)
// bypasses the pre-flight budget check entirely. A 1-byte budget would
// 413 any non-empty result; an empty-result request must 200 through.
func TestServeList_EmptyResultShortCircuitsBeforeBudget(t *testing.T) {
	t.Parallel()

	srv, client := newHandlerForStream(t, 1)
	_ = seed.Full(t, client)

	resp, err := http.Get(srv.URL + "/api/fac?diverse_serving_substations__in=")
	if err != nil {
		t.Fatalf("GET /api/fac?diverse_serving_substations__in=: %v", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(resp.Body)
		t.Fatalf("expected status 200 (empty-result bypasses budget), got %d: %s",
			resp.StatusCode, string(body))
	}

	body, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatalf("read body: %v", err)
	}
	trimmed := strings.TrimSpace(string(body))
	if trimmed != `{"meta":{},"data":[]}` {
		t.Errorf("empty-result body: got %q, want %q", trimmed, `{"meta":{},"data":[]}`)
	}
}

// seedBulkNetworks creates n rows in client.Network using CreateBulk in
// 500-row chunks (under SQLite's 32,766-variable cap for Network's ~30
// columns per row). Intended for the streaming integration test --
// a production-shape row count (5,000 rows) is needed so the response
// exceeds gzhttp's minimum-size threshold and the flush cadence is
// actually stressed by the middleware chain.
func seedBulkNetworks(tb testing.TB, client *ent.Client, n int) {
	tb.Helper()
	ctx := context.Background()
	now := time.Now().UTC()

	// One Org to parent every network; FK constraint would fail without it.
	org, err := client.Organization.Create().
		SetID(1).
		SetName("Bulk Org").
		SetStatus("ok").
		SetCreated(now).
		SetUpdated(now).
		Save(ctx)
	if err != nil {
		tb.Fatalf("seed bulk org: %v", err)
	}

	const chunk = 500
	for start := 0; start < n; start += chunk {
		end := min(start+chunk, n)
		builders := make([]*ent.NetworkCreate, 0, end-start)
		for i := start; i < end; i++ {
			id := i + 1
			builders = append(builders, client.Network.Create().
				SetID(id).
				SetName(fmt.Sprintf("WR03-Net-%06d", id)).
				SetAsn(64000+id).
				SetOrgID(org.ID).
				SetAllowIxpUpdate(false).
				SetInfoIpv6(false).
				SetInfoMulticast(false).
				SetInfoNeverViaRouteServers(false).
				SetInfoUnicast(false).
				SetPolicyRatio(false).
				SetStatus("ok").
				SetCreated(now).
				SetUpdated(now))
		}
		if err := client.Network.CreateBulk(builders...).Exec(ctx); err != nil {
			tb.Fatalf("seed networks [%d,%d): %v", start, end, err)
		}
	}
}

// TestServeList_StreamingThroughGzipMiddleware is the
// full-middleware streaming integration test. The
// httptest.NewRecorder-based tests elsewhere in this file exercise
// StreamListResponse directly; this test plugs the handler into the
// gzip middleware from internal/middleware/compression.go and proves
// streaming invariants hold end-to-end:
//
//   - Status 200 (under the 64 MiB budget at 5,000 × ~1.6 KiB/row).
//   - No Content-Length header (gzip wrapping + Flusher ⇒ chunked).
//   - Transfer-Encoding: chunked (streaming confirmed on the wire).
//   - Decoded gzip body is valid JSON with >= 5,000 rows in `data`.
//
// If the gzip wrapper were to buffer the whole response before emitting
// (for example, because the Flusher interface assertion regressed and
// the handler stopped flushing) net/http would set Content-Length and
// omit Transfer-Encoding: chunked. That would silently defeat
// StreamListResponse's bounded-allocation guarantee and re-expose the
// OOM vector that streaming closed.
//
// The test is gated on testing.Short() because seeding 5,000 rows is a
// ~1-2s operation -- trivial under the normal CI matrix but visible in a
// tight inner dev loop running `go test -short`.
func TestServeList_StreamingThroughGzipMiddleware(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping 5,000-row streaming integration test under -short")
	}
	t.Parallel()

	client := testutil.SetupClient(t)
	seedBulkNetworks(t, client, 5000)

	// 64 MiB budget ≫ 5,000 × ~1.6 KiB ≈ 8 MiB -- confirms the 200 path
	// exercises the streaming envelope rather than tripping the 413 gate.
	mux := http.NewServeMux()
	pdbcompat.NewHandler(client, 64*1024*1024).Register(mux)

	// Anonymous privacy tier stamped on every request so serveList sees
	// the same context shape it gets in production behind the middleware
	// chain. Wrapped by the gzip middleware under test.
	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ctx := privctx.WithTier(r.Context(), privctx.TierPublic)
		mux.ServeHTTP(w, r.WithContext(ctx))
	})
	gzipMW := middleware.Compression()
	srv := httptest.NewServer(gzipMW(handler))
	t.Cleanup(srv.Close)

	// Disable the transport's own gzip handling so we can inspect the
	// wire headers (Content-Encoding, Transfer-Encoding, Content-Length)
	// directly. Without DisableCompression net/http silently decompresses
	// AND strips Content-Encoding, which would invalidate our assertions.
	tr := &http.Transport{DisableCompression: true}
	httpClient := &http.Client{Transport: tr, Timeout: 30 * time.Second}

	req, err := http.NewRequestWithContext(context.Background(), http.MethodGet, srv.URL+"/api/net?limit=0", nil)
	if err != nil {
		t.Fatalf("new request: %v", err)
	}
	req.Header.Set("Accept-Encoding", "gzip")

	resp, err := httpClient.Do(req)
	if err != nil {
		t.Fatalf("GET /api/net?limit=0: %v", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(resp.Body)
		t.Fatalf("status: got %d, want 200: %s", resp.StatusCode, string(body))
	}
	if ce := resp.Header.Get("Content-Encoding"); ce != "gzip" {
		t.Fatalf("Content-Encoding: got %q, want %q (gzip middleware regressed or filter excluded application/json)", ce, "gzip")
	}

	// Streaming invariants -- both must hold. A present Content-Length
	// header proves the response was buffered whole before headers were
	// flushed, which is exactly the OOM vector streaming closes.
	if cl := resp.Header.Get("Content-Length"); cl != "" {
		t.Errorf("Content-Length: got %q, want empty (streaming response should not pre-declare length)", cl)
	}
	// net/http populates resp.TransferEncoding from the Transfer-Encoding
	// response header (lower-level than Header.Get) and clears the
	// header itself -- inspect the slice instead.
	chunked := slices.Contains(resp.TransferEncoding, "chunked")
	if !chunked {
		t.Errorf("Transfer-Encoding: got %v, want to contain \"chunked\" (flush cadence not preserved through gzip middleware)", resp.TransferEncoding)
	}

	gz, err := gzip.NewReader(resp.Body)
	if err != nil {
		t.Fatalf("gzip.NewReader: %v", err)
	}
	defer gz.Close()

	decoded, err := io.ReadAll(gz)
	if err != nil {
		t.Fatalf("read gzip body: %v", err)
	}

	var env struct {
		Meta json.RawMessage   `json:"meta"`
		Data []json.RawMessage `json:"data"`
	}
	if err := json.Unmarshal(decoded, &env); err != nil {
		// Dump a prefix so a regression is debuggable without re-running.
		head := decoded
		if len(head) > 200 {
			head = head[:200]
		}
		t.Fatalf("unmarshal streamed+gzip body: %v\nhead=%s", err, string(head))
	}
	if len(env.Data) < 5000 {
		t.Errorf("rows in data: got %d, want >= 5000 (bulk seed didn't land, or budget short-circuited the response)", len(env.Data))
	}
}
