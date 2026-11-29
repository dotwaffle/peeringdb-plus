package termrender

import (
	"io"
	"strings"

	"github.com/dotwaffle/peeringdb-plus/internal/web/templates"
)

// RenderAboutPage renders the About page as terminal output with project info,
// data freshness, the Privacy & Sync section, and a list of
// API endpoints. The Privacy & Sync section is placed between Data Age and
// API Endpoints so operators see the auth posture adjacent to the
// freshness signal.
func (r *Renderer) RenderAboutPage(
	w io.Writer,
	data templates.DataFreshness,
	privacy templates.PrivacySync,
	runtimeInfo templates.RuntimeInfo,
) error {
	var buf strings.Builder
	buf.Grow(700)

	buf.WriteString(StyleHeading.Render("PeeringDB Plus"))
	buf.WriteString("\n\n")

	writeKV(&buf, "Description", styledVal("Read-only PeeringDB mirror with a web UI and PeeringDB-compatible, REST, GraphQL, ConnectRPC, and MCP interfaces"), labelWidth)

	if data.Available {
		writeKV(&buf, "Last Sync", styledVal(data.LastSyncAt.Format("2006-01-02 15:04:05 UTC")), labelWidth)
		writeKV(&buf, "Data Age", styledVal(data.Age.String()), labelWidth)
	} else {
		writeKV(&buf, "Last Sync", StyleMuted.Render("No sync data available"), labelWidth)
	}

	// Privacy & Sync section.
	buf.WriteString("\n")
	buf.WriteString(StyleHeading.Render("Privacy & Sync"))
	buf.WriteString("\n")
	writeKV(&buf, "PeeringDB Access", styledVal(privacy.AuthMode), labelWidth)

	tierValue := privacy.PublicTier
	if privacy.OverrideActive {
		// Override indicator. The "! " prefix is part of the value
		// string (not a styled glyph) so PlainMode and ANSI-stripped
		// output still carry the signal -- no silent escalation.
		tierValue = "! " + tierValue
	}
	writeKV(&buf, "Public Tier", styledVal(tierValue), labelWidth)
	if privacy.PublicTierExplanation != "" {
		buf.WriteString(StyleMuted.Render(privacy.PublicTierExplanation))
		buf.WriteString("\n")
	}

	if runtimeInfo.Version != "" || runtimeInfo.Region != "" {
		buf.WriteString("\n")
		buf.WriteString(StyleHeading.Render("Application"))
		buf.WriteString("\n")
		if runtimeInfo.Version != "" {
			writeKV(&buf, "Version", styledVal(runtimeInfo.Version), labelWidth)
		}
		if runtimeInfo.Region != "" {
			writeKV(&buf, "Serving Region", styledVal(runtimeInfo.Region), labelWidth)
		}
	}

	buf.WriteString("\n")
	buf.WriteString(StyleHeading.Render("API Endpoints"))
	buf.WriteString("\n")
	writeKV(&buf, "Web UI", styledVal("/ui/"), labelWidth)
	writeKV(&buf, "GraphQL", styledVal("/graphql"), labelWidth)
	writeKV(&buf, "REST", styledVal("/rest/v1/"), labelWidth)
	writeKV(&buf, "PeeringDB API", styledVal("/api/"), labelWidth)
	writeKV(&buf, "ConnectRPC", styledVal("/peeringdb.v1.*/"), labelWidth)
	writeKV(&buf, "MCP", styledVal("/mcp"), labelWidth)
	writeKV(&buf, "Agent Skill", styledVal("/skills/peeringdb-plus.zip"), labelWidth)

	buf.WriteString("\n")
	buf.WriteString(StyleMuted.Render("Use ?format=json for structured data."))
	buf.WriteString("\n")

	return r.Write(w, buf.String())
}
