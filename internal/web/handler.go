package web

import (
	"cmp"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"strconv"
	"strings"

	"github.com/dotwaffle/peeringdb-plus/ent"
	"github.com/dotwaffle/peeringdb-plus/internal/catalog"
	"github.com/dotwaffle/peeringdb-plus/internal/maptiles"
	"github.com/dotwaffle/peeringdb-plus/internal/privctx"
	"github.com/dotwaffle/peeringdb-plus/internal/web/templates"
)

// parseASN parses and validates an ASN string. Returns the ASN value and true
// if valid (1 <= asn <= 2^32-1). Returns 0 and false for non-numeric, zero,
// negative, or out-of-range values. The 32-bit bit size of ParseUint is the
// single source of truth for the upper bound.
func parseASN(s string) (uint32, bool) {
	asn, err := strconv.ParseUint(s, 10, 32)
	if err != nil || asn < 1 {
		return 0, false
	}
	return uint32(asn), true
}

// invalidASNDetail is the reason on the 400 page for a URL whose ASN
// does not parse.
func invalidASNDetail(s string) string {
	return fmt.Sprintf("Invalid ASN %q: it must be a number from 1 to 4294967295.", s)
}

// Handler serves web UI pages.
type Handler struct {
	client     *ent.Client
	catalog    *catalog.Service
	db         *sql.DB
	searcher   *SearchService
	comparer   *CompareService
	authMode   string       // "authenticated" | "anonymous"
	publicTier privctx.Tier // captured from config.Config.PublicTier at startup
	version    string
	region     string
	mapTiles   maptiles.Config
	// discoveryLink is the Link header value that every UI response
	// carries; empty sends none.
	discoveryLink string
}

// NewHandlerInput configures a web Handler. Client is required; DB may be
// nil for tests that do not exercise the sync-status table. AuthMode and
// PublicTier feed the /ui/about Privacy & Sync section. Version and Region
// feed its optional Application section. When AuthMode is empty, the
// renderer falls back to "anonymous"; when PublicTier is the zero value
// (TierPublic), no override flag is shown.
type NewHandlerInput struct {
	Client     *ent.Client
	DB         *sql.DB
	AuthMode   string
	PublicTier privctx.Tier
	Version    string
	Region     string
	MapTiles   maptiles.Config
	// DiscoveryLink is sent as the Link header of every UI response, so
	// that a client that starts at /ui/ finds the discovery documents.
	DiscoveryLink string
}

// NewHandler creates a web UI handler with integrated search and compare
// services. Diagnostic values are captured at construction and surface on
// /ui/about. The input uses named fields so callers cannot transpose them.
func NewHandler(in NewHandlerInput) *Handler {
	if in.MapTiles.URL == "" {
		in.MapTiles = maptiles.Default()
	}
	return &Handler{
		client:     in.Client,
		catalog:    catalog.NewService(in.Client),
		db:         in.DB,
		searcher:   NewSearchService(in.Client),
		comparer:   NewCompareService(in.Client),
		authMode:   in.AuthMode,
		publicTier: in.PublicTier,
		version:    in.Version,
		region:     in.Region,
		mapTiles:   in.MapTiles,

		discoveryLink: in.DiscoveryLink,
	}
}

// Register mounts web UI routes on the given mux.
// Static assets are served from embedded files at /static/.
// UI pages are served under the /ui/ prefix.
// A single wildcard pattern dispatches all /ui/ paths internally,
// following the pdbcompat handler pattern.
func (h *Handler) Register(mux *http.ServeMux) {
	assets := staticHandler()
	mux.Handle("GET /static/", http.StripPrefix("/static/", assets))

	// Serve favicon.ico at root for browsers that request it directly.
	mux.Handle("GET /favicon.ico", assets)

	mux.HandleFunc("GET /robots.txt", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		_, _ = io.WriteString(w, robotsTxt)
	})

	// ServeMux would redirect /ui to /ui/ with 307, a temporary
	// redirect. The move is permanent, so caches and crawlers can keep
	// it.
	mux.HandleFunc("GET /ui", func(w http.ResponseWriter, r *http.Request) {
		redirectUI(w, r, "")
	})
	mux.HandleFunc("GET /ui/{rest...}", h.dispatch)
}

// redirectUI sends a 308 to /ui/<rest>, with the query string of the
// request.
func redirectUI(w http.ResponseWriter, r *http.Request, rest string) {
	target := "/ui/" + rest
	if r.URL.RawQuery != "" {
		target += "?" + r.URL.RawQuery
	}
	http.Redirect(w, r, target, http.StatusPermanentRedirect) //nolint:gosec // G710: target always starts with /ui/, a same-origin path
}

// aiCrawlers are the user agents of the AI training, search and
// assistant crawlers that robots.txt names.
var aiCrawlers = []string{
	"GPTBot", "OAI-SearchBot", "ChatGPT-User",
	"ClaudeBot", "Claude-SearchBot", "Claude-User", "anthropic-ai",
	"Google-Extended", "Applebot-Extended", "PerplexityBot", "Perplexity-User",
	"CCBot", "Bytespider", "Amazonbot", "meta-externalagent",
}

// robotsTxt allows everything except the htmx fragment endpoints, which
// serve partial HTML that is useless as a search result and doubles
// crawl volume against the detail pages. The AI crawlers get the same
// rules in a group of their own: a crawler reads only the most specific
// group that names it, so the group states the policy for each of them
// and must repeat the rules.
var robotsTxt = func() string {
	const rules = "Allow: /\nDisallow: /ui/fragment/\n"
	var b strings.Builder
	b.WriteString("User-agent: *\n" + rules + "\n")
	b.WriteString("# AI crawlers: the same rules as above.\n")
	for _, agent := range aiCrawlers {
		b.WriteString("User-agent: " + agent + "\n")
	}
	b.WriteString(rules)
	return b.String()
}()

func (h *Handler) dispatch(w http.ResponseWriter, r *http.Request) {
	if h.discoveryLink != "" {
		w.Header().Set("Link", h.discoveryLink)
	}
	rest := r.PathValue("rest")
	// No UI route ends in a slash after /ui/. Without this redirect,
	// /ui/asn/13335/ would fail to parse "13335/" as an ASN.
	if trimmed := strings.TrimRight(rest, "/"); trimmed != rest && trimmed != "" {
		redirectUI(w, r, trimmed)
		return
	}
	switch {
	case rest == "" || rest == "/":
		h.handleHome(w, r)
	case rest == "search":
		h.handleSearch(w, r)
	case strings.HasPrefix(rest, "asn/"):
		h.handleNetworkDetail(w, r, strings.TrimPrefix(rest, "asn/"))
	case strings.HasPrefix(rest, "ix/"):
		h.handleIXDetail(w, r, strings.TrimPrefix(rest, "ix/"))
	case strings.HasPrefix(rest, "fac/"):
		h.handleFacilityDetail(w, r, strings.TrimPrefix(rest, "fac/"))
	case strings.HasPrefix(rest, "org/"):
		h.handleOrgDetail(w, r, strings.TrimPrefix(rest, "org/"))
	case strings.HasPrefix(rest, "campus/"):
		h.handleCampusDetail(w, r, strings.TrimPrefix(rest, "campus/"))
	case strings.HasPrefix(rest, "carrier/"):
		h.handleCarrierDetail(w, r, strings.TrimPrefix(rest, "carrier/"))
	case strings.HasPrefix(rest, "fragment/"):
		h.handleFragment(w, r, strings.TrimPrefix(rest, "fragment/"))
	case rest == "about":
		h.handleAbout(w, r)
	case rest == "compare":
		h.handleCompareForm(w, r)
	case strings.HasPrefix(rest, "compare/"):
		h.handleCompare(w, r, strings.TrimPrefix(rest, "compare/"))
	case rest == "completions/bash":
		h.handleCompletionBash(w, r)
	case rest == "completions/zsh":
		h.handleCompletionZsh(w, r)
	case rest == "completions/search":
		h.handleCompletionSearch(w, r)
	default:
		h.handleNotFound(w, r)
	}
}

// handleHome renders the homepage. Supports ?q= for bookmarked URL search
// results (pre-render results on page load for shared URLs).
func (h *Handler) handleHome(w http.ResponseWriter, r *http.Request) {
	query := r.URL.Query().Get("q")
	var groups []templates.SearchGroup

	if len(strings.TrimSpace(query)) >= 2 {
		results, err := h.searcher.Search(r.Context(), query)
		if err != nil {
			// Mirror handleSearch: a failed search is a server error,
			// not an empty result set silently posing as one.
			slog.Error("homepage search", slog.String("query", query), slog.Any("error", err))
			h.handleServerError(w, r)
			return
		}
		groups = convertToSearchGroups(results)
	}

	page := PageContent{
		Title:       "Home",
		Kind:        KindHome,
		Description: "A fast, read-only mirror of PeeringDB data. Search networks, IXPs, facilities, and more.",
		Canonical:   canonicalURL(r),
		Content:     templates.Home(query, groups),
		Freshness:   h.getFreshness(r.Context()),
	}
	if len(groups) > 0 {
		page.Title = "Search"
		page.Kind = KindEntity
		page.Data = groups
	}
	if err := renderPage(r.Context(), w, r, page); err != nil {
		h.handleServerError(w, r)
	}
}

// handleSearch returns search results as an HTML fragment for htmx partial updates.
// Sets HX-Push-Url header to keep the browser URL in sync with the search query
// and create history entries for back/forward navigation. When a ?type= slug is
// present it dispatches to the per-type "view all" page instead.
func (h *Handler) handleSearch(w http.ResponseWriter, r *http.Request) {
	if r.URL.Query().Get("type") != "" {
		h.handleSearchType(w, r)
		return
	}

	query := r.URL.Query().Get("q")
	var groups []templates.SearchGroup

	if len(strings.TrimSpace(query)) >= 2 {
		results, err := h.searcher.Search(r.Context(), query)
		if err != nil {
			h.handleServerError(w, r)
			return
		}
		groups = convertToSearchGroups(results)
	}

	// Set HX-Push-Url so the browser URL updates to /ui/?q=value
	// and creates a history entry for back/forward navigation.
	// Skip for spotlight overlay requests -- they shouldn't modify browser history.
	if r.URL.Query().Get("spotlight") != "1" {
		if query != "" {
			w.Header().Set("HX-Push-Url", "/ui/?q="+url.QueryEscape(query))
		} else {
			w.Header().Set("HX-Push-Url", "/ui/")
		}
	}

	page := PageContent{
		Title:     "Search",
		Content:   templates.SearchResults(groups, query),
		Data:      groups,
		Freshness: h.getFreshness(r.Context()),
	}
	if err := renderPage(r.Context(), w, r, page); err != nil {
		h.handleServerError(w, r)
	}
}

// handleSearchType serves the per-type "view all" results page and its "Load
// more" pages. An offset > 0 returns a bare htmx fragment (next rows + button);
// offset 0 (or absent) returns the full page. An unknown type slug is a 404.
func (h *Handler) handleSearchType(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	query := q.Get("q")
	slug := q.Get("type")

	// Non-numeric/negative offsets clamp to 0 (the initial page).
	offset, err := strconv.Atoi(q.Get("offset"))
	if err != nil || offset < 0 {
		offset = 0
	}

	res, err := h.searcher.SearchType(r.Context(), SearchTypeInput{
		Query:    query,
		TypeSlug: slug,
		Offset:   offset,
		Limit:    pageSize,
	})
	if err != nil {
		if errors.Is(err, ErrUnknownSearchType) {
			h.handleNotFound(w, r)
			return
		}
		slog.Error("search type", slog.String("type", slug), slog.Any("error", err))
		h.handleServerError(w, r)
		return
	}

	view := templates.SearchTypeView{
		TypeName:    res.TypeName,
		TypeSlug:    res.TypeSlug,
		AccentColor: res.AccentColor,
		Query:       query,
		Total:       res.Total,
		Hits:        searchHitsToResults(res.Hits),
		HasMore:     res.HasMore,
		NextOffset:  offset + len(res.Hits),
	}

	// A "Load more" request (offset > 0) is always an htmx call and wants only
	// the next rows + button fragment, never the full page chrome.
	if offset > 0 {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		if err := templates.SearchTypeMore(view).Render(r.Context(), w); err != nil {
			slog.Error("render search type more", slog.String("type", slug), slog.Any("error", err))
		}
		return
	}

	// Initial page: full layout for browsers, single-group data for terminal/JSON.
	page := PageContent{
		Title:     "Search",
		Content:   templates.SearchTypePage(view),
		Data:      searchTypeViewData(res),
		Freshness: h.getFreshness(r.Context()),
	}
	if err := renderPage(r.Context(), w, r, page); err != nil {
		h.handleServerError(w, r)
	}
}

// searchHitsToResults maps service-layer hits to template result rows.
func searchHitsToResults(hits []SearchHit) []templates.SearchResult {
	out := make([]templates.SearchResult, len(hits))
	for i, h := range hits {
		out[i] = templates.SearchResult{
			Name:      h.Name,
			Country:   h.Country,
			City:      h.City,
			ASN:       h.ASN,
			DetailURL: h.DetailURL,
		}
	}
	return out
}

// searchTypeViewData wraps a single-type result as a one-element SearchGroup
// slice so terminal and JSON clients reuse the existing grouped-search renderer.
func searchTypeViewData(res SearchTypeResult) []templates.SearchGroup {
	if len(res.Hits) == 0 {
		return nil
	}
	return []templates.SearchGroup{{
		TypeName:    res.TypeName,
		TypeSlug:    res.TypeSlug,
		AccentColor: res.AccentColor,
		Results:     searchHitsToResults(res.Hits),
		HasMore:     res.HasMore,
		Total:       res.Total,
	}}
}

func (h *Handler) handleNotFound(w http.ResponseWriter, r *http.Request) {
	page := PageContent{Title: "Not Found", Kind: KindNotFound, Content: templates.NotFoundPage(), Status: http.StatusNotFound}
	if err := renderPage(r.Context(), w, r, page); err != nil {
		http.Error(w, "internal server error", http.StatusInternalServerError)
	}
}

// handleBadRequest renders the styled 400 page for a UI URL whose
// identifier is not valid. Browsers get the page in the layout, and
// terminal and JSON clients get the same reason in their format.
func (h *Handler) handleBadRequest(w http.ResponseWriter, r *http.Request, detail string) {
	page := PageContent{Title: "Bad Request", Kind: KindBadRequest, Detail: detail, Content: templates.BadRequestPage(detail), Status: http.StatusBadRequest}
	if err := renderPage(r.Context(), w, r, page); err != nil {
		http.Error(w, "internal server error", http.StatusInternalServerError)
	}
}

// statusClientClosedRequest is the nginx status for a request that the
// client closed before the response. net/http has no constant for it.
const statusClientClosedRequest = 499

// handleServerError renders a styled 500 error page. When the client
// canceled the request (htmx aborts a search that a new keystroke
// replaces), the query error is a result of the cancellation, so the
// status is 499 with no body: a 500 would count as a server error in the
// request metrics and traces.
func (h *Handler) handleServerError(w http.ResponseWriter, r *http.Request) {
	if errors.Is(r.Context().Err(), context.Canceled) {
		w.WriteHeader(statusClientClosedRequest)
		return
	}
	page := PageContent{Title: "Server Error", Kind: KindServerError, Content: templates.ServerErrorPage(), Status: http.StatusInternalServerError}
	if err := renderPage(r.Context(), w, r, page); err != nil {
		http.Error(w, "internal server error", http.StatusInternalServerError)
	}
}

// convertToSearchGroups converts SearchService results to template-friendly types.
func convertToSearchGroups(results []TypeResult) []templates.SearchGroup {
	groups := make([]templates.SearchGroup, len(results))
	for i, r := range results {
		hits := make([]templates.SearchResult, len(r.Results))
		for j, h := range r.Results {
			hits[j] = templates.SearchResult{
				Name:      h.Name,
				Country:   h.Country,
				City:      h.City,
				ASN:       h.ASN,
				DetailURL: h.DetailURL,
			}
		}
		groups[i] = templates.SearchGroup{
			TypeName:    r.TypeName,
			TypeSlug:    r.TypeSlug,
			AccentColor: r.AccentColor,
			Results:     hits,
			HasMore:     r.HasMore,
			Total:       r.Total,
		}
	}
	return groups
}

// handleCompareForm renders the empty comparison form, optionally pre-filling
// ASN values from query parameters. When both parameters are valid ASNs,
// which is what a submit of the form sends, it redirects with 303 to the
// results path /ui/compare/{asn1}/{asn2}, so the form works without
// JavaScript.
func (h *Handler) handleCompareForm(w http.ResponseWriter, r *http.Request) {
	asn1 := r.URL.Query().Get("asn1")
	asn2 := r.URL.Query().Get("asn2")
	a1, ok1 := parseASN(asn1)
	a2, ok2 := parseASN(asn2)
	if ok1 && ok2 {
		http.Redirect(w, r, fmt.Sprintf("/ui/compare/%d/%d", a1, a2), http.StatusSeeOther) //nolint:gosec // G710: a fixed path with two integers
		return
	}
	page := PageContent{
		Title:       "Compare Networks",
		Description: "Compare two networks' shared IXPs, facilities, and campuses on PeeringDB Plus.",
		Canonical:   canonicalURL(r),
		Content:     templates.CompareFormPage(asn1, asn2),
	}
	if err := renderPage(r.Context(), w, r, page); err != nil {
		h.handleServerError(w, r)
	}
}

// handleCompare handles both /ui/compare/{asn1} (pre-fill form) and
// /ui/compare/{asn1}/{asn2} (show comparison results).
func (h *Handler) handleCompare(w http.ResponseWriter, r *http.Request, path string) {
	parts := strings.SplitN(path, "/", 2)

	asn1, ok := parseASN(parts[0])
	if !ok {
		h.handleBadRequest(w, r, invalidASNDetail(parts[0]))
		return
	}

	// /ui/compare/{asn1} -- show form with first ASN pre-filled.
	if len(parts) == 1 || parts[1] == "" {
		page := PageContent{
			Title:   "Compare Networks",
			Content: templates.CompareFormPage(parts[0], ""),
		}
		if err := renderPage(r.Context(), w, r, page); err != nil {
			h.handleServerError(w, r)
		}
		return
	}

	// /ui/compare/{asn1}/{asn2} -- show results.
	asn2, ok := parseASN(parts[1])
	if !ok {
		h.handleBadRequest(w, r, invalidASNDetail(parts[1]))
		return
	}

	viewMode := cmp.Or(r.URL.Query().Get("view"), "shared")

	data, err := h.comparer.Compare(r.Context(), CompareInput{
		ASN1:     int(asn1),
		ASN2:     int(asn2),
		ViewMode: viewMode,
	})
	if err != nil {
		if ent.IsNotFound(err) {
			h.handleNotFound(w, r)
			return
		}
		slog.Error("compare networks", slog.Int("asn1", int(asn1)), slog.Int("asn2", int(asn2)), slog.Any("error", err))
		h.handleServerError(w, r)
		return
	}

	title := fmt.Sprintf("%s vs %s", data.NetA.Name, data.NetB.Name)
	page := PageContent{
		Title:       title,
		Description: fmt.Sprintf("Shared IXPs, facilities, and campuses between AS%d and AS%d on PeeringDB Plus.", data.NetA.ASN, data.NetB.ASN),
		Canonical:   canonicalURL(r),
		Content:     templates.CompareResultsPage(*data),
		Data:        data,
		Freshness:   h.getFreshness(r.Context()),
		NeedsMap:    true,
		MapTiles:    h.mapTiles,
	}
	if err := renderPage(r.Context(), w, r, page); err != nil {
		slog.Error("render compare", slog.Int("asn1", int(asn1)), slog.Int("asn2", int(asn2)), slog.Any("error", err))
		h.handleServerError(w, r)
	}
}
