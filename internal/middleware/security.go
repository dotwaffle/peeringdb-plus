package middleware

import (
	"fmt"
	"net/http"
	"strings"
	"time"
)

// SecurityHeadersInput configures the SecurityHeaders middleware.
type SecurityHeadersInput struct {
	// HSTSMaxAge is the Strict-Transport-Security max-age duration.
	// Zero disables the HSTS header entirely.
	//
	// Production default in cmd/peeringdb-plus is 365 days.
	// Keep this field explicit so tests and non-production deployments
	// can tune or disable HSTS intentionally.
	HSTSMaxAge time.Duration

	// HSTSIncludeSubDomains appends the includeSubDomains directive.
	// See the SecurityHeaders doc comment for the Fly.io shared-suffix
	// caveat on the HSTS rendering.
	HSTSIncludeSubDomains bool

	// FrameOptions is the X-Frame-Options header value, applied ONLY to
	// browser paths (/, /ui/*, /graphql). Empty disables the header.
	// Recommended: "DENY".
	FrameOptions string

	// ContentTypeOptions sets X-Content-Type-Options: nosniff on ALL
	// responses when true. Important on text/plain error responses.
	ContentTypeOptions bool

	// ReferrerPolicy sets the Referrer-Policy response header when non-empty.
	ReferrerPolicy string

	// CrossOriginOpenerPolicy sets Cross-Origin-Opener-Policy when non-empty.
	CrossOriginOpenerPolicy string

	// CrossOriginResourcePolicy sets Cross-Origin-Resource-Policy when non-empty.
	CrossOriginResourcePolicy string

	// PermissionsPolicy sets Permissions-Policy when non-empty. A
	// handler that sets its own value (the entrest docs page) replaces
	// it, because this middleware sets the header before the handler
	// runs.
	PermissionsPolicy string
}

// SecurityHeaders returns middleware that sets HSTS, X-Frame-Options,
// X-Content-Type-Options, Referrer-Policy, the Cross-Origin policies and
// Permissions-Policy. Every header except XFO applies to every
// response; XFO is scoped to browser paths because JSON APIs and gRPC do
// not render in frames.
//
// The HSTS header emits only max-age and includeSubDomains -- the preload
// directive is intentionally omitted because Fly.io .fly.dev is a shared-
// suffix domain. See the project history. Negative locked
// by TestMiddleware_SecurityHeaders_NoPreload.
func SecurityHeaders(in SecurityHeadersInput) func(http.Handler) http.Handler {
	// Build the HSTS value once at factory time -- the inputs are locked
	// at startup and never change per request.
	hstsValue := ""
	if in.HSTSMaxAge > 0 {
		hstsValue = fmt.Sprintf("max-age=%d", int(in.HSTSMaxAge.Seconds()))
		if in.HSTSIncludeSubDomains {
			hstsValue += "; includeSubDomains"
		}
	}
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			h := w.Header()
			if hstsValue != "" {
				h.Set("Strict-Transport-Security", hstsValue)
			}
			if in.ContentTypeOptions {
				h.Set("X-Content-Type-Options", "nosniff")
			}
			if in.FrameOptions != "" && isBrowserPath(r.URL.Path) {
				h.Set("X-Frame-Options", in.FrameOptions)
			}
			if in.ReferrerPolicy != "" {
				h.Set("Referrer-Policy", in.ReferrerPolicy)
			}
			if in.CrossOriginOpenerPolicy != "" {
				h.Set("Cross-Origin-Opener-Policy", in.CrossOriginOpenerPolicy)
			}
			if in.CrossOriginResourcePolicy != "" {
				h.Set("Cross-Origin-Resource-Policy", in.CrossOriginResourcePolicy)
			}
			if in.PermissionsPolicy != "" {
				h.Set("Permissions-Policy", in.PermissionsPolicy)
			}
			next.ServeHTTP(w, r)
		})
	}
}

// isBrowserPath reports whether p is a path that renders as HTML in a
// browser (root discovery, /ui/, /graphql). Used by SecurityHeaders to
// scope X-Frame-Options: JSON APIs and gRPC do not render in frames, so
// XFO on those paths is noise.
func isBrowserPath(p string) bool {
	if p == "/" || p == "/ui" || p == "/graphql" {
		return true
	}
	return strings.HasPrefix(p, "/ui/") || strings.HasPrefix(p, "/graphql/")
}
