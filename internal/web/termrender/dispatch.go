package termrender

import (
	"io"

	"github.com/dotwaffle/peeringdb-plus/internal/web/templates"
)

// RenderPage writes the terminal view for data or shows the page title in a placeholder.
func (r *Renderer) RenderPage(w io.Writer, title string, data any) error {
	switch d := data.(type) {
	case templates.NetworkDetail:
		return r.RenderNetworkDetail(w, d)
	case templates.IXDetail:
		return r.RenderIXDetail(w, d)
	case templates.FacilityDetail:
		return r.RenderFacilityDetail(w, d)
	case templates.OrgDetail:
		return r.RenderOrgDetail(w, d)
	case templates.CampusDetail:
		return r.RenderCampusDetail(w, d)
	case templates.CarrierDetail:
		return r.RenderCarrierDetail(w, d)
	case []templates.SearchGroup:
		return r.RenderSearch(w, d)
	case *templates.CompareData:
		return r.RenderCompare(w, d)
	case templates.AboutPageData:
		return r.RenderAboutPage(w, d.Freshness, d.Privacy, d.Runtime)
	default:
		return r.renderStub(w, title)
	}
}
