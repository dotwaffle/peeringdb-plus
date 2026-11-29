package middleware_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/dotwaffle/peeringdb-plus/internal/middleware"
	"github.com/dotwaffle/peeringdb-plus/internal/privctx"
)

// weakETagRE is the canonical regex for a W/"<32 hex chars>" weak ETag
// produced by computeETag. Hoisted to package scope so every test compiles
// it once.
var weakETagRE = regexp.MustCompile(`^W/"[0-9a-f]{32}"$`)

func TestCaching(t *testing.T) {
	t.Parallel()

	const fixedVersion = "0000000000000001/00000000000000aa"
	syncInterval := time.Hour

	// Precompute the ETag for fixedVersion so tests can reference it.
	probeState := middleware.NewCachingState(syncInterval)
	probeState.SetVersion(fixedVersion)
	probeMW := probeState.Middleware()
	probe := httptest.NewRequest(http.MethodGet, "/api/net", nil)
	probeRec := httptest.NewRecorder()
	probeMW(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
	})).ServeHTTP(probeRec, probe)
	currentETag := probeRec.Header().Get("ETag")

	tests := []struct {
		name          string
		method        string
		callSet       bool // if false, do NOT call SetVersion (pre-sync state)
		version       string
		ifNoneMatch   string
		wantStatus    int
		wantCacheCtrl string
		wantETag      bool
		wantETagValue string
		wantCalled    bool
		wantEmptyBody bool
	}{
		{
			name:          "GET with a version sets Cache-Control and ETag",
			method:        http.MethodGet,
			callSet:       true,
			version:       fixedVersion,
			wantStatus:    http.StatusOK,
			wantCacheCtrl: "public, max-age=3720",
			wantETag:      true,
			wantCalled:    true,
		},
		{
			name:          "HEAD with a version sets Cache-Control and ETag",
			method:        http.MethodHead,
			callSet:       true,
			version:       fixedVersion,
			wantStatus:    http.StatusOK,
			wantCacheCtrl: "public, max-age=3720",
			wantETag:      true,
			wantCalled:    true,
		},
		{
			name:       "POST request has no caching headers",
			method:     http.MethodPost,
			callSet:    true,
			version:    fixedVersion,
			wantStatus: http.StatusOK,
			wantCalled: true,
		},
		{
			name:       "GET before first SetVersion has no caching headers",
			method:     http.MethodGet,
			callSet:    false,
			wantStatus: http.StatusOK,
			wantCalled: true,
		},
		{
			name:          "GET with matching If-None-Match returns 304",
			method:        http.MethodGet,
			callSet:       true,
			version:       fixedVersion,
			ifNoneMatch:   currentETag,
			wantStatus:    http.StatusNotModified,
			wantETag:      true,
			wantETagValue: currentETag,
			wantCalled:    false,
			wantEmptyBody: true,
		},
		{
			name:          "GET with If-None-Match wildcard returns 304",
			method:        http.MethodGet,
			callSet:       true,
			version:       fixedVersion,
			ifNoneMatch:   "*",
			wantStatus:    http.StatusNotModified,
			wantETag:      true,
			wantCalled:    false,
			wantEmptyBody: true,
		},
		{
			// RFC 9110 §13.1.2: If-None-Match is a comma-separated list;
			// a 304 is due when ANY member matches.
			name:          "GET with matching tag in a comma-separated list returns 304",
			method:        http.MethodGet,
			callSet:       true,
			version:       fixedVersion,
			ifNoneMatch:   `W/"0000000000000000000000000000dead", ` + currentETag + `, W/"0000000000000000000000000000beef"`,
			wantStatus:    http.StatusNotModified,
			wantETag:      true,
			wantETagValue: currentETag,
			wantCalled:    false,
			wantEmptyBody: true,
		},
		{
			name:          "GET with no matching tag in a comma-separated list returns normal response",
			method:        http.MethodGet,
			callSet:       true,
			version:       fixedVersion,
			ifNoneMatch:   `W/"0000000000000000000000000000dead", W/"0000000000000000000000000000beef"`,
			wantStatus:    http.StatusOK,
			wantCacheCtrl: "public, max-age=3720",
			wantETag:      true,
			wantCalled:    true,
		},
		{
			name:          "GET with non-matching If-None-Match returns normal response",
			method:        http.MethodGet,
			callSet:       true,
			version:       fixedVersion,
			ifNoneMatch:   `W/"0000000000000000000000000000dead"`,
			wantStatus:    http.StatusOK,
			wantCacheCtrl: "public, max-age=3720",
			wantETag:      true,
			wantCalled:    true,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			called := false
			inner := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				called = true
				w.WriteHeader(http.StatusOK)
			})

			state := middleware.NewCachingState(syncInterval)
			if tc.callSet {
				state.SetVersion(tc.version)
			}
			handler := state.Middleware()(inner)

			req := httptest.NewRequest(tc.method, "/api/net", nil)
			if tc.ifNoneMatch != "" {
				req.Header.Set("If-None-Match", tc.ifNoneMatch)
			}
			rec := httptest.NewRecorder()

			handler.ServeHTTP(rec, req)

			if rec.Code != tc.wantStatus {
				t.Errorf("status = %d, want %d", rec.Code, tc.wantStatus)
			}
			if called != tc.wantCalled {
				t.Errorf("inner handler called = %v, want %v", called, tc.wantCalled)
			}
			if tc.wantCacheCtrl != "" {
				got := rec.Header().Get("Cache-Control")
				if got != tc.wantCacheCtrl {
					t.Errorf("Cache-Control = %q, want %q", got, tc.wantCacheCtrl)
				}
			} else if tc.method == http.MethodPost || !tc.callSet {
				got := rec.Header().Get("Cache-Control")
				if got != "" {
					t.Errorf("Cache-Control = %q, want empty for %s / pre-sync", got, tc.method)
				}
			}
			if tc.wantETag {
				got := rec.Header().Get("ETag")
				if got == "" {
					t.Error("ETag header missing, want non-empty")
				}
				if tc.wantETagValue != "" && got != tc.wantETagValue {
					t.Errorf("ETag = %q, want %q", got, tc.wantETagValue)
				}
			}
			if tc.wantEmptyBody {
				if rec.Body.Len() != 0 {
					t.Errorf("body length = %d, want 0 for 304", rec.Body.Len())
				}
			}
		})
	}
}

func TestCachingETagFormat(t *testing.T) {
	t.Parallel()

	state := middleware.NewCachingState(time.Hour)
	state.SetVersion("v1")

	inner := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
	})

	req := httptest.NewRequest(http.MethodGet, "/", nil)
	rec := httptest.NewRecorder()
	state.Middleware()(inner).ServeHTTP(rec, req)

	etag := rec.Header().Get("ETag")
	if !weakETagRE.MatchString(etag) {
		t.Errorf("ETag = %q, want format W/\"<32 hex chars>\"", etag)
	}
}

// TestCaching_TierControlsSharedCacheability verifies that the
// Cache-Control directive is chosen from the request's privacy tier
// (audit S3): a Users-tier deployment serves private-audience data and
// must emit "private" so shared/CDN caches do not store it, while the
// default public tier (and an unstamped, fail-closed context) emits
// "public".
func TestCaching_TierControlsSharedCacheability(t *testing.T) {
	t.Parallel()

	inner := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
	})
	state := middleware.NewCachingState(time.Hour)
	state.SetVersion("v1")
	mw := state.Middleware()(inner)

	cases := []struct {
		name      string
		tier      privctx.Tier
		unstamped bool
		wantPfx   string
	}{
		{"public tier is shared-cacheable", privctx.TierPublic, false, "public, max-age="},
		{"users tier is private", privctx.TierUsers, false, "private, max-age="},
		{"unstamped fails closed to public", privctx.TierPublic, true, "public, max-age="},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			ctx := context.Background()
			if !c.unstamped {
				ctx = privctx.WithTier(ctx, c.tier)
			}
			req := httptest.NewRequest(http.MethodGet, "/", nil).WithContext(ctx)
			rec := httptest.NewRecorder()
			mw.ServeHTTP(rec, req)
			if got := rec.Header().Get("Cache-Control"); !strings.HasPrefix(got, c.wantPfx) {
				t.Errorf("Cache-Control = %q, want prefix %q", got, c.wantPfx)
			}
		})
	}
}

func TestCachingETagChangesWithVersion(t *testing.T) {
	t.Parallel()

	inner := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
	})

	// Single CachingState across the two SetVersion calls validates
	// that the atomic swap surfaces the new value on the next GET.
	state := middleware.NewCachingState(time.Hour)
	mw := state.Middleware()(inner)

	state.SetVersion("v1")
	req1 := httptest.NewRequest(http.MethodGet, "/", nil)
	rec1 := httptest.NewRecorder()
	mw.ServeHTTP(rec1, req1)

	state.SetVersion("v2")
	req2 := httptest.NewRequest(http.MethodGet, "/", nil)
	rec2 := httptest.NewRecorder()
	mw.ServeHTTP(rec2, req2)

	etag1 := rec1.Header().Get("ETag")
	etag2 := rec2.Header().Get("ETag")

	if etag1 == etag2 {
		t.Errorf("ETags should differ for different versions, both = %q", etag1)
	}
}

// TestCaching_ETagAtomicSwap proves that calling SetVersion with a new
// version between two GETs changes the ETag returned to subsequent requests.
// This is the core contract: one SetVersion call -> next Load observes
// the new value. Regression-locks the atomic.Pointer swap semantics.
func TestCaching_ETagAtomicSwap(t *testing.T) {
	t.Parallel()

	state := middleware.NewCachingState(time.Hour)
	mw := state.Middleware()(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))

	state.SetVersion("v1")
	recA := httptest.NewRecorder()
	mw.ServeHTTP(recA, httptest.NewRequest(http.MethodGet, "/api/net", nil))
	etagA := recA.Header().Get("ETag")

	state.SetVersion("v2")
	recB := httptest.NewRecorder()
	mw.ServeHTTP(recB, httptest.NewRequest(http.MethodGet, "/api/net", nil))
	etagB := recB.Header().Get("ETag")

	if !weakETagRE.MatchString(etagA) {
		t.Errorf("etagA = %q, want weak ETag format", etagA)
	}
	if !weakETagRE.MatchString(etagB) {
		t.Errorf("etagB = %q, want weak ETag format", etagB)
	}
	if etagA == etagB {
		t.Errorf("ETag did not swap after SetVersion: A=%q B=%q", etagA, etagB)
	}
}

// TestCaching_ETagStableBetweenSyncs proves that 100 consecutive GETs between
// SetVersion calls return byte-identical ETag headers. This is the cheap proxy
// for "no per-request recomputation" -- if computeETag were still being called
// on every GET, the ETag value would still be identical (same version input),
// but the runtime cost wouldn't. The byte-identity assertion is necessary but
// not sufficient; the stronger regression lock is the acceptance criterion
// that awk-slices the Middleware body and asserts zero sha256/computeETag
// references.
func TestCaching_ETagStableBetweenSyncs(t *testing.T) {
	t.Parallel()

	state := middleware.NewCachingState(time.Hour)
	state.SetVersion("v1")
	mw := state.Middleware()(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))

	var first string
	const iterations = 100
	for i := range iterations {
		rec := httptest.NewRecorder()
		mw.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/net", nil))
		got := rec.Header().Get("ETag")
		if i == 0 {
			first = got
			if !weakETagRE.MatchString(first) {
				t.Fatalf("iter 0: ETag = %q, want weak ETag format", first)
			}
			continue
		}
		if got != first {
			t.Errorf("iter %d: ETag = %q, want %q (stable between syncs)", i, got, first)
		}
	}
}

// TestCaching_IfNoneMatch304 is a dedicated regression lock for the 304 Not
// Modified contract under the new atomic API. Mirrors the subtest inside
// TestCaching but stands alone so a future refactor that accidentally breaks
// the conditional path fails loudly with a named test.
func TestCaching_IfNoneMatch304(t *testing.T) {
	t.Parallel()

	state := middleware.NewCachingState(time.Hour)
	state.SetVersion("v1")

	var innerCalled atomic.Bool
	mw := state.Middleware()(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		innerCalled.Store(true)
		w.WriteHeader(http.StatusOK)
	}))

	// First GET captures the current ETag.
	rec1 := httptest.NewRecorder()
	mw.ServeHTTP(rec1, httptest.NewRequest(http.MethodGet, "/api/net", nil))
	etag := rec1.Header().Get("ETag")
	if etag == "" {
		t.Fatal("first GET: ETag header missing")
	}
	if !innerCalled.Load() {
		t.Error("first GET: inner handler should have been called")
	}

	// Reset the inner-call flag, then re-request with If-None-Match: <etag>.
	innerCalled.Store(false)
	req := httptest.NewRequest(http.MethodGet, "/api/net", nil)
	req.Header.Set("If-None-Match", etag)
	rec2 := httptest.NewRecorder()
	mw.ServeHTTP(rec2, req)

	if rec2.Code != http.StatusNotModified {
		t.Errorf("status = %d, want %d", rec2.Code, http.StatusNotModified)
	}
	if rec2.Body.Len() != 0 {
		t.Errorf("body length = %d, want 0 on 304", rec2.Body.Len())
	}
	if innerCalled.Load() {
		t.Error("inner handler called on 304 -- must short-circuit before next.ServeHTTP")
	}
	if got := rec2.Header().Get("ETag"); got != etag {
		t.Errorf("304 ETag = %q, want %q (must still emit header)", got, etag)
	}
}

// TestCaching_Clear locks the Clear contract: after SetVersion then Clear,
// the middleware is back in the pre-sync state. No caching headers are set,
// and even the "*" wildcard reaches the handler, so no client can
// revalidate against a version that may be stale.
func TestCaching_Clear(t *testing.T) {
	t.Parallel()

	state := middleware.NewCachingState(time.Hour)
	var called atomic.Bool
	mw := state.Middleware()(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		called.Store(true)
		w.WriteHeader(http.StatusOK)
	}))

	state.SetVersion("v1")
	rec := httptest.NewRecorder()
	mw.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/net", nil))
	if rec.Header().Get("ETag") == "" {
		t.Fatal("ETag missing after SetVersion")
	}

	state.Clear()
	called.Store(false)
	req := httptest.NewRequest(http.MethodGet, "/api/net", nil)
	req.Header.Set("If-None-Match", "*")
	rec = httptest.NewRecorder()
	mw.ServeHTTP(rec, req)
	if !called.Load() {
		t.Error("inner handler not called after Clear with If-None-Match: *")
	}
	if rec.Code != http.StatusOK {
		t.Errorf("status = %d, want %d", rec.Code, http.StatusOK)
	}
	if got := rec.Header().Get("ETag"); got != "" {
		t.Errorf("ETag = %q after Clear, want none", got)
	}
	if got := rec.Header().Get("Cache-Control"); got != "" {
		t.Errorf("Cache-Control = %q after Clear, want none", got)
	}
}

// TestCaching_ConcurrentReadDuringUpdate runs 8 reader goroutines hammering
// the middleware while a 9th goroutine alternates between two SetVersion
// values in a tight loop. Under -race this catches any future drift that
// removes the atomic.Pointer wrapper. Every observed ETag MUST be one of the
// two known values -- never a torn read, never empty.
//
// The test ends by read count, not by a wall-clock window: each reader
// starts after the writer's first store and makes at least minReads reads
// before the writer stops, so a slow CI box cannot shrink the overlap.
func TestCaching_ConcurrentReadDuringUpdate(t *testing.T) {
	t.Parallel()

	state := middleware.NewCachingState(time.Hour)
	const (
		v1 = "v1"
		v2 = "v2"
	)

	// Pre-compute both expected ETag values via a throwaway state so the
	// test knows the exact strings to compare against. computeETag is
	// unexported; we derive both values the same way the middleware does:
	// one SetVersion call, one probe GET.
	expect := func(v string) string {
		s := middleware.NewCachingState(time.Hour)
		s.SetVersion(v)
		rec := httptest.NewRecorder()
		s.Middleware()(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(http.StatusOK)
		})).ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/", nil))
		return rec.Header().Get("ETag")
	}
	etag1 := expect(v1)
	etag2 := expect(v2)
	if etag1 == etag2 || etag1 == "" || etag2 == "" {
		t.Fatalf("probe etags invalid: etag1=%q etag2=%q", etag1, etag2)
	}

	state.SetVersion(v1)
	mw := state.Middleware()(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))

	const (
		readers  = 8
		minReads = 500
	)
	var (
		wg     sync.WaitGroup
		enough sync.WaitGroup
	)
	stop := make(chan struct{})
	writing := make(chan struct{})

	// Writer goroutine: flips between v1 and v2 as fast as it can.
	// It closes writing after its first store, so every reader starts
	// while the writer is active.
	wg.Go(func() {
		state.SetVersion(v2)
		close(writing)
		flip := false
		for {
			select {
			case <-stop:
				return
			default:
			}
			if flip {
				state.SetVersion(v2)
			} else {
				state.SetVersion(v1)
			}
			flip = !flip
		}
	})

	// Reader goroutines: hammer the middleware and check the observed ETag
	// is always one of the two known values. Each reader releases enough
	// after minReads reads (or on an early exit) and keeps reading until
	// stop, so the readers overlap each other and the writer throughout.
	readErrs := make(chan string, readers)
	enough.Add(readers)
	for range readers {
		wg.Go(func() {
			done := sync.OnceFunc(enough.Done)
			defer done()
			<-writing
			for n := 1; ; n++ {
				select {
				case <-stop:
					return
				default:
				}
				rec := httptest.NewRecorder()
				mw.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/net", nil))
				got := rec.Header().Get("ETag")
				if got != etag1 && got != etag2 {
					select {
					case readErrs <- got:
					default:
					}
					return
				}
				if n == minReads {
					done()
				}
			}
		})
	}

	enough.Wait()
	close(stop)
	wg.Wait()
	close(readErrs)

	for bad := range readErrs {
		t.Errorf("reader observed unexpected ETag = %q (not etag1=%q and not etag2=%q)", bad, etag1, etag2)
	}
}

// TestCaching_SkipPath verifies that paths passed to NewCachingState via the
// variadic skipPaths argument bypass the version-keyed ETag entirely:
// they must receive Cache-Control: no-store, must NOT emit an ETag header,
// must reach the inner handler on every GET, and must NOT short-circuit to
// 304 even when the client sends If-None-Match: *.
//
// The regression this locks in: /ui/about contains wall-clock-relative
// rendering ("N minutes ago") that would freeze at cache-creation time
// under the version-keyed ETag, misleading users for up to a full sync
// interval.
func TestCaching_SkipPath(t *testing.T) {
	t.Parallel()

	state := middleware.NewCachingState(time.Hour, "/ui/about")
	state.SetVersion("v1")

	var called atomic.Bool
	mw := state.Middleware()(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		called.Store(true)
		w.WriteHeader(http.StatusOK)
	}))

	// 1. GET on skipped path: no ETag, Cache-Control: no-store, handler runs.
	called.Store(false)
	rec := httptest.NewRecorder()
	mw.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/ui/about", nil))
	if !called.Load() {
		t.Error("inner handler not called on skipped path")
	}
	if rec.Code != http.StatusOK {
		t.Errorf("status = %d, want 200", rec.Code)
	}
	if got := rec.Header().Get("Cache-Control"); got != "no-store" {
		t.Errorf("Cache-Control = %q, want %q", got, "no-store")
	}
	if got := rec.Header().Get("ETag"); got != "" {
		t.Errorf("ETag = %q, want empty on skipped path", got)
	}

	// 2. Skipped path must NOT 304 even with If-None-Match: * (the wildcard
	//    that matches any ETag). This is the core semantic: the skip list
	//    overrides the 304 short-circuit.
	called.Store(false)
	req := httptest.NewRequest(http.MethodGet, "/ui/about", nil)
	req.Header.Set("If-None-Match", "*")
	rec2 := httptest.NewRecorder()
	mw.ServeHTTP(rec2, req)
	if rec2.Code != http.StatusOK {
		t.Errorf("status with If-None-Match:* = %d, want 200 on skipped path", rec2.Code)
	}
	if !called.Load() {
		t.Error("inner handler not called on skipped path with If-None-Match: *")
	}

	// 3. A non-skipped path on the same middleware still receives the normal
	//    ETag + Cache-Control treatment -- the skip list is path-specific, not
	//    a global kill switch.
	called.Store(false)
	rec3 := httptest.NewRecorder()
	mw.ServeHTTP(rec3, httptest.NewRequest(http.MethodGet, "/ui/asn/13335", nil))
	if got := rec3.Header().Get("ETag"); got == "" {
		t.Error("non-skipped path: ETag header missing, want non-empty")
	}
	if got := rec3.Header().Get("Cache-Control"); got != "public, max-age=3720" {
		t.Errorf("non-skipped path: Cache-Control = %q, want %q", got, "public, max-age=3720")
	}
}

// TestCaching_StaticAssets locks the /static/ prefix and /favicon.ico
// rule: embedded assets change on deploy, not on sync, so the
// middleware leaves their caching headers to the static handler instead
// of sending the version-keyed ETag (which would invalidate every
// stylesheet and script each sync cycle).
func TestCaching_StaticAssets(t *testing.T) {
	t.Parallel()

	state := middleware.NewCachingState(time.Hour)
	state.SetVersion("v1")

	var called atomic.Bool
	mw := state.Middleware()(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		called.Store(true)
		w.WriteHeader(http.StatusOK)
	}))

	for _, path := range []string{"/static/tailwind.css", "/favicon.ico"} {
		called.Store(false)
		rec := httptest.NewRecorder()
		mw.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, path, nil))
		if !called.Load() {
			t.Errorf("%s: inner handler not called", path)
		}
		if got := rec.Header().Get("Cache-Control"); got != "" {
			t.Errorf("%s: Cache-Control = %q, want none from the middleware", path, got)
		}
		if got := rec.Header().Get("ETag"); got != "" {
			t.Errorf("%s: ETag = %q, want none from the middleware", path, got)
		}
	}

	// The version-keyed 304 short-circuit must not apply either.
	called.Store(false)
	req := httptest.NewRequest(http.MethodGet, "/static/ui.js", nil)
	req.Header.Set("If-None-Match", "*")
	rec2 := httptest.NewRecorder()
	mw.ServeHTTP(rec2, req)
	if rec2.Code != http.StatusOK {
		t.Errorf("status with If-None-Match:* = %d, want 200 on static asset", rec2.Code)
	}
	if !called.Load() {
		t.Error("inner handler not called for static asset with If-None-Match: *")
	}
}

func TestCaching_SkillHandlersOwnCaching(t *testing.T) {
	t.Parallel()

	state := middleware.NewCachingState(time.Hour)
	state.SetVersion("v1")

	var called atomic.Bool
	mw := state.Middleware()(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		called.Store(true)
		w.Header().Set("Cache-Control", "public, max-age=600")
		w.Header().Set("ETag", `"skill-etag"`)
		w.WriteHeader(http.StatusOK)
	}))

	req := httptest.NewRequest(http.MethodGet, "/skills/peeringdb-plus.zip", nil)
	req.Header.Set("If-None-Match", "*")
	rec := httptest.NewRecorder()
	mw.ServeHTTP(rec, req)

	if !called.Load() {
		t.Fatal("skill handler was short-circuited by application cache")
	}
	if rec.Code != http.StatusOK {
		t.Errorf("status = %d, want %d", rec.Code, http.StatusOK)
	}
	if got := rec.Header().Get("Cache-Control"); got != "public, max-age=600" {
		t.Errorf("Cache-Control = %q, want handler value", got)
	}
	if got := rec.Header().Get("ETag"); got != `"skill-etag"` {
		t.Errorf("ETag = %q, want handler value", got)
	}
}
