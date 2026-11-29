package pdbcompat

import (
	"encoding/json"
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/dotwaffle/peeringdb-plus/internal/testutil"
	"github.com/dotwaffle/peeringdb-plus/internal/unifold"
)

// testEnvelope is used to decode PeeringDB-style JSON responses.
type testEnvelope struct {
	Meta json.RawMessage `json:"meta"`
	Data json.RawMessage `json:"data"`
}

// testProblemDetail is used to decode RFC 9457 error responses.
type testProblemDetail struct {
	Type     string `json:"type"`
	Title    string `json:"title"`
	Status   int    `json:"status"`
	Detail   string `json:"detail"`
	Instance string `json:"instance"`
}

// decodeTestMetaError decodes an upstream-form /api/ error body and
// returns meta.error. It fails unless the top-level keys are exactly
// wantKeys.
func decodeTestMetaError(t *testing.T, body []byte, wantKeys ...string) string {
	t.Helper()
	var top map[string]json.RawMessage
	if err := json.Unmarshal(body, &top); err != nil {
		t.Fatalf("decode error body: %v; body=%s", err, body)
	}
	if got := slices.Sorted(maps.Keys(top)); !slices.Equal(got, wantKeys) {
		t.Errorf("top-level keys = %v, want %v; body=%s", got, wantKeys, body)
	}
	var meta struct {
		Error *string `json:"error"`
	}
	if err := json.Unmarshal(top["meta"], &meta); err != nil || meta.Error == nil {
		t.Fatalf("meta.error missing (err %v); body=%s", err, body)
	}
	return *meta.Error
}

// setupTestHandler creates a Handler with 3 test networks for use in tests.
// Returns the handler and a ServeMux with routes registered.
func setupTestHandler(t *testing.T) (*Handler, *http.ServeMux) {
	t.Helper()
	client := testutil.SetupClient(t)
	ctx := t.Context()

	now := time.Now().Truncate(time.Second).UTC()
	past := now.Add(-2 * time.Hour)
	future := now.Add(2 * time.Hour)

	// Create 3 networks with different names, ASNs, statuses, and timestamps.
	// name_fold must be populated manually in tests -- the
	// production path populates it inside sync.upsert but direct ent.Create
	// calls skip that step. Filter-layer shadow routing reads
	// <field>_fold for gated columns.
	_, err := client.Network.Create().
		SetName("CloudNet").
		SetNameFold(unifold.Fold("CloudNet")).
		SetAsn(13335).
		SetStatus("ok").
		SetCreated(past).
		SetUpdated(past).
		Save(ctx)
	if err != nil {
		t.Fatalf("create network 1: %v", err)
	}

	_, err = client.Network.Create().
		SetName("EdgeProvider").
		SetNameFold(unifold.Fold("EdgeProvider")).
		SetAsn(64496).
		SetStatus("ok").
		SetCreated(now).
		SetUpdated(now).
		Save(ctx)
	if err != nil {
		t.Fatalf("create network 2: %v", err)
	}

	// Network 3 flipped from status="deleted" to
	// status="ok". A list without ?since filters
	// unconditionally to status=ok, so a seeded deleted row would no
	// longer appear in default list responses -- the pre-existing
	// assertions (3 items, 2 cloud matches, sorted [3,2,1], etc.) all
	// target list-visibility behaviour that is orthogonal to the status
	// field. The dedicated status × since matrix coverage lives in
	// status_matrix_test.go which seeds its own mixed-status fixtures.
	_, err = client.Network.Create().
		SetName("CloudySkies Corp").
		SetNameFold(unifold.Fold("CloudySkies Corp")).
		SetAsn(65000).
		SetStatus("ok").
		SetCreated(future).
		SetUpdated(future).
		Save(ctx)
	if err != nil {
		t.Fatalf("create network 3: %v", err)
	}

	h := NewHandler(client, 0)
	mux := http.NewServeMux()
	h.Register(mux)
	return h, mux
}

// TestErrorResponsesSanitized verifies that the three internal-error
// (500) paths in serveList and serveDetail never echo raw ent/SQL error
// strings into the client-facing problem Detail. Closing the ent client
// forces every downstream query to fail with a driver error; the handler
// must log it server-side but return only a generic Detail. (Audit S1.)
func TestErrorResponsesSanitized(t *testing.T) {
	t.Parallel()

	// internalErrorLeaks lists substrings that would betray ent/SQL
	// driver internals if they reached the wire.
	internalErrorLeaks := []string{"sql:", "ent:", "database is closed", "sqlite", "SQLITE", "syntax error"}

	cases := []struct {
		name   string
		budget int64 // >0 exercises the Count branch; 0 the List branch
		path   string
	}{
		{"count branch", 1 << 30, "/api/net"},
		{"list branch", 0, "/api/net"},
		{"detail branch", 0, "/api/net/1"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			client := testutil.SetupClient(t)
			h := NewHandler(client, tc.budget)
			mux := http.NewServeMux()
			h.Register(mux)
			// Close the DB so every query fails with a driver error.
			if err := client.Close(); err != nil {
				t.Fatalf("close client: %v", err)
			}

			req := httptest.NewRequest(http.MethodGet, tc.path, nil)
			rec := httptest.NewRecorder()
			mux.ServeHTTP(rec, req)

			if rec.Code != http.StatusInternalServerError {
				t.Fatalf("status = %d, want 500; body=%s", rec.Code, rec.Body.String())
			}
			if ct := rec.Header().Get("Content-Type"); ct != "application/json; charset=utf-8" {
				t.Errorf("Content-Type = %q, want application/json; charset=utf-8", ct)
			}
			msg := decodeTestMetaError(t, rec.Body.Bytes(), "meta")
			if msg == "" {
				t.Errorf("meta.error is empty; want a generic operator-safe message")
			}
			for _, leak := range internalErrorLeaks {
				if strings.Contains(msg, leak) {
					t.Errorf("meta.error %q leaks internal substring %q", msg, leak)
				}
			}
		})
	}
}

// TestListEndpoint_InBoolAndTime verifies __in filters bool and time
// fields end-to-end against SQLite, rather than returning 400 (audit PA2).
// Time matching is the load-bearing case: sql.FieldIn binds time.Time via
// ent's converter, so it must match the stored representation exactly.
func TestListEndpoint_InBoolAndTime(t *testing.T) {
	t.Parallel()
	client := testutil.SetupClient(t)
	ctx := t.Context()

	type netSpec struct {
		name    string
		asn     int
		unicast bool
		created int64 // unix epoch
	}
	specs := []netSpec{
		{"InA", 1001, true, 1700000000},
		{"InB", 1002, false, 1700000100},
		{"InC", 1003, true, 1700000200},
	}
	for _, s := range specs {
		_, err := client.Network.Create().
			SetName(s.name).
			SetNameFold(unifold.Fold(s.name)).
			SetAsn(s.asn).
			SetInfoUnicast(s.unicast).
			SetStatus("ok").
			SetCreated(time.Unix(s.created, 0).UTC()).
			SetUpdated(time.Unix(s.created, 0).UTC()).
			Save(ctx)
		if err != nil {
			t.Fatalf("create network %s: %v", s.name, err)
		}
	}

	h := NewHandler(client, 0)
	mux := http.NewServeMux()
	h.Register(mux)

	countData := func(t *testing.T, query string) int {
		t.Helper()
		req := httptest.NewRequest(http.MethodGet, query, nil)
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("%s: status %d, body %s", query, rec.Code, rec.Body.String())
		}
		var env testEnvelope
		if err := json.Unmarshal(rec.Body.Bytes(), &env); err != nil {
			t.Fatalf("%s: decode envelope: %v", query, err)
		}
		var data []json.RawMessage
		if err := json.Unmarshal(env.Data, &data); err != nil {
			t.Fatalf("%s: decode data: %v", query, err)
		}
		return len(data)
	}

	cases := []struct {
		query string
		want  int
	}{
		{"/api/net?info_unicast__in=True", 2},
		{"/api/net?info_unicast__in=0", 1},
		{"/api/net?info_unicast__in=t,False", 3},
		{"/api/net?created__in=1700000000,1700000200", 2},
		{"/api/net?created__in=1700000100", 1},
	}
	for _, c := range cases {
		t.Run(c.query, func(t *testing.T) {
			if got := countData(t, c.query); got != c.want {
				t.Errorf("%s: got %d rows, want %d", c.query, got, c.want)
			}
		})
	}
}

// TestServeDetail_BudgetCheck verifies the detail path is gated by the
// response-memory budget and that the gate is depth-aware (audit P2). A
// net's Depth0 estimate (1600B) and Depth2 estimate (2368B) straddle a
// 2000B budget, so the default depth=2 request 413s while ?depth=0 is
// served. This is also the only path that exercises the depth=2 row-size
// branch (resolving the M4 "dead branch" finding by use).
func TestServeDetail_BudgetCheck(t *testing.T) {
	t.Parallel()
	client := testutil.SetupClient(t)
	ctx := t.Context()
	ts := time.Unix(1700000000, 0)
	n, err := client.Network.Create().
		SetName("BudgetNet").
		SetNameFold(unifold.Fold("BudgetNet")).
		SetAsn(64500).
		SetStatus("ok").
		SetCreated(ts).
		SetUpdated(ts).
		Save(ctx)
	if err != nil {
		t.Fatalf("create network: %v", err)
	}
	id := itoa(n.ID)

	cases := []struct {
		name   string
		budget int64
		query  string
		want   int
	}{
		{"depth2 over budget 413", 2000, "/api/net/" + id, http.StatusRequestEntityTooLarge},
		{"depth0 under budget 200", 2000, "/api/net/" + id + "?depth=0", http.StatusOK},
		{"depth2 large budget 200", 1 << 30, "/api/net/" + id, http.StatusOK},
		{"budget disabled 200", 0, "/api/net/" + id, http.StatusOK},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			h := NewHandler(client, c.budget)
			mux := http.NewServeMux()
			h.Register(mux)
			req := httptest.NewRequest(http.MethodGet, c.query, nil)
			rec := httptest.NewRecorder()
			mux.ServeHTTP(rec, req)
			if rec.Code != c.want {
				t.Errorf("%s: status %d, want %d; body %s", c.query, rec.Code, c.want, rec.Body.String())
			}
			if c.want == http.StatusRequestEntityTooLarge {
				if ct := rec.Header().Get("Content-Type"); ct != "application/json; charset=utf-8" {
					t.Errorf("413 Content-Type = %q, want application/json; charset=utf-8", ct)
				}
			}
		})
	}
}

// TestServeList_SkipPastEnd verifies that a ?skip= past the end of the
// result set returns a 200 with an empty data array, served by the
// budget short-circuit without running the OFFSET query (audit P1). Uses
// a non-zero budget so the count pre-flight (and thus the short-circuit)
// is active.
func TestServeList_SkipPastEnd(t *testing.T) {
	t.Parallel()
	client := testutil.SetupClient(t)
	ctx := t.Context()
	ts := time.Unix(1700000000, 0)
	for i := range 3 {
		name := "Skip" + itoa(i)
		_, err := client.Network.Create().
			SetName(name).
			SetNameFold(unifold.Fold(name)).
			SetAsn(2000 + i).
			SetStatus("ok").
			SetCreated(ts).
			SetUpdated(ts).
			Save(ctx)
		if err != nil {
			t.Fatalf("create network %d: %v", i, err)
		}
	}
	h := NewHandler(client, 1<<30) // budget enabled
	mux := http.NewServeMux()
	h.Register(mux)

	dataLen := func(t *testing.T, query string) (int, string) {
		t.Helper()
		req := httptest.NewRequest(http.MethodGet, query, nil)
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("%s: status %d, body %s", query, rec.Code, rec.Body.String())
		}
		var env testEnvelope
		if err := json.Unmarshal(rec.Body.Bytes(), &env); err != nil {
			t.Fatalf("%s: decode envelope: %v", query, err)
		}
		var data []json.RawMessage
		if err := json.Unmarshal(env.Data, &data); err != nil {
			t.Fatalf("%s: decode data: %v", query, err)
		}
		return len(data), rec.Body.String()
	}

	// skip past the end: empty array, not null.
	if n, body := dataLen(t, "/api/net?skip=100"); n != 0 {
		t.Errorf("skip=100: got %d rows, want 0", n)
	} else if !strings.Contains(body, `"data":[]`) {
		t.Errorf("skip=100: body %q should contain empty data array", body)
	}
	// skip within range: remaining rows still served.
	if n, _ := dataLen(t, "/api/net?skip=1"); n != 2 {
		t.Errorf("skip=1: got %d rows, want 2", n)
	}
	// no skip: all rows.
	if n, _ := dataLen(t, "/api/net"); n != 3 {
		t.Errorf("no skip: got %d rows, want 3", n)
	}
}

// TestListEndpoint_RepeatedParamLastWins verifies that a repeated query
// parameter resolves to the LAST value, matching Django's QueryDict
// (audit PA3). Seeds two networks and asserts ?asn=1001&asn=1002 returns
// only the 1002 row.
func TestListEndpoint_RepeatedParamLastWins(t *testing.T) {
	t.Parallel()
	client := testutil.SetupClient(t)
	ctx := t.Context()
	for _, asn := range []int{1001, 1002} {
		name := "Repeat" + itoa(asn)
		ts := time.Unix(1700000000, 0)
		_, err := client.Network.Create().
			SetName(name).
			SetNameFold(unifold.Fold(name)).
			SetAsn(asn).
			SetStatus("ok").
			SetCreated(ts).
			SetUpdated(ts).
			Save(ctx)
		if err != nil {
			t.Fatalf("create network asn %d: %v", asn, err)
		}
	}
	h := NewHandler(client, 0)
	mux := http.NewServeMux()
	h.Register(mux)

	req := httptest.NewRequest(http.MethodGet, "/api/net?asn=1001&asn=1002", nil)
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("status %d: %s", rec.Code, rec.Body.String())
	}
	var env testEnvelope
	if err := json.Unmarshal(rec.Body.Bytes(), &env); err != nil {
		t.Fatalf("decode envelope: %v", err)
	}
	var data []struct {
		ASN int `json:"asn"`
	}
	if err := json.Unmarshal(env.Data, &data); err != nil {
		t.Fatalf("decode data: %v", err)
	}
	if len(data) != 1 {
		t.Fatalf("got %d rows, want 1 (last value wins)", len(data))
	}
	if data[0].ASN != 1002 {
		t.Errorf("matched asn %d, want 1002 (last repeated value)", data[0].ASN)
	}
}

func TestListEndpoint(t *testing.T) {
	t.Parallel()
	_, mux := setupTestHandler(t)

	req := httptest.NewRequest(http.MethodGet, "/api/net", nil)
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d: %s", rec.Code, rec.Body.String())
	}

	var env testEnvelope
	if err := json.Unmarshal(rec.Body.Bytes(), &env); err != nil {
		t.Fatalf("unmarshal response: %v", err)
	}

	// Data should be a non-empty array.
	var data []json.RawMessage
	if err := json.Unmarshal(env.Data, &data); err != nil {
		t.Fatalf("unmarshal data array: %v", err)
	}
	if len(data) != 3 {
		t.Errorf("expected 3 items, got %d", len(data))
	}
}

// TestParseAPIPath locks the upstream routes of parseAPIPath: no
// trailing slash, and a format suffix that may have one "/" after it
// (2.83.0 rest.py:185-230, :1305; drf format_suffix_patterns).
func TestParseAPIPath(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		rest, typeName, id, format string
		routed                     bool
	}{
		{"", "", "", "", true},
		{".json", "", "", "json", true},
		{".json/", "", "", "json", true},
		{"net", "net", "", "", true},
		{"net.json", "net", "", "json", true},
		{"net.json/", "net", "", "json", true},
		{"net.xml", "net", "", "xml", true},
		{"net/1", "net", "1", "", true},
		{"net/1.json", "net", "1", "json", true},
		{"net/1.json/", "net", "1", "json", true},
		{"net/1.5", "net", "1", "5", true},
		{"foo", "foo", "", "", true},
		{"/", "", "", "", false},
		{"net/", "net", "", "", false},
		{"net//", "net", "", "", false},
		{"net/1/", "net", "1", "", false},
		{"net/1/2", "net", "1/2", "", false},
		{"net/1.json//", "net", "1.json/", "", false},
		{"net/.json", "net", ".json", "", false},
		{"net/1.JSON", "net", "1.JSON", "", false},
		{"net/1.2.json", "net", "1.2.json", "", false},
		{"net.a.b", "net.a.b", "", "", false},
		{"/1", "", "1", "", false},
	} {
		typeName, id, format, routed := parseAPIPath(tc.rest)
		if typeName != tc.typeName || id != tc.id || format != tc.format || routed != tc.routed {
			t.Errorf("parseAPIPath(%q) = (%q, %q, %q, %v), want (%q, %q, %q, %v)",
				tc.rest, typeName, id, format, routed, tc.typeName, tc.id, tc.format, tc.routed)
		}
	}
}

func TestDetailEndpoint(t *testing.T) {
	t.Parallel()
	_, mux := setupTestHandler(t)

	// First get list to find the first ID.
	req := httptest.NewRequest(http.MethodGet, "/api/net", nil)
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)

	var env testEnvelope
	if err := json.Unmarshal(rec.Body.Bytes(), &env); err != nil {
		t.Fatalf("unmarshal list: %v", err)
	}
	var items []map[string]any
	if err := json.Unmarshal(env.Data, &items); err != nil {
		t.Fatalf("unmarshal items: %v", err)
	}
	if len(items) == 0 {
		t.Fatal("no items in list")
	}
	firstID := int(items[0]["id"].(float64))

	// Now fetch detail.
	detReq := httptest.NewRequest(http.MethodGet, "/api/net/"+itoa(firstID), nil)
	detRec := httptest.NewRecorder()
	mux.ServeHTTP(detRec, detReq)

	if detRec.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d: %s", detRec.Code, detRec.Body.String())
	}

	var detEnv testEnvelope
	if err := json.Unmarshal(detRec.Body.Bytes(), &detEnv); err != nil {
		t.Fatalf("unmarshal detail: %v", err)
	}

	// Single object wrapped in array.
	var detData []json.RawMessage
	if err := json.Unmarshal(detEnv.Data, &detData); err != nil {
		t.Fatalf("unmarshal detail data: %v", err)
	}
	if len(detData) != 1 {
		t.Errorf("expected 1 item in detail, got %d", len(detData))
	}
}

func TestDetailNotFound(t *testing.T) {
	t.Parallel()
	_, mux := setupTestHandler(t)

	req := httptest.NewRequest(http.MethodGet, "/api/net/99999", nil)
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)

	if rec.Code != http.StatusNotFound {
		t.Fatalf("expected 404, got %d: %s", rec.Code, rec.Body.String())
	}

	// Errors use the upstream form {"meta": {"error": ...}} with no data
	// key (2.83.0 renderers.py:134-148).
	ct := rec.Header().Get("Content-Type")
	if ct != "application/json; charset=utf-8" {
		t.Errorf("Content-Type = %q, want application/json; charset=utf-8", ct)
	}
	// The Django text with the upstream model name
	// (django/shortcuts.py:90-93).
	if msg := decodeTestMetaError(t, rec.Body.Bytes(), "meta"); msg != "No Network matches the given query." {
		t.Errorf("meta.error = %q, want %q", msg, "No Network matches the given query.")
	}
}

func TestUnknownType(t *testing.T) {
	t.Parallel()
	_, mux := setupTestHandler(t)

	req := httptest.NewRequest(http.MethodGet, "/api/badtype", nil)
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)

	if rec.Code != http.StatusNotFound {
		t.Fatalf("expected 404, got %d: %s", rec.Code, rec.Body.String())
	}

	if msg := decodeTestMetaError(t, rec.Body.Bytes(), "meta"); msg != `unknown type "badtype"` {
		t.Errorf("meta.error = %q, want %q", msg, `unknown type "badtype"`)
	}
}

// TestMethodNotAllowed verifies that every method other than GET and
// HEAD gets a 405 in the /api/ error form, with Allow: GET, HEAD and the
// DRF text, and that GET and HEAD still reach the handler.
func TestMethodNotAllowed(t *testing.T) {
	t.Parallel()
	_, mux := setupTestHandler(t)

	for _, path := range []string{"/api/", "/api/net", "/api/net/1"} {
		for _, method := range []string{http.MethodPost, http.MethodPut, http.MethodDelete} {
			req := httptest.NewRequest(method, path, nil)
			rec := httptest.NewRecorder()
			mux.ServeHTTP(rec, req)

			if rec.Code != http.StatusMethodNotAllowed {
				t.Errorf("%s %s: status %d, want 405; body=%s", method, path, rec.Code, rec.Body.String())
				continue
			}
			if got := rec.Header().Get("Allow"); got != "GET, HEAD, OPTIONS" {
				t.Errorf("%s %s: Allow = %q, want %q", method, path, got, "GET, HEAD, OPTIONS")
			}
			if ct := rec.Header().Get("Content-Type"); ct != "application/json; charset=utf-8" {
				t.Errorf("%s %s: Content-Type = %q, want application/json; charset=utf-8", method, path, ct)
			}
			want := "Method \"" + method + "\" not allowed."
			if msg := decodeTestMetaError(t, rec.Body.Bytes(), "meta"); msg != want {
				t.Errorf("%s %s: meta.error = %q, want %q", method, path, msg, want)
			}
		}
		for _, method := range []string{http.MethodGet, http.MethodHead} {
			req := httptest.NewRequest(method, path, nil)
			rec := httptest.NewRecorder()
			mux.ServeHTTP(rec, req)
			if rec.Code != http.StatusOK {
				t.Errorf("%s %s: status %d, want 200", method, path, rec.Code)
			}
		}
	}
}

// TestWriteError_ProblemOptIn verifies both forms of writeError: the
// upstream meta envelope by default, and RFC 9457 when the Accept header
// names application/problem+json. A 413 keeps ResponseTooLargeType in
// the problem form.
func TestWriteError_ProblemOptIn(t *testing.T) {
	t.Parallel()
	info := BudgetExceeded{MaxRows: 2, BudgetBytes: 100, EstimatedBytes: 500, Count: 10}

	t.Run("budget meta", func(t *testing.T) {
		t.Parallel()
		req := httptest.NewRequest(http.MethodGet, "/api/net", nil)
		rec := httptest.NewRecorder()
		writeBudgetError(rec, req, info)
		if rec.Code != http.StatusRequestEntityTooLarge {
			t.Fatalf("status %d, want 413", rec.Code)
		}
		var body struct {
			Meta struct {
				Error       string `json:"error"`
				MaxRows     int    `json:"max_rows"`
				BudgetBytes int64  `json:"budget_bytes"`
			} `json:"meta"`
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
			t.Fatalf("decode: %v", err)
		}
		if body.Meta.Error != budgetDetail(info) || body.Meta.MaxRows != 2 || body.Meta.BudgetBytes != 100 {
			t.Errorf("meta = %+v, want error %q, max_rows 2, budget_bytes 100", body.Meta, budgetDetail(info))
		}
		if got := rec.Header().Values("Vary"); !slices.Contains(got, "Accept") {
			t.Errorf("Vary = %q, want Accept", got)
		}
		if got := rec.Header().Get("X-Powered-By"); got != poweredByHeader {
			t.Errorf("X-Powered-By = %q, want %q", got, poweredByHeader)
		}
	})

	t.Run("budget problem", func(t *testing.T) {
		t.Parallel()
		req := httptest.NewRequest(http.MethodGet, "/api/net", nil)
		req.Header.Set("Accept", "application/problem+json")
		rec := httptest.NewRecorder()
		writeBudgetError(rec, req, info)
		if ct := rec.Header().Get("Content-Type"); ct != "application/problem+json" {
			t.Errorf("Content-Type = %q, want application/problem+json", ct)
		}
		var p struct {
			Type        string `json:"type"`
			Status      int    `json:"status"`
			BudgetBytes int64  `json:"budget_bytes"`
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &p); err != nil {
			t.Fatalf("decode: %v", err)
		}
		if p.Type != ResponseTooLargeType || p.Status != http.StatusRequestEntityTooLarge || p.BudgetBytes != 100 {
			t.Errorf("problem = %+v, want type %q, status 413, budget_bytes 100", p, ResponseTooLargeType)
		}
	})

	t.Run("plain problem", func(t *testing.T) {
		t.Parallel()
		req := httptest.NewRequest(http.MethodGet, "/api/net?limit=abc", nil)
		req.Header.Set("Accept", "application/problem+json")
		rec := httptest.NewRecorder()
		writeError(rec, req, apiError{Status: http.StatusBadRequest, Detail: "bad", EmptyData: true})
		var p testProblemDetail
		if err := json.Unmarshal(rec.Body.Bytes(), &p); err != nil {
			t.Fatalf("decode: %v", err)
		}
		if p.Type != "about:blank" || p.Status != http.StatusBadRequest || p.Detail != "bad" || p.Instance != "/api/net" {
			t.Errorf("problem = %+v, want about:blank/400/bad//api/net", p)
		}
	})
}

func TestIndex(t *testing.T) {
	t.Parallel()
	_, mux := setupTestHandler(t)

	req := httptest.NewRequest(http.MethodGet, "/api/", nil)
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d: %s", rec.Code, rec.Body.String())
	}

	// Upstream PeeringDB shape: {"data":[{"<type>":"<absolute url>",...}],"meta":{}}.
	var env struct {
		Data []map[string]string `json:"data"`
		Meta map[string]any      `json:"meta"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &env); err != nil {
		t.Fatalf("unmarshal index: %v", err)
	}
	if env.Meta == nil || len(env.Meta) != 0 {
		t.Errorf("meta must be an empty object, got %v", env.Meta)
	}
	if len(env.Data) != 1 {
		t.Fatalf("data must hold exactly one object, got %d", len(env.Data))
	}
	types := env.Data[0]
	// The 13 types and the as_set lookup, as upstream (2.83.0
	// rest.py:1341, :1598).
	if len(types) != 14 {
		t.Errorf("expected 14 keys in index, got %d: %v", len(types), types)
	}
	// The legacy {"<type>":{"list_endpoint":...}} shape must be gone.
	if _, has := types["list_endpoint"]; has {
		t.Error("index must not carry the legacy list_endpoint shape")
	}
	// Each entry is an absolute URL built from the request host, matching
	// upstream's full-URL form (httptest defaults to http://example.com).
	names := slices.Sorted(maps.Keys(Registry))
	names = append(names, "as_set")
	for _, typeName := range names {
		got, ok := types[typeName]
		if !ok {
			t.Errorf("missing type %q in index", typeName)
			continue
		}
		if want := "http://example.com/api/" + typeName; got != want {
			t.Errorf("type %q: got %q, want %q", typeName, got, want)
		}
	}
}

func TestPagination(t *testing.T) {
	t.Parallel()
	_, mux := setupTestHandler(t)

	tests := []struct {
		name      string
		query     string
		wantCount int
	}{
		{"limit 1", "/api/net?limit=1", 1},
		{"limit 2", "/api/net?limit=2", 2},
		{"skip 1", "/api/net?skip=1", 2},
		{"limit 1 skip 1", "/api/net?limit=1&skip=1", 1},
		{"skip all", "/api/net?skip=3", 0},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			req := httptest.NewRequest(http.MethodGet, tt.query, nil)
			rec := httptest.NewRecorder()
			mux.ServeHTTP(rec, req)

			if rec.Code != http.StatusOK {
				t.Fatalf("expected 200, got %d: %s", rec.Code, rec.Body.String())
			}

			var env testEnvelope
			if err := json.Unmarshal(rec.Body.Bytes(), &env); err != nil {
				t.Fatalf("unmarshal: %v", err)
			}
			var data []json.RawMessage
			if err := json.Unmarshal(env.Data, &data); err != nil {
				t.Fatalf("unmarshal data: %v", err)
			}
			if len(data) != tt.wantCount {
				t.Errorf("expected %d items, got %d", tt.wantCount, len(data))
			}
		})
	}
}

func TestSinceFilter(t *testing.T) {
	t.Parallel()
	_, mux := setupTestHandler(t)

	// Use a timestamp between the first and second network's updated time.
	// The first network was created 2 hours ago, so "since" 1 hour ago should
	// exclude it and return 2 networks.
	sinceTS := time.Now().Add(-1 * time.Hour).Unix()

	req := httptest.NewRequest(http.MethodGet, "/api/net?since="+itoa(int(sinceTS)), nil)
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d: %s", rec.Code, rec.Body.String())
	}

	var env testEnvelope
	if err := json.Unmarshal(rec.Body.Bytes(), &env); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	var data []json.RawMessage
	if err := json.Unmarshal(env.Data, &data); err != nil {
		t.Fatalf("unmarshal data: %v", err)
	}
	// Should return 2 networks (now and future, but not past).
	if len(data) != 2 {
		t.Errorf("expected 2 items after since filter, got %d", len(data))
	}
}

func TestQueryFilterContains(t *testing.T) {
	t.Parallel()
	_, mux := setupTestHandler(t)

	// name__contains=cloud should match CloudNet and CloudySkies Corp (case-insensitive).
	req := httptest.NewRequest(http.MethodGet, "/api/net?name__contains=cloud", nil)
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d: %s", rec.Code, rec.Body.String())
	}

	var env testEnvelope
	if err := json.Unmarshal(rec.Body.Bytes(), &env); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	var data []json.RawMessage
	if err := json.Unmarshal(env.Data, &data); err != nil {
		t.Fatalf("unmarshal data: %v", err)
	}
	if len(data) != 2 {
		t.Errorf("expected 2 items matching cloud, got %d", len(data))
	}
}

func TestExactFilter(t *testing.T) {
	t.Parallel()
	_, mux := setupTestHandler(t)

	// Exact match on an int field (asn). The ?status= filter and its
	// AND with the status × since matrix are covered in
	// status_matrix_test.go and parity/status_test.go.
	req := httptest.NewRequest(http.MethodGet, "/api/net?asn=13335", nil)
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d: %s", rec.Code, rec.Body.String())
	}

	var env testEnvelope
	if err := json.Unmarshal(rec.Body.Bytes(), &env); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	var data []json.RawMessage
	if err := json.Unmarshal(env.Data, &data); err != nil {
		t.Fatalf("unmarshal data: %v", err)
	}
	if len(data) != 1 {
		t.Errorf("expected 1 item with asn=13335, got %d", len(data))
	}
}

func TestResponseHeaders(t *testing.T) {
	t.Parallel()
	_, mux := setupTestHandler(t)

	req := httptest.NewRequest(http.MethodGet, "/api/net", nil)
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)

	if ct := rec.Header().Get("Content-Type"); ct != "application/json; charset=utf-8" {
		t.Errorf("Content-Type = %q, want application/json; charset=utf-8", ct)
	}
	if pb := rec.Header().Get("X-Powered-By"); pb == "" {
		t.Error("missing X-Powered-By header")
	}
}

// TestResultsSortedByDefaultOrder asserts the default-ordering
// contract: a pdbcompat list without ?since returns rows in id order,
// ascending (upstream 2.83.0 rest.py:747-748 adds no ORDER BY, so MySQL
// serves primary-key order). setupTestHandler seeds ids 1, 2 and 3.
// The parity tests in parity/ordering_test.go seed updated values in
// the reverse order of the ids, so they also prove that updated is not
// a sort key.
func TestResultsSortedByDefaultOrder(t *testing.T) {
	t.Parallel()
	_, mux := setupTestHandler(t)

	req := httptest.NewRequest(http.MethodGet, "/api/net", nil)
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)

	var env testEnvelope
	if err := json.Unmarshal(rec.Body.Bytes(), &env); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	var items []map[string]any
	if err := json.Unmarshal(env.Data, &items); err != nil {
		t.Fatalf("unmarshal items: %v", err)
	}

	ids := make([]int, len(items))
	for i, item := range items {
		ids[i] = int(item["id"].(float64))
	}

	want := []int{1, 2, 3}
	if !slices.Equal(ids, want) {
		t.Errorf("default-order results: got %v, want %v", ids, want)
	}
}

// TestServeList_UniqueQueryEmptyExits checks that the unique-query 404
// fires on each exit that serves an empty list: the empty-__in
// short-circuit, the budget COUNT(*) of 0, and an empty List result.
// HEAD gets the same status as GET. The parity suite
// (parity/status_test.go) holds the upstream citations.
func TestServeList_UniqueQueryEmptyExits(t *testing.T) {
	t.Parallel()
	client := testutil.SetupClient(t)
	for _, budget := range []int64{0, 1 << 30} {
		mux := http.NewServeMux()
		NewHandler(client, budget).Register(mux)
		for _, tc := range []struct {
			method string
			path   string
			want   int
		}{
			{http.MethodGet, "/api/fac?id=1&diverse_serving_substations__in=", http.StatusNotFound},
			{http.MethodGet, "/api/net?id=1", http.StatusNotFound},
			{http.MethodGet, "/api/net?asn=1", http.StatusNotFound},
			{http.MethodHead, "/api/net?id=1", http.StatusNotFound},
			{http.MethodGet, "/api/fac?asn=1", http.StatusOK},
			{http.MethodGet, "/api/net?name__in=", http.StatusOK},
		} {
			req := httptest.NewRequest(tc.method, tc.path, nil)
			rec := httptest.NewRecorder()
			mux.ServeHTTP(rec, req)
			if rec.Code != tc.want {
				t.Errorf("budget=%d %s %s: status = %d, want %d; body=%s",
					budget, tc.method, tc.path, rec.Code, tc.want, rec.Body.String())
			}
		}
	}
}

// TestServeList_FilterErrorBeatsEmptyIn checks that a filter error wins
// over an empty __in at the handler: upstream runs prepare_query before
// its filter loop (2.83.0 rest.py:488-500), so the request is 400 in
// every key order. url.Values ranges in random order, so the request
// runs 50 times.
func TestServeList_FilterErrorBeatsEmptyIn(t *testing.T) {
	t.Parallel()
	client := testutil.SetupClient(t)
	mux := http.NewServeMux()
	NewHandler(client, 0).Register(mux)
	const path = "/api/fac?all_net=x&id__in="
	for i := range 50 {
		req := httptest.NewRequest(http.MethodGet, path, nil)
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, req)
		if rec.Code != http.StatusBadRequest {
			t.Fatalf("iteration %d: GET %s: status = %d, want 400; body=%s",
				i, path, rec.Code, rec.Body.String())
		}
		if msg := decodeTestMetaError(t, rec.Body.Bytes(), "meta"); !strings.Contains(msg, "all_net") {
			t.Fatalf("iteration %d: meta.error = %q, want the all_net error", i, msg)
		}
	}
}

func TestSearch(t *testing.T) {
	t.Parallel()
	_, mux := setupTestHandler(t)

	// ?q=cloud on /api/net should match CloudNet and CloudySkies Corp
	// (case-insensitive search across name, aka, name_long, irr_as_set).
	req := httptest.NewRequest(http.MethodGet, "/api/net?q=cloud", nil)
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d: %s", rec.Code, rec.Body.String())
	}

	var env testEnvelope
	if err := json.Unmarshal(rec.Body.Bytes(), &env); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	var data []json.RawMessage
	if err := json.Unmarshal(env.Data, &data); err != nil {
		t.Fatalf("unmarshal data: %v", err)
	}
	if len(data) != 2 {
		t.Errorf("expected 2 items matching 'cloud', got %d", len(data))
	}
}

func TestSearchEmpty(t *testing.T) {
	t.Parallel()
	_, mux := setupTestHandler(t)

	// ?q= with empty value returns all results (no filtering).
	req := httptest.NewRequest(http.MethodGet, "/api/net?q=", nil)
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d: %s", rec.Code, rec.Body.String())
	}

	var env testEnvelope
	if err := json.Unmarshal(rec.Body.Bytes(), &env); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	var data []json.RawMessage
	if err := json.Unmarshal(env.Data, &data); err != nil {
		t.Fatalf("unmarshal data: %v", err)
	}
	if len(data) != 3 {
		t.Errorf("expected 3 items (all), got %d", len(data))
	}
}

func TestSearchFacility(t *testing.T) {
	t.Parallel()
	client := testutil.SetupClient(t)
	ctx := t.Context()
	now := time.Now().Truncate(time.Second).UTC()

	// Create facilities with different names.
	for _, name := range []string{"Equinix NY5", "CoreSite LA1", "Equinix DA1"} {
		_, err := client.Facility.Create().
			SetName(name).
			SetCreated(now).
			SetUpdated(now).
			SetStatus("ok").
			Save(ctx)
		if err != nil {
			t.Fatalf("create facility %q: %v", name, err)
		}
	}

	h := NewHandler(client, 0)
	mux := http.NewServeMux()
	h.Register(mux)

	req := httptest.NewRequest(http.MethodGet, "/api/fac?q=equinix", nil)
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d: %s", rec.Code, rec.Body.String())
	}

	var env testEnvelope
	if err := json.Unmarshal(rec.Body.Bytes(), &env); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	var data []json.RawMessage
	if err := json.Unmarshal(env.Data, &data); err != nil {
		t.Fatalf("unmarshal data: %v", err)
	}
	if len(data) != 2 {
		t.Errorf("expected 2 facilities matching 'equinix', got %d", len(data))
	}
}

func TestFieldProjection(t *testing.T) {
	t.Parallel()
	_, mux := setupTestHandler(t)

	// ?fields=id,name on /api/net returns objects with only those fields.
	req := httptest.NewRequest(http.MethodGet, "/api/net?fields=id,name", nil)
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d: %s", rec.Code, rec.Body.String())
	}

	var env testEnvelope
	if err := json.Unmarshal(rec.Body.Bytes(), &env); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	var data []map[string]any
	if err := json.Unmarshal(env.Data, &data); err != nil {
		t.Fatalf("unmarshal data: %v", err)
	}
	if len(data) == 0 {
		t.Fatal("expected at least 1 item")
	}

	for _, obj := range data {
		if _, ok := obj["id"]; !ok {
			t.Error("projected object missing 'id'")
		}
		if _, ok := obj["name"]; !ok {
			t.Error("projected object missing 'name'")
		}
		// Should NOT have fields like asn, status, etc.
		if _, ok := obj["asn"]; ok {
			t.Error("projected object should not have 'asn'")
		}
		if _, ok := obj["status"]; ok {
			t.Error("projected object should not have 'status'")
		}
	}
}

func TestFieldProjectionUnknown(t *testing.T) {
	t.Parallel()
	_, mux := setupTestHandler(t)

	// ?fields=id,name,bogus: unknown field 'bogus' is silently ignored.
	req := httptest.NewRequest(http.MethodGet, "/api/net?fields=id,name,bogus", nil)
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d: %s", rec.Code, rec.Body.String())
	}

	var env testEnvelope
	if err := json.Unmarshal(rec.Body.Bytes(), &env); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	var data []map[string]any
	if err := json.Unmarshal(env.Data, &data); err != nil {
		t.Fatalf("unmarshal data: %v", err)
	}
	if len(data) == 0 {
		t.Fatal("expected at least 1 item")
	}

	obj := data[0]
	if _, ok := obj["id"]; !ok {
		t.Error("projected object missing 'id'")
	}
	if _, ok := obj["name"]; !ok {
		t.Error("projected object missing 'name'")
	}
	if _, ok := obj["bogus"]; ok {
		t.Error("projected object should not have 'bogus'")
	}
}

func TestFieldProjectionWithDepth(t *testing.T) {
	t.Parallel()
	_, mux := setupDepthTestData(t)

	// Get list to find an org ID.
	req := httptest.NewRequest(http.MethodGet, "/api/org?limit=1", nil)
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	var env testEnvelope
	_ = json.Unmarshal(rec.Body.Bytes(), &env)
	var items []map[string]any
	_ = json.Unmarshal(env.Data, &items)
	orgID := int(items[0]["id"].(float64))

	// Detail with depth=2 and fields=id,name,net_set keeps the named
	// keys only, and the named _set is unaffected.
	detReq := httptest.NewRequest(http.MethodGet,
		"/api/org/"+itoa(orgID)+"?depth=2&fields=id,name,net_set", nil)
	detRec := httptest.NewRecorder()
	mux.ServeHTTP(detRec, detReq)

	if detRec.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d: %s", detRec.Code, detRec.Body.String())
	}

	var detEnv testEnvelope
	_ = json.Unmarshal(detRec.Body.Bytes(), &detEnv)
	var detItems []map[string]any
	_ = json.Unmarshal(detEnv.Data, &detItems)
	if len(detItems) != 1 {
		t.Fatalf("expected 1 item, got %d", len(detItems))
	}

	obj := detItems[0]
	// id and name should be present.
	if _, ok := obj["id"]; !ok {
		t.Error("projected detail missing 'id'")
	}
	if _, ok := obj["name"]; !ok {
		t.Error("projected detail missing 'name'")
	}
	if _, ok := obj["net_set"]; !ok {
		t.Error("projected detail missing 'net_set'")
	}
	// A set that fields does not name is removed.
	if _, ok := obj["fac_set"]; ok {
		t.Error("projected detail has 'fac_set', which fields does not name")
	}
}

// itoa is a test helper to convert int to string without importing strconv.
func itoa(n int) string {
	if n == 0 {
		return "0"
	}
	result := ""
	neg := false
	if n < 0 {
		neg = true
		n = -n
	}
	for n > 0 {
		result = string(rune('0'+n%10)) + result
		n /= 10
	}
	if neg {
		result = "-" + result
	}
	return result
}

func TestSearchNetworkByASN(t *testing.T) {
	t.Parallel()
	_, mux := setupTestHandler(t)

	// Seed has CloudNet=13335, EdgeProvider=64496, CloudySkies=65000.
	// Text fields contain no digits, so these queries exercise the asn=?
	// equality branch exclusively.
	cases := []struct {
		name    string
		query   string
		wantIDs []int64 // expected ASN values in response
	}{
		{"digits only finds AS13335", "13335", []int64{13335}},
		{"AS prefix finds AS13335", "AS13335", []int64{13335}},
		{"as prefix finds AS13335", "as13335", []int64{13335}},
		{"AS prefix finds AS64496", "AS64496", []int64{64496}},
		{"prefix-of-asn does not match", "1333", nil},
		{"unknown ASN", "AS1", nil},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodGet, "/api/net?q="+tc.query, nil)
			rec := httptest.NewRecorder()
			mux.ServeHTTP(rec, req)
			if rec.Code != http.StatusOK {
				t.Fatalf("expected 200, got %d: %s", rec.Code, rec.Body.String())
			}
			var env testEnvelope
			if err := json.Unmarshal(rec.Body.Bytes(), &env); err != nil {
				t.Fatalf("unmarshal: %v", err)
			}
			var objs []map[string]any
			if err := json.Unmarshal(env.Data, &objs); err != nil {
				t.Fatalf("unmarshal data: %v", err)
			}
			if len(objs) != len(tc.wantIDs) {
				t.Fatalf("q=%q: expected %d hits, got %d (body=%s)",
					tc.query, len(tc.wantIDs), len(objs), rec.Body.String())
			}
			got := make([]int64, 0, len(objs))
			for _, o := range objs {
				asn, ok := o["asn"].(float64)
				if !ok {
					t.Fatalf("q=%q: missing asn field in %+v", tc.query, o)
				}
				got = append(got, int64(asn))
			}
			slices.Sort(got)
			slices.Sort(tc.wantIDs)
			for i := range got {
				if got[i] != tc.wantIDs[i] {
					t.Errorf("q=%q: ASN[%d] = %d, want %d", tc.query, i, got[i], tc.wantIDs[i])
				}
			}
		})
	}
}

// TestTraversal_StatusMatrix_Preserved guards the status matrix
// under the traversal parser. seed.Full seeds org 8001 (TestOrg1)
// with 3 networks: id=8001 (ok), id=8002 (ok), id=8003 (status=deleted).
// GET /api/net?org__name=TestOrg1 MUST return 8001 and 8002 and NOT 8003
// because a list without ?since unconditionally filters to status=ok
// regardless of any traversal predicate in play.
func TestTraversal_StatusMatrix_Preserved(t *testing.T) {
	t.Parallel()
	mux := setupTraversalHandler(t)

	req := httptest.NewRequest(http.MethodGet, "/api/net?org__name=TestOrg1", nil)
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200: %s", rec.Code, rec.Body.String())
	}
	ids := extractIDs(t, rec.Body.Bytes())
	want := []int{8001, 8002}
	if !equalIntSets(ids, want) {
		t.Errorf("got IDs %v, want %v (DeletedNet id=8003 must be filtered by the status matrix; response: %s)",
			ids, want, rec.Body.String())
	}
	// Defensive: explicitly assert 8003 is absent.
	if slices.Contains(ids, 8003) {
		t.Errorf("DeletedNet (id=8003, status=deleted) leaked into response -- status matrix regression")
	}
}

// TestTraversal_FoldRouting_Preserved guards shadow-column routing under
// the traversal parser. seed.Full includes net 8002 "Zürich GmbH"
// with name_fold="zurich gmbh" and net 8001 "TestNet1-Zurich" with
// name_fold="testnet1-zurich". Both rows match a diacritic-free
// name__contains=zurich query when routed through the _fold shadow
// column; regression would cause one or both to be missing.
func TestTraversal_FoldRouting_Preserved(t *testing.T) {
	t.Parallel()
	mux := setupTraversalHandler(t)

	req := httptest.NewRequest(http.MethodGet, "/api/net?name__contains=zurich", nil)
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200: %s", rec.Code, rec.Body.String())
	}
	ids := extractIDs(t, rec.Body.Bytes())
	if !slices.Contains(ids, 8002) {
		t.Errorf("id=8002 (Zürich GmbH) missing from name__contains=zurich response -- _fold routing regression. got=%v",
			ids)
	}
}

// TestTraversal_EmptyIn_LikeUpstream locks the empty __in value on a
// local and a traversal key. Upstream splits the value with
// str.split(","), so an empty value is one empty item (2.83.0
// rest.py:664-666): an integer field cannot convert it (400), and a
// string field matches the empty string. Only a nullable boolean field,
// where Django reads the empty item as None and In drops it, gives the
// empty result that short-circuits the handler with no SQL.
func TestTraversal_EmptyIn_LikeUpstream(t *testing.T) {
	t.Parallel()
	mux := setupTraversalHandler(t)

	for _, tc := range []struct {
		path string
		want int
	}{
		{"/api/net?asn__in=", http.StatusBadRequest},
		{"/api/net?org__id__in=", http.StatusBadRequest},
		// Matches the empty string; the seed has no fold values, so
		// the status is what counts here.
		{"/api/net?org__name__in=", http.StatusOK},
		{"/api/fac?diverse_serving_substations__in=", http.StatusOK},
	} {
		req := httptest.NewRequest(http.MethodGet, tc.path, nil)
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, req)
		if rec.Code != tc.want {
			t.Errorf("%s: status = %d, want %d: %s", tc.path, rec.Code, tc.want, rec.Body.String())
			continue
		}
		if rec.Code == http.StatusOK && !strings.Contains(tc.path, "name") {
			if ids := extractIDs(t, rec.Body.Bytes()); len(ids) != 0 {
				t.Errorf("%s: got ids %v, want none", tc.path, ids)
			}
		}
	}
}
