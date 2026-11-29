package termrender

import (
	"bytes"
	"strings"
	"testing"

	"github.com/dotwaffle/peeringdb-plus/internal/web/templates"
)

func TestRenderPageDispatch(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name    string
		data    any
		wantSub string // substring expected in output
	}{
		{
			name:    "NetworkDetail dispatches to network renderer",
			data:    templates.NetworkDetail{Name: "TestNet", ASN: 64496},
			wantSub: "TestNet",
		},
		{
			name:    "IXDetail dispatches to IX renderer",
			data:    templates.IXDetail{Name: "TestIX"},
			wantSub: "TestIX",
		},
		{
			name:    "FacilityDetail dispatches to facility renderer",
			data:    templates.FacilityDetail{Name: "TestFac"},
			wantSub: "TestFac",
		},
		{
			name:    "OrgDetail dispatches to org renderer",
			data:    templates.OrgDetail{Name: "TestOrg"},
			wantSub: "TestOrg",
		},
		{
			name:    "CampusDetail dispatches to campus renderer",
			data:    templates.CampusDetail{Name: "TestCampus"},
			wantSub: "TestCampus",
		},
		{
			name:    "CarrierDetail dispatches to carrier renderer",
			data:    templates.CarrierDetail{Name: "TestCarrier"},
			wantSub: "TestCarrier",
		},
		{
			name: "SearchGroup slice dispatches to search renderer",
			data: []templates.SearchGroup{
				{TypeName: "Networks", HasMore: false, Results: []templates.SearchResult{{Name: "SearchHit"}}},
			},
			wantSub: "SearchHit",
		},
		{
			name:    "comparison",
			data:    emptyCompareData,
			wantSub: "Network A",
		},
		{
			name:    "about",
			data:    templates.AboutPageData{Runtime: templates.RuntimeInfo{Region: "test-region"}},
			wantSub: "test-region",
		},
		{
			name:    "unknown type falls back to stub",
			data:    42,
			wantSub: "Stub Title\n\nDetailed terminal view coming in a future update.",
		},
		{
			name:    "nil data falls back to stub",
			data:    nil,
			wantSub: "Stub Title\n\nDetailed terminal view coming in a future update.",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			r := NewRenderer(ModePlain, true)
			var buf bytes.Buffer
			err := r.RenderPage(&buf, "Stub Title", tt.data)
			if err != nil {
				t.Fatalf("RenderPage() error: %v", err)
			}
			output := buf.String()
			if !strings.Contains(output, tt.wantSub) {
				t.Errorf("RenderPage() output missing %q, got:\n%s", tt.wantSub, output)
			}
		})
	}
}
