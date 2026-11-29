package pdbcompat

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/dotwaffle/peeringdb-plus/ent"
	"github.com/dotwaffle/peeringdb-plus/ent/schematypes"
	"github.com/dotwaffle/peeringdb-plus/internal/peeringdb"
	"github.com/dotwaffle/peeringdb-plus/internal/privctx"
)

func TestSerializerNetworkFromEnt(t *testing.T) {
	t.Parallel()

	orgID := 42
	infoPfx4 := 1000
	infoPfx6 := 200
	statusDash := "https://status.example.com"
	rirStatus := "ALLOCATED"
	rirUpdated := time.Date(2025, 6, 15, 0, 0, 0, 0, time.UTC)
	logo := "https://example.com/logo.png"
	nixUpdated := time.Date(2025, 7, 1, 0, 0, 0, 0, time.UTC)
	nfacUpdated := time.Date(2025, 7, 2, 0, 0, 0, 0, time.UTC)
	pocUpdated := time.Date(2025, 7, 3, 0, 0, 0, 0, time.UTC)
	now := time.Date(2025, 1, 1, 0, 0, 0, 0, time.UTC)

	entNet := &ent.Network{
		ID:                       13335,
		OrgID:                    &orgID,
		Name:                     "Cloudflare, Inc.",
		Aka:                      "Cloudflare",
		NameLong:                 "Cloudflare, Inc. - Global Network",
		Website:                  "https://cloudflare.com",
		SocialMedia:              []schematypes.SocialMedia{{Service: "twitter", Identifier: "@cloudflare"}},
		Asn:                      13335,
		LookingGlass:             "https://lg.cloudflare.com",
		RouteServer:              "",
		IrrAsSet:                 "AS-CLOUDFLARE",
		InfoType:                 "Content",
		InfoTypes:                []string{"Content"},
		InfoPrefixes4:            &infoPfx4,
		InfoPrefixes6:            &infoPfx6,
		InfoTraffic:              "100+ Tbps",
		InfoRatio:                "Mostly Outbound",
		InfoScope:                "Global",
		InfoUnicast:              true,
		InfoMulticast:            false,
		InfoIpv6:                 true,
		InfoNeverViaRouteServers: false,
		Notes:                    "Test notes",
		PolicyURL:                "https://cloudflare.com/peering",
		PolicyGeneral:            "Open",
		PolicyLocations:          "Required - US",
		PolicyRatio:              false,
		PolicyContracts:          "Not Required",
		AllowIxpUpdate:           true,
		StatusDashboard:          &statusDash,
		RirStatus:                &rirStatus,
		RirStatusUpdated:         &rirUpdated,
		Logo:                     &logo,
		IxCount:                  300,
		FacCount:                 200,
		NetixlanUpdated:          &nixUpdated,
		NetfacUpdated:            &nfacUpdated,
		PocUpdated:               &pocUpdated,
		Created:                  now,
		Updated:                  now,
		Status:                   "ok",
	}

	got := networkFromEnt(entNet)

	// Verify key field mappings.
	if got.ID != 13335 {
		t.Errorf("ID = %d, want 13335", got.ID)
	}
	if got.OrgID != 42 {
		t.Errorf("OrgID = %d, want 42", got.OrgID)
	}
	if got.ASN != 13335 {
		t.Errorf("ASN = %d, want 13335", got.ASN)
	}
	if got.Name != "Cloudflare, Inc." {
		t.Errorf("Name = %q, want %q", got.Name, "Cloudflare, Inc.")
	}
	if got.IRRASSet != "AS-CLOUDFLARE" {
		t.Errorf("IRRASSet = %q, want %q", got.IRRASSet, "AS-CLOUDFLARE")
	}
	if got.InfoUnicast != true {
		t.Errorf("InfoUnicast = %v, want true", got.InfoUnicast)
	}
	if got.InfoIPv6 != true {
		t.Errorf("InfoIPv6 = %v, want true", got.InfoIPv6)
	}
	if got.InfoNeverViaRouteServer != false {
		t.Errorf("InfoNeverViaRouteServer = %v, want false", got.InfoNeverViaRouteServer)
	}
	if got.IXCount != 300 {
		t.Errorf("IXCount = %d, want 300", got.IXCount)
	}
	if len(got.SocialMedia) != 1 || got.SocialMedia[0].Service != "twitter" {
		t.Errorf("SocialMedia = %v, want [{twitter @cloudflare}]", got.SocialMedia)
	}
	if *got.InfoPrefixes4 != 1000 {
		t.Errorf("InfoPrefixes4 = %v, want 1000", got.InfoPrefixes4)
	}
	if *got.StatusDashboard != statusDash {
		t.Errorf("StatusDashboard = %v, want %q", got.StatusDashboard, statusDash)
	}

	// Verify JSON marshaling includes all fields (no omitempty gaps).
	data, err := json.Marshal(got)
	if err != nil {
		t.Fatalf("json.Marshal: %v", err)
	}

	var m map[string]any
	if err := json.Unmarshal(data, &m); err != nil {
		t.Fatalf("json.Unmarshal: %v", err)
	}

	// These fields MUST be present in JSON output, including zero values.
	requiredFields := []string{
		"id", "org_id", "name", "aka", "name_long", "website", "social_media",
		"asn", "looking_glass", "route_server", "irr_as_set", "info_type",
		"info_types", "info_prefixes4", "info_prefixes6", "info_traffic",
		"info_ratio", "info_scope", "info_unicast", "info_multicast", "info_ipv6",
		"info_never_via_route_servers", "notes", "policy_url", "policy_general",
		"policy_locations", "policy_ratio", "policy_contracts", "allow_ixp_update",
		"status_dashboard", "rir_status", "rir_status_updated", "logo",
		"ix_count", "fac_count", "netixlan_updated", "netfac_updated",
		"poc_updated", "created", "updated", "status",
	}
	for _, f := range requiredFields {
		if _, ok := m[f]; !ok {
			t.Errorf("JSON missing required field %q", f)
		}
	}
}

func TestSerializerOrganizationFromEnt(t *testing.T) {
	t.Parallel()

	now := time.Date(2025, 1, 1, 0, 0, 0, 0, time.UTC)
	lat := 37.7749
	lng := -122.4194

	entOrg := &ent.Organization{
		ID:          1,
		Name:        "Test Org",
		Aka:         "TO",
		NameLong:    "Test Organization LLC",
		Website:     "https://testorg.com",
		SocialMedia: []schematypes.SocialMedia{},
		Notes:       "",
		Logo:        nil,
		Address1:    "123 Main St",
		Address2:    "",
		City:        "San Francisco",
		State:       "CA",
		Country:     "US",
		Zipcode:     "94105",
		Suite:       "",
		Floor:       "",
		Latitude:    &lat,
		Longitude:   &lng,
		Created:     now,
		Updated:     now,
		Status:      "ok",
	}

	got := organizationFromEnt(entOrg)

	if got.ID != 1 {
		t.Errorf("ID = %d, want 1", got.ID)
	}
	if got.Name != "Test Org" {
		t.Errorf("Name = %q, want %q", got.Name, "Test Org")
	}
	if got.City != "San Francisco" {
		t.Errorf("City = %q, want %q", got.City, "San Francisco")
	}
	if *got.Latitude != 37.7749 {
		t.Errorf("Latitude = %v, want 37.7749", *got.Latitude)
	}
	if got.Logo != nil {
		t.Errorf("Logo = %v, want nil", got.Logo)
	}

	// Verify JSON has all fields present.
	data, err := json.Marshal(got)
	if err != nil {
		t.Fatalf("json.Marshal: %v", err)
	}
	var m map[string]any
	if err := json.Unmarshal(data, &m); err != nil {
		t.Fatalf("json.Unmarshal: %v", err)
	}

	requiredFields := []string{
		"id", "name", "aka", "name_long", "website", "social_media",
		"notes", "address1", "address2", "city", "state", "country",
		"zipcode", "suite", "floor", "latitude", "longitude",
		"created", "updated", "status",
	}
	for _, f := range requiredFields {
		if _, ok := m[f]; !ok {
			t.Errorf("JSON missing required field %q", f)
		}
	}

	// Verify empty string fields are present (not omitted).
	if v, ok := m["aka"]; !ok {
		t.Errorf("JSON missing field 'aka'")
	} else if v != "TO" {
		t.Errorf("aka = %v, want %q", v, "TO")
	}
}

func TestSerializerNetworkZeroValues(t *testing.T) {
	t.Parallel()

	// Network with nil optional fields -- derefInt should return 0.
	now := time.Date(2025, 1, 1, 0, 0, 0, 0, time.UTC)
	entNet := &ent.Network{
		ID:      1,
		OrgID:   nil, // nil pointer
		Name:    "Test",
		Asn:     64512,
		Created: now,
		Updated: now,
		Status:  "ok",
	}

	got := networkFromEnt(entNet)

	if got.OrgID != 0 {
		t.Errorf("OrgID with nil pointer = %d, want 0", got.OrgID)
	}
	if got.InfoPrefixes4 != nil {
		t.Errorf("InfoPrefixes4 should be nil, got %v", got.InfoPrefixes4)
	}
}

func TestSerializerNetworkJSON_OrgIDFieldName(t *testing.T) {
	t.Parallel()

	orgID := 42
	now := time.Date(2025, 1, 1, 0, 0, 0, 0, time.UTC)
	entNet := &ent.Network{
		ID:      1,
		OrgID:   &orgID,
		Name:    "Test",
		Asn:     64512,
		Created: now,
		Updated: now,
		Status:  "ok",
	}

	got := networkFromEnt(entNet)
	data, err := json.Marshal(got)
	if err != nil {
		t.Fatalf("json.Marshal: %v", err)
	}

	var m map[string]any
	if err := json.Unmarshal(data, &m); err != nil {
		t.Fatalf("json.Unmarshal: %v", err)
	}

	// Must be "org_id", not "org".
	if _, ok := m["org_id"]; !ok {
		t.Error("JSON must contain 'org_id' field, not 'org'")
	}
	if _, ok := m["org"]; ok {
		t.Error("JSON must not contain 'org' field (should be 'org_id')")
	}
}

// TestIxPrefixFromEnt_NoNotesKey asserts that the serialized IxPrefix wire
// shape does NOT contain a "notes" key -- the field is dropped
// from the ent schema AND from the ixpfx wire structs to match
// upstream PeeringDB's /api/ixpfx response shape exactly.
//
// The test marshals the ixPrefixFromEnt output of a zero ent row (the
// output path that the pdbcompat handler funnels through) and the
// peeringdb.IxPrefix sync struct, and confirms that neither JSON has a
// "notes" key. A green test here means the /api/ixpfx response is
// shape-parity with upstream.
func TestIxPrefixFromEnt_NoNotesKey(t *testing.T) {
	t.Parallel()

	for name, v := range map[string]any{
		"ixPrefixFromEnt":    ixPrefixFromEnt(&ent.IxPrefix{}),
		"peeringdb.IxPrefix": peeringdb.IxPrefix{},
	} {
		data, err := json.Marshal(v)
		if err != nil {
			t.Fatalf("%s: json.Marshal: %v", name, err)
		}
		var m map[string]json.RawMessage
		if err := json.Unmarshal(data, &m); err != nil {
			t.Fatalf("%s: json.Unmarshal: %v", name, err)
		}
		if _, ok := m["notes"]; ok {
			t.Errorf("%s JSON output must NOT contain \"notes\" key; got keys=%v", name, keys(m))
		}
	}
}

// TestOrganizationJSON_NoCountKeys asserts that the peeringdb.Organization
// wire shape does NOT contain "fac_count" or "net_count" keys -- these
// ent schema fields are dropped as schema-only vestigials that were
// never in the wire struct (already clean; this test regression-locks that
// state so a future re-add of those keys would fail loudly).
func TestOrganizationJSON_NoCountKeys(t *testing.T) {
	t.Parallel()

	got := peeringdb.Organization{}
	data, err := json.Marshal(got)
	if err != nil {
		t.Fatalf("json.Marshal: %v", err)
	}
	var m map[string]json.RawMessage
	if err := json.Unmarshal(data, &m); err != nil {
		t.Fatalf("json.Unmarshal: %v", err)
	}
	for _, forbidden := range []string{"fac_count", "net_count"} {
		if _, ok := m[forbidden]; ok {
			t.Errorf("peeringdb.Organization JSON output must NOT contain %q key; got keys=%v", forbidden, keys(m))
		}
	}
}

// keys returns the sorted key set of a JSON-decoded map, useful for
// diagnostic output in failing assertions.
func keys(m map[string]json.RawMessage) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	return out
}

// TestSerializerAllTypesCompile ensures all 13 serializer functions compile
// and are callable.
func TestSerializerAllTypesCompile(t *testing.T) {
	t.Parallel()

	now := time.Date(2025, 1, 1, 0, 0, 0, 0, time.UTC)

	// Verify each function exists and returns the correct type.
	_ = organizationFromEnt(&ent.Organization{Created: now, Updated: now})
	_ = networkFromEnt(&ent.Network{Created: now, Updated: now})
	_ = facilityFromEnt(&ent.Facility{Created: now, Updated: now})
	_ = internetExchangeFromEnt(&ent.InternetExchange{Created: now, Updated: now})
	_ = pocFromEnt(&ent.Poc{Created: now, Updated: now})
	_ = ixLanFromEnt(context.Background(), &ent.IxLan{Created: now, Updated: now})
	_ = ixPrefixFromEnt(&ent.IxPrefix{Created: now, Updated: now})
	_ = networkIxLanFromEnt(&ent.NetworkIxLan{Created: now, Updated: now})
	_ = networkFacilityFromEnt(&ent.NetworkFacility{Created: now, Updated: now})
	_ = ixFacilityFromEnt(&ent.IxFacility{Created: now, Updated: now})
	_ = carrierFromEnt(&ent.Carrier{Created: now, Updated: now})
	_ = carrierFacilityFromEnt(&ent.CarrierFacility{Created: now, Updated: now})
	_ = campusFromEnt(&ent.Campus{Created: now, Updated: now})

	// Verify slice mappers compile.
	_ = organizationsFromEnt(nil)
	_ = networksFromEnt(nil)
	_ = facilitiesFromEnt(nil)
	_ = internetExchangesFromEnt(nil)
	_ = pocsFromEnt(nil)
	_ = ixLansFromEnt(context.Background(), nil)
	_ = ixPrefixesFromEnt(nil)
	_ = networkIxLansFromEnt(nil)
	_ = networkFacilitiesFromEnt(nil)
	_ = ixFacilitiesFromEnt(nil)
	_ = carriersFromEnt(nil)
	_ = carrierFacilitiesFromEnt(nil)
	_ = campusesFromEnt(nil)
}

// TestSerializerSocialMediaConversion verifies schematypes.SocialMedia to
// peeringdb.SocialMedia conversion. The value type was moved from
// ent/schema to ent/schematypes to break an import cycle introduced by
// the Poc Policy(); the conversion itself is unchanged.
func TestSerializerSocialMediaConversion(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name  string
		input []schematypes.SocialMedia
		want  []peeringdb.SocialMedia
	}{
		{
			name:  "nil input returns empty slice",
			input: nil,
			want:  []peeringdb.SocialMedia{},
		},
		{
			name:  "empty slice returns empty slice",
			input: []schematypes.SocialMedia{},
			want:  []peeringdb.SocialMedia{},
		},
		{
			name: "single entry",
			input: []schematypes.SocialMedia{
				{Service: "twitter", Identifier: "@test"},
			},
			want: []peeringdb.SocialMedia{
				{Service: "twitter", Identifier: "@test"},
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			got := socialMediaFromSchema(tt.input)
			if len(got) != len(tt.want) {
				t.Errorf("len = %d, want %d", len(got), len(tt.want))
				return
			}
			for i := range got {
				if got[i] != tt.want[i] {
					t.Errorf("[%d] = %v, want %v", i, got[i], tt.want[i])
				}
			}
		})
	}
}

// TestIxLanFromEnt_FieldPrivacy is the unit-level field-privacy contract for the
// pdbcompat serializer. Field-level redaction of
// ixf_ixp_member_list_url lives in the per-surface serializers; this
// test locks the pdbcompat surface.
//
// The omit flag of privfield.Redact decides if the key is present. A
// caller that has the permission gets the key also when the stored value
// is empty, as upstream does: its applicator deletes the key only when
// the permission is missing (2.83.0 permissions.py:344-353). An admitted
// NULL value renders null (DRF renders None as null), and "" renders "".
//
// The full 5-surface E2E lives in cmd/peeringdb-plus/field_privacy_e2e_test.go
// (TestE2E_FieldLevel_IxlanURL_*); this test is the fast per-package gate.
func TestIxLanFromEnt_FieldPrivacy(t *testing.T) {
	t.Parallel()

	const url = "https://example.test/ix/100/members.json"
	now := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)

	anon := context.Background() // un-stamped → TierPublic (fail-closed)
	users := privctx.WithTier(context.Background(), privctx.TierUsers)

	tests := []struct {
		name    string
		ctx     context.Context
		visible string
		stored  *string
		wantKey bool
	}{
		{"public anon url", anon, "Public", new(url), true},
		{"public anon empty", anon, "Public", new(""), true},
		{"public anon null", anon, "Public", nil, true},
		{"public users empty", users, "Public", new(""), true},
		{"users anon url", anon, "Users", new(url), false},
		{"users anon empty", anon, "Users", new(""), false},
		{"users anon null", anon, "Users", nil, false},
		{"users users url", users, "Users", new(url), true},
		{"users users empty", users, "Users", new(""), true},
		{"users users null", users, "Users", nil, true},
		{"private users url", users, "Private", new(url), false},
		{"private anon empty", anon, "Private", new(""), false},
		{"private users null", users, "Private", nil, false},
		{"unknown visible fails closed", users, "", new(url), false},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			row := &ent.IxLan{
				ID:                         100,
				IxfIxpMemberListURLVisible: tc.visible,
				IxfIxpMemberListURL:        tc.stored,
				Created:                    now,
				Updated:                    now,
			}
			out := ixLanFromEnt(tc.ctx, row)
			if out.IXFIXPMemberListURLVisible != tc.visible {
				t.Errorf("_visible = %q, want %q", out.IXFIXPMemberListURLVisible, tc.visible)
			}

			b, err := json.Marshal(out)
			if err != nil {
				t.Fatalf("marshal: %v", err)
			}
			var m map[string]any
			if err := json.Unmarshal(b, &m); err != nil {
				t.Fatalf("unmarshal: %v", err)
			}
			if _, ok := m["ixf_ixp_member_list_url_visible"]; !ok {
				t.Errorf("_visible key missing, want it on every row; body=%s", b)
			}
			got, present := m["ixf_ixp_member_list_url"]
			if present != tc.wantKey {
				t.Fatalf("url key present = %v, want %v; body=%s", present, tc.wantKey, b)
			}
			if !tc.wantKey {
				return
			}
			if tc.stored == nil {
				if got != nil {
					t.Errorf("url = %#v, want null", got)
				}
			} else if got != *tc.stored {
				t.Errorf("url = %#v, want %q", got, *tc.stored)
			}
		})
	}
}

// TestSerializer_DeprecatedConstants locks the two deprecated fields that
// upstream renders as constants whatever the stored value is: ix media is
// "Ethernet" (2.83.0 serializers.py:4497-4500) and ixlan dot1q_support is
// false (serializers.py:4304-4307).
func TestSerializer_DeprecatedConstants(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)

	ix := internetExchangeFromEnt(&ent.InternetExchange{Media: "Fiber", Created: now, Updated: now})
	if ix.Media != "Ethernet" {
		t.Errorf("ix media = %q, want %q", ix.Media, "Ethernet")
	}
	lan := ixLanFromEnt(context.Background(), &ent.IxLan{Dot1qSupport: true, Created: now, Updated: now})
	if lan.Dot1QSupport {
		t.Error("ixlan dot1q_support = true, want false")
	}
}

// TestSerializer_NetInfoTypesList locks info_types as a JSON list. The
// upstream column is non-null, and the serializer renders [] for an empty
// value (2.83.0 serializers.py:3947-3960). A row without a stored value
// renders [], not null.
func TestSerializer_NetInfoTypesList(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)

	for _, tc := range []struct {
		name string
		in   []string
		want string
	}{
		{"nil", nil, `[]`},
		{"empty", []string{}, `[]`},
		{"values", []string{"Content", "NSP"}, `["Content","NSP"]`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			b, err := json.Marshal(networkFromEnt(&ent.Network{InfoTypes: tc.in, Created: now, Updated: now}))
			if err != nil {
				t.Fatalf("marshal: %v", err)
			}
			var m map[string]json.RawMessage
			if err := json.Unmarshal(b, &m); err != nil {
				t.Fatalf("unmarshal: %v", err)
			}
			if got := string(m["info_types"]); got != tc.want {
				t.Errorf("info_types = %s, want %s", got, tc.want)
			}
		})
	}
}
