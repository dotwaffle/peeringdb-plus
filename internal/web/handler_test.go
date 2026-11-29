package web

import (
	"bytes"
	"context"
	"database/sql"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/a-h/templ"
	"github.com/dotwaffle/peeringdb-plus/ent"
	"github.com/dotwaffle/peeringdb-plus/internal/privctx"
	pdbsync "github.com/dotwaffle/peeringdb-plus/internal/sync"
	"github.com/dotwaffle/peeringdb-plus/internal/testutil"
	"github.com/dotwaffle/peeringdb-plus/internal/web/templates"
)

// renderComponent renders a templ.Component to a string for testing.
func renderComponent(t *testing.T, c templ.Component) string {
	t.Helper()
	var buf bytes.Buffer
	if err := c.Render(t.Context(), &buf); err != nil {
		t.Fatalf("render component: %v", err)
	}
	return buf.String()
}

// newTestMux creates a Handler with a test ent client and returns the mux.
func newTestMux(t *testing.T) *http.ServeMux {
	t.Helper()
	client := testutil.SetupClient(t)
	h := NewHandler(NewHandlerInput{Client: client})
	mux := http.NewServeMux()
	h.Register(mux)
	return mux
}

// testHandlerTimestamp is a consistent timestamp for handler test data seeding.
var testHandlerTimestamp = time.Date(2024, 1, 1, 0, 0, 0, 0, time.UTC)

func TestHomeHandler_FullPage(t *testing.T) {
	t.Parallel()
	mux := newTestMux(t)

	req := httptest.NewRequest(http.MethodGet, "/ui/", nil)
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("expected status 200, got %d", rec.Code)
	}

	body := rec.Body.String()

	checks := []string{
		"<!doctype html>",
		"PeeringDB Plus",
		"htmx.min.js",
		"/static/tailwind.css",
	}
	for _, want := range checks {
		if !strings.Contains(body, want) {
			t.Errorf("full page response missing %q", want)
		}
	}
}

func TestHomeHandler_HtmxFragment(t *testing.T) {
	t.Parallel()
	mux := newTestMux(t)

	req := httptest.NewRequest(http.MethodGet, "/ui/", nil)
	req.Header.Set("HX-Request", "true")
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("expected status 200, got %d", rec.Code)
	}

	body := rec.Body.String()
	if strings.Contains(body, "<!doctype html>") || strings.Contains(body, "<!DOCTYPE html>") {
		t.Error("htmx fragment should not contain DOCTYPE")
	}

	if rec.Header().Get("Vary") != "HX-Request, HX-Request-Type, User-Agent, Accept" {
		t.Errorf("unexpected Vary header: %q", rec.Header().Get("Vary"))
	}
}

func TestHomeHandler_VaryHeader(t *testing.T) {
	t.Parallel()
	mux := newTestMux(t)

	tests := []struct {
		name      string
		hxRequest bool
	}{
		{"without HX-Request", false},
		{"with HX-Request", true},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			req := httptest.NewRequest(http.MethodGet, "/ui/", nil)
			if tt.hxRequest {
				req.Header.Set("HX-Request", "true")
			}
			rec := httptest.NewRecorder()
			mux.ServeHTTP(rec, req)

			if got := rec.Header().Get("Vary"); got != "HX-Request, HX-Request-Type, User-Agent, Accept" {
				t.Errorf("unexpected Vary header: %q", got)
			}
		})
	}
}

func TestStaticAssets_HtmxJS(t *testing.T) {
	t.Parallel()
	mux := newTestMux(t)

	req := httptest.NewRequest(http.MethodGet, "/static/htmx.min.js", nil)
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("expected status 200, got %d", rec.Code)
	}

	body := rec.Body.String()
	if !strings.Contains(body, "htmx") {
		t.Error("response body does not contain 'htmx'")
	}
	if !strings.Contains(body, `this.version="4.0.2"`) {
		t.Error("response body does not contain htmx 4.0.2")
	}
}

func TestStaticAssets_NotFound(t *testing.T) {
	t.Parallel()
	mux := newTestMux(t)

	req := httptest.NewRequest(http.MethodGet, "/static/nonexistent.js", nil)
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)

	if rec.Code != http.StatusNotFound {
		t.Fatalf("expected status 404, got %d", rec.Code)
	}
}

func TestLayout_TailwindClasses(t *testing.T) {
	t.Parallel()
	inner := templ.Raw("<p>test content</p>")
	body := renderComponent(t, templates.Layout(templates.LayoutOptions{Title: "Test"}, inner))

	checks := []string{"container", "mx-auto", "flex-col"}
	for _, want := range checks {
		if !strings.Contains(body, want) {
			t.Errorf("layout missing Tailwind class %q", want)
		}
	}
}

func TestLayout_ColorScheme(t *testing.T) {
	t.Parallel()
	inner := templ.Raw("<p>test</p>")
	body := renderComponent(t, templates.Layout(templates.LayoutOptions{Title: "Test"}, inner))

	checks := []string{"dark:bg-neutral-900", "dark:text-neutral-100", "emerald-500"}
	for _, want := range checks {
		if !strings.Contains(body, want) {
			t.Errorf("layout missing color scheme reference %q", want)
		}
	}
}

func TestLayout_DarkModeInit(t *testing.T) {
	t.Parallel()
	inner := templ.Raw("<p>test</p>")
	body := renderComponent(t, templates.Layout(templates.LayoutOptions{Title: "Test"}, inner))

	// The theme bootstrap moved from an inline head <script> to
	// /static/theme-init.js when script-src dropped 'unsafe-inline':
	// the layout must load it synchronously in head (before the
	// stylesheet paints), and the script itself must still carry the
	// localStorage/prefers-color-scheme logic.
	checks := []string{
		"/static/theme-init.js",
		"dark:bg-neutral-900",
		"/static/tailwind.css",
	}
	for _, want := range checks {
		if !strings.Contains(body, want) {
			t.Errorf("layout missing dark mode init element %q", want)
		}
	}

	js, err := fs.ReadFile(StaticFS, "theme-init.js")
	if err != nil {
		t.Fatalf("embedded theme-init.js missing: %v", err)
	}
	for _, want := range []string{"localStorage.getItem('darkMode')", "prefers-color-scheme"} {
		if !strings.Contains(string(js), want) {
			t.Errorf("theme-init.js missing %q", want)
		}
	}
}

// TestStaticTailwindCSS_DarkVariantCompiled guards the static Tailwind
// build: the embedded stylesheet must exist, be non-trivial, and carry
// the class-based dark variant (from @custom-variant dark in
// tailwind.input.css). A regression here means dark mode silently
// stopped compiling even though the toggle JS still flips the class.
func TestStaticTailwindCSS_DarkVariantCompiled(t *testing.T) {
	t.Parallel()
	css, err := fs.ReadFile(StaticFS, "tailwind.css")
	if err != nil {
		t.Fatalf("embedded tailwind.css missing: %v", err)
	}
	if len(css) < 10_000 {
		t.Fatalf("tailwind.css suspiciously small (%d bytes) -- utility scan may have found nothing", len(css))
	}
	for _, want := range []string{".dark", "dark\\:bg-neutral-900"} {
		if !strings.Contains(string(css), want) {
			t.Errorf("tailwind.css missing %q -- dark variant not compiled", want)
		}
	}
}

func TestNav_DarkModeToggle(t *testing.T) {
	t.Parallel()
	body := renderComponent(t, templates.Nav())

	checks := []string{
		"dark-mode-toggle",
		"M12 3v1m0 16v1",       // Sun icon path
		"M20.354 15.354A9 9 0", // Moon icon path
		"dark:bg-neutral-800",
		"dark:border-neutral-700",
	}
	for _, want := range checks {
		if !strings.Contains(body, want) {
			t.Errorf("nav missing dark mode toggle element %q", want)
		}
	}
}

func TestNav_Links(t *testing.T) {
	t.Parallel()
	body := renderComponent(t, templates.Nav())

	links := []string{"/ui/", "/ui/compare", "/ui/about", "/graphql", "/rest/v1/", "/api/"}
	for _, want := range links {
		if !strings.Contains(body, want) {
			t.Errorf("nav missing link %q", want)
		}
	}
}

func TestNav_MobileMenu(t *testing.T) {
	t.Parallel()
	body := renderComponent(t, templates.Nav())

	checks := []string{"mobile-menu", "md:hidden"}
	for _, want := range checks {
		if !strings.Contains(body, want) {
			t.Errorf("nav missing mobile element %q", want)
		}
	}
}

func TestFooter_Content(t *testing.T) {
	t.Parallel()
	body := renderComponent(t, templates.Footer())

	checks := []string{"PeeringDB Plus", "github.com/dotwaffle/peeringdb-plus"}
	for _, want := range checks {
		if !strings.Contains(body, want) {
			t.Errorf("footer missing %q", want)
		}
	}
}

// --- Error page tests ---

func TestNotFoundPage_Styled(t *testing.T) {
	t.Parallel()
	mux := newTestMux(t)

	req := httptest.NewRequest(http.MethodGet, "/ui/nonexistent-path", nil)
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)

	if rec.Code != http.StatusNotFound {
		t.Fatalf("expected status 404, got %d", rec.Code)
	}

	body := rec.Body.String()
	checks := []string{"404", "Page not found"}
	for _, want := range checks {
		if !strings.Contains(body, want) {
			t.Errorf("404 page missing %q", want)
		}
	}
	// Should contain a search form, not just the home page.
	if !strings.Contains(body, `name="q"`) {
		t.Error("404 page should contain search form input")
	}
	// Should NOT be the homepage (no API quick link cards).
	if strings.Contains(body, `<h3 class="text-emerald-400 font-mono font-bold text-lg mb-2">GraphQL</h3>`) {
		t.Error("404 page should NOT render the homepage API cards")
	}
}

func TestNotFoundPage_HasSearchBox(t *testing.T) {
	t.Parallel()
	mux := newTestMux(t)

	req := httptest.NewRequest(http.MethodGet, "/ui/bogus", nil)
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)

	if rec.Code != http.StatusNotFound {
		t.Fatalf("expected status 404, got %d", rec.Code)
	}

	body := rec.Body.String()
	if !strings.Contains(body, `hx-get="/ui/search"`) {
		t.Error("404 page should contain htmx search form with hx-get=\"/ui/search\"")
	}
}

func TestServerError_Render(t *testing.T) {
	t.Parallel()
	body := renderComponent(t, templates.ServerErrorPage())

	checks := []string{"500", "Something went wrong", "/ui/"}
	for _, want := range checks {
		if !strings.Contains(body, want) {
			t.Errorf("500 page missing %q", want)
		}
	}
}

// --- Search endpoint integration tests ---

func TestSearchEndpoint_EmptyQuery(t *testing.T) {
	t.Parallel()
	mux := newTestMux(t)

	req := httptest.NewRequest(http.MethodGet, "/ui/search", nil)
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("expected status 200, got %d", rec.Code)
	}

	body := rec.Body.String()
	// Empty query should return empty search results (no type group headings)
	if strings.Contains(body, "Networks") {
		t.Error("empty query should not contain type group results")
	}
}

func TestSearchEndpoint_MinLength(t *testing.T) {
	t.Parallel()
	client := testutil.SetupClient(t)
	ctx := t.Context()

	org, err := client.Organization.Create().
		SetID(1).SetName("TestOrg").
		SetCreated(testHandlerTimestamp).SetUpdated(testHandlerTimestamp).
		Save(ctx)
	if err != nil {
		t.Fatalf("creating organization: %v", err)
	}
	_, err = client.Network.Create().
		SetID(10).SetName("Cloudflare").SetAsn(13335).
		SetOrgID(1).SetOrganization(org).
		SetCreated(testHandlerTimestamp).SetUpdated(testHandlerTimestamp).
		Save(ctx)
	if err != nil {
		t.Fatalf("creating network: %v", err)
	}

	h := NewHandler(NewHandlerInput{Client: client})
	mux := http.NewServeMux()
	h.Register(mux)

	// Single char query should return no results
	req := httptest.NewRequest(http.MethodGet, "/ui/search?q=C", nil)
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("expected status 200, got %d", rec.Code)
	}

	body := rec.Body.String()
	if strings.Contains(body, "Cloudflare") {
		t.Error("single-char query should not return results")
	}
}

func TestSearchEndpoint_WithResults(t *testing.T) {
	t.Parallel()
	client := testutil.SetupClient(t)
	ctx := t.Context()

	org, err := client.Organization.Create().
		SetID(1).SetName("TestOrg").
		SetCreated(testHandlerTimestamp).SetUpdated(testHandlerTimestamp).
		Save(ctx)
	if err != nil {
		t.Fatalf("creating organization: %v", err)
	}
	_, err = client.Network.Create().
		SetID(10).SetName("Cloudflare").SetAsn(13335).
		SetOrgID(1).SetOrganization(org).
		SetCreated(testHandlerTimestamp).SetUpdated(testHandlerTimestamp).
		Save(ctx)
	if err != nil {
		t.Fatalf("creating network: %v", err)
	}
	_, err = client.InternetExchange.Create().
		SetID(20).SetName("DE-CIX Frankfurt").
		SetCity("Frankfurt").SetCountry("DE").
		SetOrgID(1).SetOrganization(org).
		SetRegionContinent("Europe").SetMedia("Ethernet").
		SetCreated(testHandlerTimestamp).SetUpdated(testHandlerTimestamp).
		Save(ctx)
	if err != nil {
		t.Fatalf("creating ix: %v", err)
	}

	h := NewHandler(NewHandlerInput{Client: client})
	mux := http.NewServeMux()
	h.Register(mux)

	req := httptest.NewRequest(http.MethodGet, "/ui/search?q=Cloud", nil)
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("expected status 200, got %d", rec.Code)
	}

	body := rec.Body.String()
	if !strings.Contains(body, "Cloudflare") {
		t.Error("search results should contain 'Cloudflare'")
	}
	if !strings.Contains(body, "AS13335") {
		t.Error("search results should contain ASN subtitle 'AS13335'")
	}
	if !strings.Contains(body, "Networks") {
		t.Error("search results should contain type group 'Networks'")
	}
}

func TestSearchEndpoint_HtmxFragment(t *testing.T) {
	t.Parallel()
	client := testutil.SetupClient(t)
	ctx := t.Context()

	org, err := client.Organization.Create().
		SetID(1).SetName("TestOrg").
		SetCreated(testHandlerTimestamp).SetUpdated(testHandlerTimestamp).
		Save(ctx)
	if err != nil {
		t.Fatalf("creating organization: %v", err)
	}
	_, err = client.Network.Create().
		SetID(10).SetName("Cloudflare").SetAsn(13335).
		SetOrgID(1).SetOrganization(org).
		SetCreated(testHandlerTimestamp).SetUpdated(testHandlerTimestamp).
		Save(ctx)
	if err != nil {
		t.Fatalf("creating network: %v", err)
	}

	h := NewHandler(NewHandlerInput{Client: client})
	mux := http.NewServeMux()
	h.Register(mux)

	req := httptest.NewRequest(http.MethodGet, "/ui/search?q=Cloud", nil)
	req.Header.Set("HX-Request", "true")
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("expected status 200, got %d", rec.Code)
	}

	body := rec.Body.String()
	if strings.Contains(body, "<!doctype html>") || strings.Contains(body, "<!DOCTYPE html>") {
		t.Error("htmx fragment should not contain DOCTYPE")
	}
	if !strings.Contains(body, "Cloudflare") {
		t.Error("htmx fragment should contain search results")
	}
}

func TestSearchEndpoint_HXPushUrl(t *testing.T) {
	t.Parallel()
	mux := newTestMux(t)

	req := httptest.NewRequest(http.MethodGet, "/ui/search?q=Cloud", nil)
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("expected status 200, got %d", rec.Code)
	}

	hxURL := rec.Header().Get("HX-Push-Url")
	if hxURL != "/ui/?q=Cloud" {
		t.Errorf("HX-Push-Url = %q, want %q", hxURL, "/ui/?q=Cloud")
	}
}

func TestSearchEndpoint_HXPushUrl_EmptyQuery(t *testing.T) {
	t.Parallel()
	mux := newTestMux(t)

	req := httptest.NewRequest(http.MethodGet, "/ui/search", nil)
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)

	hxURL := rec.Header().Get("HX-Push-Url")
	if hxURL != "/ui/" {
		t.Errorf("HX-Push-Url = %q, want %q", hxURL, "/ui/")
	}
}

func TestHomeWithQuery_PreRendered(t *testing.T) {
	t.Parallel()
	client := testutil.SetupClient(t)
	ctx := t.Context()

	org, err := client.Organization.Create().
		SetID(1).SetName("TestOrg").
		SetCreated(testHandlerTimestamp).SetUpdated(testHandlerTimestamp).
		Save(ctx)
	if err != nil {
		t.Fatalf("creating organization: %v", err)
	}
	_, err = client.Network.Create().
		SetID(10).SetName("Cloudflare").SetAsn(13335).
		SetOrgID(1).SetOrganization(org).
		SetCreated(testHandlerTimestamp).SetUpdated(testHandlerTimestamp).
		Save(ctx)
	if err != nil {
		t.Fatalf("creating network: %v", err)
	}

	h := NewHandler(NewHandlerInput{Client: client})
	mux := http.NewServeMux()
	h.Register(mux)

	// Bookmarked URL: /ui/?q=Cloud should render full page with results
	req := httptest.NewRequest(http.MethodGet, "/ui/?q=Cloud", nil)
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("expected status 200, got %d", rec.Code)
	}

	body := rec.Body.String()
	// Full page should have DOCTYPE
	if !strings.Contains(body, "<!doctype html>") {
		t.Error("bookmarked URL should render full page with DOCTYPE")
	}
	// Should contain pre-rendered search results
	if !strings.Contains(body, "Cloudflare") {
		t.Error("bookmarked URL should contain pre-rendered search results")
	}
	if !strings.Contains(body, "Networks") {
		t.Error("bookmarked URL should contain type group heading 'Networks'")
	}
}

func TestSearchEndpoint_VaryHeader(t *testing.T) {
	t.Parallel()
	mux := newTestMux(t)

	req := httptest.NewRequest(http.MethodGet, "/ui/search?q=test", nil)
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)

	if got := rec.Header().Get("Vary"); got != "HX-Request, HX-Request-Type, User-Agent, Accept" {
		t.Errorf("unexpected Vary header: %q", got)
	}
}

// --- Compare endpoint integration tests ---

// seedCompareHandlerTestData creates two networks with shared presences
// for handler-level compare tests. Reuses seedCompareTestData from compare_test.go.
func seedCompareHandlerTestData(t *testing.T, client *ent.Client) {
	t.Helper()
	seedCompareTestData(t, client)
}

// setupCompareMux creates a mux with compare test data seeded.
func setupCompareMux(t *testing.T) *http.ServeMux {
	t.Helper()
	client := testutil.SetupClient(t)
	seedCompareHandlerTestData(t, client)
	h := NewHandler(NewHandlerInput{Client: client})
	mux := http.NewServeMux()
	h.Register(mux)
	return mux
}

func TestCompareFormPage(t *testing.T) {
	t.Parallel()
	mux := newTestMux(t)

	req := httptest.NewRequest(http.MethodGet, "/ui/compare", nil)
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("expected status 200, got %d", rec.Code)
	}

	body := rec.Body.String()
	checks := []string{"compare-asn1", "compare-asn2", "Compare Networks"}
	for _, want := range checks {
		if !strings.Contains(body, want) {
			t.Errorf("compare form page missing %q", want)
		}
	}
	// Both fields are required digit strings that point at the hint, so
	// the browser reports an empty or bad value instead of doing nothing.
	field := `type="text" inputmode="numeric" pattern="[0-9]+" maxlength="10" required autocomplete="off" title="AS number, digits only" aria-describedby="compare-hint"`
	if n := strings.Count(body, field); n != 2 {
		t.Errorf("%d validated ASN fields, want 2", n)
	}
	if !strings.Contains(body, `<p id="compare-hint"`) {
		t.Error("compare form page has no hint")
	}
	if strings.Contains(body, `type="number"`) {
		t.Error(`compare form page still has type="number" fields`)
	}
}

// TestCompareForm_SubmitRedirects checks that a submit of the compare
// form, a GET with asn1 and asn2, redirects to the results path, so the
// form works without JavaScript.
func TestCompareForm_SubmitRedirects(t *testing.T) {
	t.Parallel()
	mux := newTestMux(t)

	tests := []struct {
		query, location string
	}{
		{"asn1=13335&asn2=15169", "/ui/compare/13335/15169"},
		{"asn1=0013335&asn2=15169", "/ui/compare/13335/15169"},
		{"asn1=13335&asn2=", ""},
		{"asn1=13335&asn2=abc", ""},
		{"asn1=0&asn2=15169", ""},
		{"asn1=13335&asn2=4294967296", ""},
	}
	for _, tt := range tests {
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/ui/compare?"+tt.query, nil))
		if tt.location == "" {
			if rec.Code != http.StatusOK {
				t.Errorf("%s: status = %d, want 200 (the form)", tt.query, rec.Code)
			}
			continue
		}
		if rec.Code != http.StatusSeeOther {
			t.Errorf("%s: status = %d, want 303", tt.query, rec.Code)
		}
		if got := rec.Header().Get("Location"); got != tt.location {
			t.Errorf("%s: Location = %q, want %q", tt.query, got, tt.location)
		}
	}
}

func TestCompareFormPagePreFilled(t *testing.T) {
	t.Parallel()
	mux := setupCompareMux(t)

	req := httptest.NewRequest(http.MethodGet, "/ui/compare/13335", nil)
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("expected status 200, got %d", rec.Code)
	}

	body := rec.Body.String()
	if !strings.Contains(body, "13335") {
		t.Error("pre-filled form should contain ASN 13335")
	}
	if !strings.Contains(body, "Compare Networks") {
		t.Error("pre-filled form should contain title")
	}
}

func TestCompareResultsPage(t *testing.T) {
	t.Parallel()
	mux := setupCompareMux(t)

	req := httptest.NewRequest(http.MethodGet, "/ui/compare/13335/15169", nil)
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("expected status 200, got %d", rec.Code)
	}

	body := rec.Body.String()
	checks := []string{"Cloudflare", "Google", "DE-CIX Frankfurt", "Equinix FR5"}
	for _, want := range checks {
		if !strings.Contains(body, want) {
			t.Errorf("compare results missing %q", want)
		}
	}
}

func TestCompareResultsPage_FullView(t *testing.T) {
	t.Parallel()
	mux := setupCompareMux(t)

	req := httptest.NewRequest(http.MethodGet, "/ui/compare/13335/15169?view=full", nil)
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("expected status 200, got %d", rec.Code)
	}

	body := rec.Body.String()
	// Full view should show the Full View button as active (emerald style).
	if !strings.Contains(body, "Full View") {
		t.Error("full view page should contain Full View toggle")
	}
	// Full view should show non-shared IXPs like AMS-IX.
	if !strings.Contains(body, "AMS-IX") {
		t.Error("full view should include non-shared IXPs like AMS-IX")
	}
	// Full view should show non-shared facilities like Equinix AM5.
	if !strings.Contains(body, "Equinix AM5") {
		t.Error("full view should include non-shared facilities like Equinix AM5")
	}
	// A row that one network has carries an "AS<n> only" label at full
	// contrast. Reduced opacity took its text below 4.5:1.
	for _, name := range []string{"AMS-IX", "Equinix AM5"} {
		only := regexp.MustCompile(regexp.QuoteMeta(name) + `\s*</a><span class="ml-2 text-xs text-neutral-600 dark:text-neutral-400">AS(13335|15169) only</span>`)
		if !only.MatchString(body) {
			t.Errorf("full view row %s has no AS<n> only label", name)
		}
	}
	if strings.Contains(body, "opacity-40") {
		t.Error("full view still dims rows with opacity-40")
	}
}

func TestCompareResultsPage_InvalidASN(t *testing.T) {
	t.Parallel()
	mux := setupCompareMux(t)

	req := httptest.NewRequest(http.MethodGet, "/ui/compare/13335/99999", nil)
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)

	if rec.Code != http.StatusNotFound {
		t.Fatalf("expected status 404, got %d", rec.Code)
	}
}

func TestCompareResultsPage_NonNumericASN(t *testing.T) {
	t.Parallel()
	mux := newTestMux(t)

	req := httptest.NewRequest(http.MethodGet, "/ui/compare/abc/def", nil)
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)

	if rec.Code != http.StatusBadRequest {
		t.Fatalf("expected status 400, got %d", rec.Code)
	}
}

func TestNetworkDetailPage_CompareButton(t *testing.T) {
	t.Parallel()
	mux := setupCompareMux(t)

	req := httptest.NewRequest(http.MethodGet, "/ui/asn/13335", nil)
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("expected status 200, got %d", rec.Code)
	}

	body := rec.Body.String()
	if !strings.Contains(body, "/ui/compare/13335") {
		t.Error("network detail page should contain compare link /ui/compare/13335")
	}
	if !strings.Contains(body, "Compare with") {
		t.Error("network detail page should contain 'Compare with' button text")
	}
}

// --- About page tests ---

func TestAboutPage(t *testing.T) {
	t.Parallel()
	mux := newTestMux(t)

	req := httptest.NewRequest(http.MethodGet, "/ui/about", nil)
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("expected status 200, got %d", rec.Code)
	}

	body := rec.Body.String()
	checks := []string{
		"About PeeringDB Plus",
		"/graphql",
		"/rest/v1/",
		"/api/",
		"github.com/dotwaffle/peeringdb-plus",
	}
	for _, want := range checks {
		if !strings.Contains(body, want) {
			t.Errorf("about page missing %q", want)
		}
	}
}

func TestAboutPage_NoSync(t *testing.T) {
	t.Parallel()
	mux := newTestMux(t)

	req := httptest.NewRequest(http.MethodGet, "/ui/about", nil)
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("expected status 200, got %d", rec.Code)
	}

	body := rec.Body.String()
	if !strings.Contains(body, "Sync status unavailable") {
		t.Error("about page with nil db should show 'Sync status unavailable'")
	}
}

// TestAboutPage_FallbackToLastSuccess verifies that the about page always
// shows the most recent successful sync, even when newer sync_status rows
// exist with status "running" (in-flight) or "failed" (upstream error).
// Covers the real production failure mode observed on peeringdb-plus.fly.dev
// 2026-04-11 where PeeringDB rate-limited the sync worker with HTTP 429,
// leaving a cascade of "failed" rows newer than the last success.
func TestAboutPage_FallbackToLastSuccess(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name       string
		extraRows  func(t *testing.T, db *sql.DB, successTime time.Time)
		wantAvail  bool
		wantReason string
	}{
		{
			name: "newer_running_row",
			extraRows: func(t *testing.T, db *sql.DB, successTime time.Time) {
				runningTime := successTime.Add(time.Hour)
				if _, err := pdbsync.RecordSyncStart(t.Context(), db, runningTime, "incremental"); err != nil {
					t.Fatalf("record sync start (running): %v", err)
				}
			},
			wantAvail:  true,
			wantReason: "in-flight sync should not hide previous success",
		},
		{
			name: "newer_failed_row",
			extraRows: func(t *testing.T, db *sql.DB, successTime time.Time) {
				failedTime := successTime.Add(time.Hour)
				failedID, err := pdbsync.RecordSyncStart(t.Context(), db, failedTime, "incremental")
				if err != nil {
					t.Fatalf("record sync start (failed): %v", err)
				}
				if err := pdbsync.RecordSyncComplete(t.Context(), db, failedID, pdbsync.Status{
					LastSyncAt:   failedTime,
					Duration:     5 * time.Second,
					Status:       "failed",
					ErrorMessage: "upstream 429 rate limit",
				}); err != nil {
					t.Fatalf("record sync complete (failed): %v", err)
				}
			},
			wantAvail:  true,
			wantReason: "failed sync should not hide previous success (prod 2026-04-11 scenario)",
		},
		{
			name: "failed_then_running",
			extraRows: func(t *testing.T, db *sql.DB, successTime time.Time) {
				failedTime := successTime.Add(time.Hour)
				failedID, err := pdbsync.RecordSyncStart(t.Context(), db, failedTime, "incremental")
				if err != nil {
					t.Fatalf("record sync start (failed): %v", err)
				}
				if err := pdbsync.RecordSyncComplete(t.Context(), db, failedID, pdbsync.Status{
					LastSyncAt:   failedTime,
					Duration:     5 * time.Second,
					Status:       "failed",
					ErrorMessage: "upstream 429 rate limit",
				}); err != nil {
					t.Fatalf("record sync complete (failed): %v", err)
				}
				runningTime := successTime.Add(2 * time.Hour)
				if _, err := pdbsync.RecordSyncStart(t.Context(), db, runningTime, "incremental"); err != nil {
					t.Fatalf("record sync start (running): %v", err)
				}
			},
			wantAvail:  true,
			wantReason: "running-newer-than-failed should fall back through both",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			client, db := testutil.SetupClientWithDB(t)

			if err := pdbsync.InitStatusTable(t.Context(), db); err != nil {
				t.Fatalf("init sync_status: %v", err)
			}

			successTime := time.Date(2026, 4, 11, 10, 0, 0, 0, time.UTC)
			successID, err := pdbsync.RecordSyncStart(t.Context(), db, successTime, "incremental")
			if err != nil {
				t.Fatalf("record sync start (success): %v", err)
			}
			if err := pdbsync.RecordSyncComplete(t.Context(), db, successID, pdbsync.Status{
				LastSyncAt: successTime.Add(30 * time.Second),
				Duration:   30 * time.Second,
				Status:     "success",
			}); err != nil {
				t.Fatalf("record sync complete (success): %v", err)
			}

			tt.extraRows(t, db, successTime)

			h := NewHandler(NewHandlerInput{Client: client, DB: db})
			mux := http.NewServeMux()
			h.Register(mux)

			req := httptest.NewRequest(http.MethodGet, "/ui/about", nil)
			rec := httptest.NewRecorder()
			mux.ServeHTTP(rec, req)

			if rec.Code != http.StatusOK {
				t.Fatalf("expected status 200, got %d", rec.Code)
			}

			body := rec.Body.String()
			if tt.wantAvail {
				if strings.Contains(body, "Sync status unavailable") {
					t.Errorf("%s: showed 'Sync status unavailable' (%s)", tt.name, tt.wantReason)
				}
				if !strings.Contains(body, "Last synced:") {
					t.Errorf("%s: missing 'Last synced:' (%s)", tt.name, tt.wantReason)
				}
				wantTime := successTime.Add(30 * time.Second).Format("2006-01-02 15:04:05")
				if !strings.Contains(body, wantTime) {
					t.Errorf("%s: missing fallback timestamp %q", tt.name, wantTime)
				}
			}
		})
	}
}

// TestHandleAbout_PrivacySync asserts the Privacy & Sync
// section renders the right values for each (auth mode, public tier) combo,
// and that the amber "Override active" badge appears iff PublicTier == users.
// Guards against badge suppression (tampering).
func TestHandleAbout_PrivacySync(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name         string
		authMode     string
		tier         privctx.Tier
		wantAuthText string
		wantTierText string
		wantBadge    bool
	}{
		{"anon_public", "anonymous", privctx.TierPublic, "Anonymous (no key)", "public", false},
		{"auth_public", "authenticated", privctx.TierPublic, "Authenticated with PeeringDB API key", "public", false},
		{"anon_users", "anonymous", privctx.TierUsers, "Anonymous (no key)", "users", true},
		{"auth_users", "authenticated", privctx.TierUsers, "Authenticated with PeeringDB API key", "users", true},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			client := testutil.SetupClient(t)
			h := NewHandler(NewHandlerInput{
				Client:     client,
				DB:         nil,
				AuthMode:   tc.authMode,
				PublicTier: tc.tier,
			})
			mux := http.NewServeMux()
			h.Register(mux)

			req := httptest.NewRequest(http.MethodGet, "/ui/about", nil)
			// Force HTML negotiation (browser UA + Accept: text/html).
			req.Header.Set("User-Agent", "Mozilla/5.0")
			req.Header.Set("Accept", "text/html")
			rec := httptest.NewRecorder()
			mux.ServeHTTP(rec, req)

			if rec.Code != http.StatusOK {
				t.Fatalf("status = %d, want 200; body=%s", rec.Code, rec.Body.String())
			}
			body := rec.Body.String()

			// Section heading must be present (templ escapes "&" to "&amp;").
			if !strings.Contains(body, "Privacy &amp; Sync") && !strings.Contains(body, "Privacy & Sync") {
				t.Errorf("HTML body missing 'Privacy & Sync' section heading")
			}
			if !strings.Contains(body, tc.wantAuthText) {
				t.Errorf("HTML body missing auth text %q", tc.wantAuthText)
			}
			if !strings.Contains(body, tc.wantTierText) {
				t.Errorf("HTML body missing tier text %q", tc.wantTierText)
			}
			if tc.wantBadge {
				if !strings.Contains(body, "Override active") {
					t.Errorf("HTML body missing 'Override active' badge when OverrideActive=true")
				}
			} else {
				if strings.Contains(body, "Override active") {
					t.Errorf("HTML body unexpectedly contains 'Override active' badge when OverrideActive=false")
				}
			}
		})
	}
}

func TestHandleAbout_RuntimeInfo(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name        string
		version     string
		region      string
		want        []string
		doesNotWant string
	}{
		{
			name:    "version and region",
			version: "v9.9.9-test",
			region:  "lhr",
			want: []string{
				"Application",
				"v9.9.9-test",
				"lhr",
			},
		},
		{
			name:        "portable runtime omits region",
			version:     "devel",
			want:        []string{"Application", "devel"},
			doesNotWant: "Serving region:",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			client := testutil.SetupClient(t)
			h := NewHandler(NewHandlerInput{
				Client:  client,
				Version: tt.version,
				Region:  tt.region,
			})
			mux := http.NewServeMux()
			h.Register(mux)

			req := httptest.NewRequest(http.MethodGet, "/ui/about", nil)
			req.Header.Set("User-Agent", "Mozilla/5.0")
			req.Header.Set("Accept", "text/html")
			rec := httptest.NewRecorder()
			mux.ServeHTTP(rec, req)

			if rec.Code != http.StatusOK {
				t.Fatalf("status = %d, want 200; body=%s", rec.Code, rec.Body.String())
			}
			body := rec.Body.String()
			for _, want := range tt.want {
				if !strings.Contains(body, want) {
					t.Errorf("HTML body missing %q", want)
				}
			}
			if tt.doesNotWant != "" && strings.Contains(body, tt.doesNotWant) {
				t.Errorf("HTML body unexpectedly contains %q", tt.doesNotWant)
			}
		})
	}
}

// --- Dark mode and CSS animation tests ---

func TestLayout_CSSAnimations(t *testing.T) {
	t.Parallel()
	inner := templ.Raw("<p>test</p>")
	body := renderComponent(t, templates.Layout(templates.LayoutOptions{Title: "Test"}, inner))

	checks := []string{
		"@keyframes fadeIn",
		".htmx-swapping",
		"global-indicator",
	}
	for _, want := range checks {
		if !strings.Contains(body, want) {
			t.Errorf("layout missing CSS animation element %q", want)
		}
	}
}

func TestLayout_Htmx4Config(t *testing.T) {
	t.Parallel()
	inner := templ.Raw("<p>test</p>")
	body := renderComponent(t, templates.Layout(templates.LayoutOptions{Title: "Test"}, inner))

	for _, want := range []string{"htmx-config", "history", "reload", "noSwap", "hx-indicator:inherited"} {
		if !strings.Contains(body, want) {
			t.Errorf("layout missing htmx 4 configuration %q", want)
		}
	}
}

func TestFooter_DarkMode(t *testing.T) {
	t.Parallel()
	body := renderComponent(t, templates.Footer())

	if !strings.Contains(body, "dark:bg-neutral-800") {
		t.Error("footer missing dark:bg-neutral-800")
	}
	if !strings.Contains(body, "dark:border-neutral-700") {
		t.Error("footer missing dark:border-neutral-700")
	}
}

func TestSearchResults_ARIARoles(t *testing.T) {
	t.Parallel()
	groups := []templates.SearchGroup{
		{
			TypeName:    "Networks",
			TypeSlug:    "net",
			AccentColor: "emerald",
			HasMore:     false,
			Total:       1,
			Results: []templates.SearchResult{
				{Name: "Cloudflare", ASN: 13335, DetailURL: "/ui/asn/13335"},
			},
		},
	}
	body := renderComponent(t, templates.SearchResults(groups, ""))

	checks := []string{
		"data-result",
		"focus-visible:outline-2",
		"focus-visible:outline-emerald-600",
	}
	for _, want := range checks {
		if !strings.Contains(body, want) {
			t.Errorf("search results missing keyboard-nav attribute %q", want)
		}
	}
	// Results are plain links; the listbox/option ARIA pattern was
	// dropped (it mislabels anchors and demanded aria-selected upkeep).
	// A tabindex would take them out of the Tab order.
	for _, unwanted := range []string{`role="option"`, "aria-selected", "tabindex"} {
		if strings.Contains(body, unwanted) {
			t.Errorf("search results still carry %q", unwanted)
		}
	}
}

func TestSearchForm_ResultsContainer(t *testing.T) {
	t.Parallel()
	body := renderComponent(t, templates.SearchForm("", nil))

	if !strings.Contains(body, `id="search-results"`) {
		t.Error(`search form missing id="search-results"`)
	}
	// autofocus would move focus past the skip link and the navigation
	// before a keyboard or screen reader user reaches them.
	if strings.Contains(body, "autofocus") {
		t.Error("search form sets autofocus")
	}
	if strings.Contains(body, "hx-params") {
		t.Error("search form contains removed hx-params attribute")
	}
}

func TestCollapsibleSection_Htmx4Attributes(t *testing.T) {
	t.Parallel()
	body := renderComponent(t, templates.CollapsibleSection("Networks", 1, "", "/ui/net/1/facilities"))

	for _, want := range []string{"data-section-loader", "from:", "closest details"} {
		if !strings.Contains(body, want) {
			t.Errorf("collapsible section missing htmx 4 attribute %q", want)
		}
	}
}

func TestSearchResults_FadeIn(t *testing.T) {
	t.Parallel()
	groups := []templates.SearchGroup{
		{
			TypeName:    "Networks",
			TypeSlug:    "net",
			AccentColor: "emerald",
			HasMore:     false,
			Total:       1,
			Results: []templates.SearchResult{
				{Name: "Cloudflare", ASN: 13335, DetailURL: "/ui/asn/13335"},
			},
		},
	}
	body := renderComponent(t, templates.SearchResults(groups, ""))

	if !strings.Contains(body, "animate-fade-in") {
		t.Error("search results missing animate-fade-in class")
	}
	if !strings.Contains(body, "divide-neutral-700/50") {
		t.Error("search results missing divide-neutral-700/50 divider class")
	}
	if !strings.Contains(body, "dark:hover:bg-neutral-800/50") {
		t.Error("search results missing dark:hover:bg-neutral-800/50 hover class")
	}
}

func TestLayout_KeyboardNavScript(t *testing.T) {
	t.Parallel()
	inner := templ.Raw("<p>test</p>")
	body := renderComponent(t, templates.Layout(templates.LayoutOptions{Title: "Test"}, inner))

	// The behaviour scripts moved to /static/ui.js so the CSP could
	// drop 'unsafe-inline' from script-src: the layout must reference
	// it, and the script must still carry the keyboard-nav logic.
	if !strings.Contains(body, "/static/ui.js") {
		t.Error("layout missing /static/ui.js include")
	}

	js, err := fs.ReadFile(StaticFS, "ui.js")
	if err != nil {
		t.Fatalf("embedded ui.js missing: %v", err)
	}
	checks := []string{
		"ArrowDown",
		"ArrowUp",
		"searchResultKeys",
		"aria-sort",
		"htmx:after:swap",
		"htmx:response:error",
		"htmx:error",
		"detail.ctx.target",
		"ctx.sourceElement",
		"closest [data-section-loader]",
		"[data-result]",
	}
	for _, want := range checks {
		if !strings.Contains(string(js), want) {
			t.Errorf("ui.js missing keyboard nav element %q", want)
		}
	}
	for _, old := range []string{"htmx:afterSwap", "htmx:afterRequest"} {
		if strings.Contains(string(js), old) {
			t.Errorf("ui.js contains htmx 2 event %q", old)
		}
	}
}

// --- Terminal detection integration tests ---

// truncateBody returns the first n characters of s for error message context.
func truncateBody(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[:n] + "..."
}

func TestTerminalDetection(t *testing.T) {
	t.Parallel()
	mux := newTestMux(t)

	tests := []struct {
		name        string
		path        string
		userAgent   string
		accept      string
		wantStatus  int
		wantCT      string   // Content-Type prefix
		wantContain []string // strings body must contain
		wantAbsent  []string // strings body must NOT contain
		wantVary    string   // Vary header must contain
	}{
		{
			name:        "curl /ui/ gets help text",
			path:        "/ui/",
			userAgent:   "curl/8.5.0",
			wantStatus:  200,
			wantCT:      "text/plain",
			wantContain: []string{"PeeringDB Plus", "Usage:", "curl https://peeringdb-plus.fly.dev/ui/asn/"},
			wantVary:    "User-Agent",
		},
		{
			name:        "wget /ui/ gets text",
			path:        "/ui/",
			userAgent:   "Wget/1.21",
			wantStatus:  200,
			wantCT:      "text/plain",
			wantContain: []string{"PeeringDB Plus"},
			wantVary:    "User-Agent",
		},
		{
			name:       "httpie /ui/ gets text",
			path:       "/ui/",
			userAgent:  "HTTPie/3.2.4",
			wantStatus: 200,
			wantCT:     "text/plain",
			wantVary:   "User-Agent",
		},
		{
			name:        "browser /ui/ gets HTML",
			path:        "/ui/",
			userAgent:   "Mozilla/5.0 (Windows NT 10.0; Win64; x64)",
			wantStatus:  200,
			wantCT:      "text/html",
			wantContain: []string{"<!doctype html>"},
			wantVary:    "User-Agent",
		},
		{
			name:       "?format=json returns JSON",
			path:       "/ui/?format=json",
			userAgent:  "curl/8.5.0",
			wantStatus: 200,
			wantCT:     "application/json",
			wantVary:   "User-Agent",
		},
		{
			name:        "?T returns plain text without ANSI",
			path:        "/ui/?T",
			userAgent:   "curl/8.5.0",
			wantStatus:  200,
			wantCT:      "text/plain",
			wantContain: []string{"PeeringDB Plus"},
			wantAbsent:  []string{"\x1b["},
			wantVary:    "User-Agent",
		},
		{
			name:        "?nocolor strips ANSI from rich output",
			path:        "/ui/?nocolor",
			userAgent:   "curl/8.5.0",
			wantStatus:  200,
			wantCT:      "text/plain",
			wantContain: []string{"PeeringDB Plus"},
			wantAbsent:  []string{"\x1b["},
			wantVary:    "User-Agent",
		},
		{
			name:        "curl rich mode has ANSI codes",
			path:        "/ui/",
			userAgent:   "curl/8.5.0",
			wantStatus:  200,
			wantCT:      "text/plain",
			wantContain: []string{"\x1b["},
		},
		{
			name:        "curl 404 returns text error",
			path:        "/ui/asn/99999999",
			userAgent:   "curl/8.5.0",
			wantStatus:  404,
			wantCT:      "text/plain",
			wantContain: []string{"404", "Not Found"},
			wantAbsent:  []string{"<!doctype html>"},
		},
		{
			name:        "browser 404 returns HTML error",
			path:        "/ui/asn/99999999",
			userAgent:   "Mozilla/5.0",
			wantStatus:  404,
			wantCT:      "text/html",
			wantContain: []string{"Page not found"},
		},
		{
			name:       "Accept application/json overrides browser UA",
			path:       "/ui/",
			userAgent:  "Mozilla/5.0",
			accept:     "application/json",
			wantStatus: 200,
			wantCT:     "application/json",
		},
		{
			name:        "Accept text/plain triggers rich mode for browser",
			path:        "/ui/",
			userAgent:   "Mozilla/5.0",
			accept:      "text/plain",
			wantStatus:  200,
			wantCT:      "text/plain",
			wantContain: []string{"PeeringDB Plus"},
		},
		{
			name:        "?format=plain overrides Accept JSON",
			path:        "/ui/?format=plain",
			userAgent:   "curl/8.5.0",
			accept:      "application/json",
			wantStatus:  200,
			wantCT:      "text/plain",
			wantContain: []string{"PeeringDB Plus"},
			wantAbsent:  []string{"\x1b["},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			req := httptest.NewRequest(http.MethodGet, tt.path, nil)
			if tt.userAgent != "" {
				req.Header.Set("User-Agent", tt.userAgent)
			}
			if tt.accept != "" {
				req.Header.Set("Accept", tt.accept)
			}
			rec := httptest.NewRecorder()
			mux.ServeHTTP(rec, req)

			if rec.Code != tt.wantStatus {
				t.Errorf("status = %d, want %d", rec.Code, tt.wantStatus)
			}
			ct := rec.Header().Get("Content-Type")
			if !strings.HasPrefix(ct, tt.wantCT) {
				t.Errorf("Content-Type = %q, want prefix %q", ct, tt.wantCT)
			}
			body := rec.Body.String()
			for _, s := range tt.wantContain {
				if !strings.Contains(body, s) {
					t.Errorf("body missing %q (first 500 chars: %s)", s, truncateBody(body, 500))
				}
			}
			for _, s := range tt.wantAbsent {
				if strings.Contains(body, s) {
					t.Errorf("body unexpectedly contains %q", s)
				}
			}
			if tt.wantVary != "" {
				vary := rec.Header().Get("Vary")
				if !strings.Contains(vary, tt.wantVary) {
					t.Errorf("Vary = %q, want it to contain %q", vary, tt.wantVary)
				}
			}
		})
	}
}

func TestTerminal404JSON(t *testing.T) {
	t.Parallel()
	mux := newTestMux(t)
	req := httptest.NewRequest(http.MethodGet, "/ui/asn/99999999?format=json", nil)
	req.Header.Set("User-Agent", "curl/8.5.0")
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)

	if rec.Code != 404 {
		t.Fatalf("status = %d, want 404", rec.Code)
	}
	ct := rec.Header().Get("Content-Type")
	if !strings.HasPrefix(ct, "application/json") {
		t.Errorf("Content-Type = %q, want application/json prefix", ct)
	}
	// RFC 9457 Problem Detail format.
	body := rec.Body.String()
	if !strings.Contains(body, `"type"`) || !strings.Contains(body, `about:blank`) {
		t.Errorf("JSON 404 body missing RFC 9457 type field: %s", body)
	}
	if !strings.Contains(body, `"status"`) {
		t.Errorf("JSON 404 body missing RFC 9457 status field: %s", body)
	}
	if !strings.Contains(body, `"title"`) {
		t.Errorf("JSON 404 body missing RFC 9457 title field: %s", body)
	}
}

func TestDetailPages_DispatchModes(t *testing.T) {
	t.Parallel()
	mux := setupAllTestMux(t)

	tests := []struct {
		name        string
		path        string
		userAgent   string
		wantStatus  int
		wantCT      string
		wantContain []string
		wantAbsent  []string
	}{
		{
			name:        "network terminal rich",
			path:        "/ui/asn/13335",
			userAgent:   "curl/8.5.0",
			wantStatus:  200,
			wantCT:      "text/plain",
			wantContain: []string{"\x1b[", "Cloudflare"},
			wantAbsent:  []string{"<!doctype html>"},
		},
		{
			name:        "network JSON",
			path:        "/ui/asn/13335?format=json",
			wantStatus:  200,
			wantCT:      "application/json",
			wantContain: []string{"{", "Cloudflare"},
		},
		{
			name:        "network WHOIS",
			path:        "/ui/asn/13335?format=whois",
			wantStatus:  200,
			wantCT:      "text/plain",
			wantContain: []string{"aut-num:", "Cloudflare"},
		},
		{
			name:        "network short",
			path:        "/ui/asn/13335?format=short",
			wantStatus:  200,
			wantCT:      "text/plain",
			wantContain: []string{"AS13335"},
		},
		{
			name:        "ix terminal rich",
			path:        "/ui/ix/20",
			userAgent:   "curl/8.5.0",
			wantStatus:  200,
			wantCT:      "text/plain",
			wantContain: []string{"\x1b[", "DE-CIX"},
		},
		{
			name:        "ix WHOIS",
			path:        "/ui/ix/20?format=whois",
			wantStatus:  200,
			wantCT:      "text/plain",
			wantContain: []string{"DE-CIX"},
		},
		{
			name:        "facility JSON",
			path:        "/ui/fac/30?format=json",
			wantStatus:  200,
			wantCT:      "application/json",
			wantContain: []string{"{", "Equinix"},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			req := httptest.NewRequest(http.MethodGet, tt.path, nil)
			if tt.userAgent != "" {
				req.Header.Set("User-Agent", tt.userAgent)
			}
			rec := httptest.NewRecorder()
			mux.ServeHTTP(rec, req)

			if rec.Code != tt.wantStatus {
				t.Fatalf("status = %d, want %d", rec.Code, tt.wantStatus)
			}
			ct := rec.Header().Get("Content-Type")
			if !strings.HasPrefix(ct, tt.wantCT) {
				t.Fatalf("Content-Type = %q, want prefix %q", ct, tt.wantCT)
			}
			body := rec.Body.String()
			for _, s := range tt.wantContain {
				if !strings.Contains(body, s) {
					t.Errorf("body missing %q (first 500 chars: %s)", s, truncateBody(body, 500))
				}
			}
			for _, s := range tt.wantAbsent {
				if strings.Contains(body, s) {
					t.Errorf("body unexpectedly contains %q", s)
				}
			}
		})
	}
}

func TestKeyboardNav_Integration(t *testing.T) {
	t.Parallel()
	client := testutil.SetupClient(t)
	ctx := t.Context()

	org, err := client.Organization.Create().
		SetID(1).SetName("TestOrg").
		SetCreated(testHandlerTimestamp).SetUpdated(testHandlerTimestamp).
		Save(ctx)
	if err != nil {
		t.Fatalf("creating organization: %v", err)
	}
	_, err = client.Network.Create().
		SetID(10).SetName("Cloudflare").SetAsn(13335).
		SetOrgID(1).SetOrganization(org).
		SetCreated(testHandlerTimestamp).SetUpdated(testHandlerTimestamp).
		Save(ctx)
	if err != nil {
		t.Fatalf("creating network: %v", err)
	}

	h := NewHandler(NewHandlerInput{Client: client})
	mux := http.NewServeMux()
	h.Register(mux)

	// Bookmarked URL with query should render full page with both keyboard nav and ARIA
	req := httptest.NewRequest(http.MethodGet, "/ui/?q=Cloud", nil)
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("expected status 200, got %d", rec.Code)
	}

	body := rec.Body.String()
	checks := []struct {
		want string
		desc string
	}{
		{"/static/ui.js", "behaviour script include (keyboard nav lives there)"},
		{"data-result", "keyboard-nav hook on results"},
		{`id="search-results"`, "results container"},
		{"Cloudflare", "search result content"},
	}
	for _, c := range checks {
		if !strings.Contains(body, c.want) {
			t.Errorf("integration page missing %s (%q)", c.desc, c.want)
		}
	}
}

func TestASNValidation(t *testing.T) {
	t.Parallel()
	mux := newTestMux(t)

	tests := []struct {
		name       string
		path       string
		wantStatus int
	}{
		{name: "overflow ASN", path: "/ui/asn/99999999999", wantStatus: http.StatusBadRequest},
		{name: "exactly 2^32", path: "/ui/asn/4294967296", wantStatus: http.StatusBadRequest},
		{name: "zero ASN", path: "/ui/asn/0", wantStatus: http.StatusBadRequest},
		{name: "negative ASN", path: "/ui/asn/-1", wantStatus: http.StatusBadRequest},
		{name: "non-numeric ASN", path: "/ui/asn/abc", wantStatus: http.StatusBadRequest},
		{name: "compare first ASN overflow", path: "/ui/compare/99999999999/65535", wantStatus: http.StatusBadRequest},
		{name: "compare second ASN overflow", path: "/ui/compare/65535/99999999999", wantStatus: http.StatusBadRequest},
		{name: "compare zero ASN", path: "/ui/compare/0/65535", wantStatus: http.StatusBadRequest},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			req := httptest.NewRequest(http.MethodGet, tt.path, nil)
			rec := httptest.NewRecorder()
			mux.ServeHTTP(rec, req)

			if rec.Code != tt.wantStatus {
				t.Errorf("status = %d, want %d", rec.Code, tt.wantStatus)
			}
		})
	}
}

// TestBadRequestPage_Negotiated checks that a UI URL with an invalid
// ASN gets a 400 in the client's format: the styled page for a browser,
// text for a terminal client, and a problem document for a JSON client.
func TestBadRequestPage_Negotiated(t *testing.T) {
	t.Parallel()
	mux := newTestMux(t)

	tests := []struct {
		name        string
		path        string
		userAgent   string
		accept      string
		contentType string
		want        []string
	}{
		{
			name:        "browser detail",
			path:        "/ui/asn/abc",
			userAgent:   "Mozilla/5.0",
			accept:      "text/html",
			contentType: "text/html; charset=utf-8",
			want:        []string{"<!doctype html>", "Bad request", `Invalid ASN &#34;abc&#34;`, `id="search-form"`},
		},
		{
			name:        "browser compare",
			path:        "/ui/compare/13335/x",
			userAgent:   "Mozilla/5.0",
			accept:      "text/html",
			contentType: "text/html; charset=utf-8",
			want:        []string{"<!doctype html>", "Bad request", `Invalid ASN &#34;x&#34;`},
		},
		{
			name:        "terminal",
			path:        "/ui/asn/abc",
			userAgent:   "curl/8.0",
			contentType: "text/plain; charset=utf-8",
			want:        []string{"400 Bad Request", `Invalid ASN "abc"`},
		},
		{
			name:        "json",
			path:        "/ui/asn/abc?format=json",
			userAgent:   "curl/8.0",
			contentType: "application/json; charset=utf-8",
			want:        []string{`"status": 400`, `Invalid ASN \"abc\"`},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			req := httptest.NewRequest(http.MethodGet, tt.path, nil)
			req.Header.Set("User-Agent", tt.userAgent)
			if tt.accept != "" {
				req.Header.Set("Accept", tt.accept)
			}
			rec := httptest.NewRecorder()
			mux.ServeHTTP(rec, req)
			if rec.Code != http.StatusBadRequest {
				t.Errorf("status = %d, want 400", rec.Code)
			}
			if got := rec.Header().Get("Content-Type"); got != tt.contentType {
				t.Errorf("Content-Type = %q, want %q", got, tt.contentType)
			}
			body := rec.Body.String()
			for _, want := range tt.want {
				if !strings.Contains(body, want) {
					t.Errorf("body has no %q:\n%s", want, truncateBody(body, 600))
				}
			}
		})
	}
}

// TestUIRedirects checks the permanent redirects to the canonical UI
// paths: /ui to /ui/, and a path with a trailing slash to the path
// without it. The query string is kept.
func TestUIRedirects(t *testing.T) {
	t.Parallel()
	mux := newTestMux(t)

	tests := []struct {
		path, location string
	}{
		{"/ui", "/ui/"},
		{"/ui?q=cloudflare", "/ui/?q=cloudflare"},
		{"/ui/asn/13335/", "/ui/asn/13335"},
		{"/ui/about/?format=json", "/ui/about?format=json"},
		{"/ui/compare/13335/15169/", "/ui/compare/13335/15169"},
	}
	for _, tt := range tests {
		req := httptest.NewRequest(http.MethodGet, tt.path, nil)
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, req)
		if rec.Code != http.StatusPermanentRedirect {
			t.Errorf("%s: status = %d, want 308", tt.path, rec.Code)
		}
		if got := rec.Header().Get("Location"); got != tt.location {
			t.Errorf("%s: Location = %q, want %q", tt.path, got, tt.location)
		}
	}
}

func TestWidthParameterCapping(t *testing.T) {
	t.Parallel()
	mux := newTestMux(t)

	tests := []struct {
		name       string
		width      string
		wantStatus int
	}{
		{name: "extreme width", width: "99999", wantStatus: http.StatusOK},
		{name: "max width", width: "500", wantStatus: http.StatusOK},
		{name: "normal width", width: "80", wantStatus: http.StatusOK},
		{name: "zero width ignored", width: "0", wantStatus: http.StatusOK},
		{name: "negative width ignored", width: "-1", wantStatus: http.StatusOK},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			req := httptest.NewRequest(http.MethodGet, "/ui/?format=plain&w="+tt.width, nil)
			req.Header.Set("User-Agent", "curl/8.0")
			rec := httptest.NewRecorder()
			mux.ServeHTTP(rec, req)

			if rec.Code != tt.wantStatus {
				t.Errorf("status = %d, want %d", rec.Code, tt.wantStatus)
			}
		})
	}
}

func TestMaxTerminalWidthConstant(t *testing.T) {
	t.Parallel()
	if maxTerminalWidth != 500 {
		t.Errorf("maxTerminalWidth = %d, want 500", maxTerminalWidth)
	}
}

func TestHandleServerError(t *testing.T) {
	t.Parallel()
	client := testutil.SetupClient(t)
	h := NewHandler(NewHandlerInput{Client: client})

	tests := []struct {
		name     string
		canceled bool
		wantCode int
		wantBody string
	}{
		{name: "live request", wantCode: http.StatusInternalServerError, wantBody: "Server Error"},
		{name: "client canceled", canceled: true, wantCode: statusClientClosedRequest},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			if tt.canceled {
				cancel()
			}
			rec := httptest.NewRecorder()
			req := httptest.NewRequestWithContext(ctx, http.MethodGet, "/ui/500", nil)

			h.handleServerError(rec, req)

			if rec.Code != tt.wantCode {
				t.Fatalf("status = %d, want %d", rec.Code, tt.wantCode)
			}
			body := rec.Body.String()
			if tt.wantBody == "" && body != "" {
				t.Errorf("body = %q, want empty", body)
			}
			if !strings.Contains(body, tt.wantBody) {
				t.Errorf("response body missing %q, got %q", tt.wantBody, body)
			}
		})
	}
}

// TestSearchEndpoint_ClientCanceled checks that a search whose client
// went away (htmx aborts a search that a new keystroke replaces) gets
// 499, not 500: the query fails only because the request context is
// canceled.
func TestSearchEndpoint_ClientCanceled(t *testing.T) {
	t.Parallel()
	mux := newTestMux(t)

	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	req := httptest.NewRequestWithContext(ctx, http.MethodGet, "/ui/search?q=sni", nil)
	req.Header.Set("HX-Request", "true")
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)

	if rec.Code != statusClientClosedRequest {
		t.Fatalf("status = %d, want %d", rec.Code, statusClientClosedRequest)
	}
}

// TestParseASN_Boundary verifies parseASN uses strconv.ParseUint with
// bit size 32, so the parser natively rejects values > 2^32-1 without a
// manual cap. Covers boundary conditions (0, 1, max 32-bit, overflow) and
// several "looks numeric but isn't" rejection cases.
//
// The asserted return type is (uint32, bool) -- a future accidental signature
// flip back to (int, bool) surfaces here as a compile error, not a runtime
// subtle-correctness regression.
func TestParseASN_Boundary(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name    string
		in      string
		wantASN uint32
		wantOK  bool
	}{
		{name: "empty string", in: "", wantASN: 0, wantOK: false},
		{name: "zero rejected", in: "0", wantASN: 0, wantOK: false},
		{name: "one accepted", in: "1", wantASN: 1, wantOK: true},
		{name: "cloudflare 13335", in: "13335", wantASN: 13335, wantOK: true},
		{name: "max 32-bit accepted", in: "4294967295", wantASN: 4294967295, wantOK: true},
		{name: "max 32-bit plus one rejected", in: "4294967296", wantASN: 0, wantOK: false},
		{name: "negative rejected", in: "-1", wantASN: 0, wantOK: false},
		{name: "non-numeric rejected", in: "abc", wantASN: 0, wantOK: false},
		{name: "float rejected", in: "1.5", wantASN: 0, wantOK: false},
		{name: "max 64-bit rejected", in: "18446744073709551615", wantASN: 0, wantOK: false},
		{name: "leading whitespace rejected", in: "  13335", wantASN: 0, wantOK: false},
		{name: "trailing whitespace rejected", in: "13335 ", wantASN: 0, wantOK: false},
		{name: "leading plus rejected", in: "+13335", wantASN: 0, wantOK: false},
		{name: "hex literal rejected", in: "0x3417", wantASN: 0, wantOK: false},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			gotASN, gotOK := parseASN(tt.in)
			if gotASN != tt.wantASN || gotOK != tt.wantOK {
				t.Errorf("parseASN(%q) = (%d, %v), want (%d, %v)",
					tt.in, gotASN, gotOK, tt.wantASN, tt.wantOK)
			}
		})
	}
}

// TestDispatch_DiscoveryLink checks that UI responses carry the
// configured discovery Link header, and none when it is not set.
func TestDispatch_DiscoveryLink(t *testing.T) {
	t.Parallel()
	const link = `</llms.txt>; rel="describedby"`
	client := testutil.SetupClient(t)
	for _, tt := range []struct {
		link string
		want string
	}{
		{link, link},
		{"", ""},
	} {
		mux := http.NewServeMux()
		NewHandler(NewHandlerInput{Client: client, DiscoveryLink: tt.link}).Register(mux)
		for _, path := range []string{"/ui/", "/ui/about"} {
			req := httptest.NewRequest(http.MethodGet, path, nil)
			req.Header.Set("User-Agent", "Mozilla/5.0")
			rec := httptest.NewRecorder()
			mux.ServeHTTP(rec, req)
			if got := rec.Header().Get("Link"); got != tt.want {
				t.Errorf("%s with link %q: Link = %q, want %q", path, tt.link, got, tt.want)
			}
		}
	}
}

// TestHome_CardLinksOpenInBrowser checks that no home page card links
// /mcp, which answers a browser GET with 405, and that the MCP card
// opens the server card.
func TestHome_CardLinksOpenInBrowser(t *testing.T) {
	t.Parallel()
	mux := newTestMux(t)

	req := httptest.NewRequest(http.MethodGet, "/ui/", nil)
	req.Header.Set("User-Agent", "Mozilla/5.0")
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	body := rec.Body.String()
	if strings.Contains(body, `href="/mcp"`) {
		t.Error(`home page links /mcp, which answers GET with 405`)
	}
	if !strings.Contains(body, `href="/.well-known/mcp/server-card.json"`) {
		t.Error("home page does not link the MCP server card")
	}
}
