package pdbcompat

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"testing"
	"time"

	"github.com/dotwaffle/peeringdb-plus/internal/peeringdb"
	"github.com/dotwaffle/peeringdb-plus/internal/privctx"
	"github.com/dotwaffle/peeringdb-plus/internal/testutil"
)

// setupDepthTestData creates a rich graph of related entities for depth testing.
// Returns the ent client with test data: 1 org with 1 network, 1 facility,
// 1 IX, 1 carrier, 1 campus, and linking entities.
func setupDepthTestData(t *testing.T) (*Handler, *http.ServeMux) {
	t.Helper()
	client := testutil.SetupClient(t)
	ctx := t.Context()
	now := time.Now().Truncate(time.Second).UTC()

	// Create org.
	org, err := client.Organization.Create().
		SetName("Test Org").
		SetAka("TO").
		SetNameLong("Test Organization Inc").
		SetCreated(now).
		SetUpdated(now).
		SetStatus("ok").
		Save(ctx)
	if err != nil {
		t.Fatalf("create org: %v", err)
	}

	// Create network linked to org.
	net, err := client.Network.Create().
		SetName("Test Net").
		SetAsn(65001).
		SetOrganization(org).
		SetCreated(now).
		SetUpdated(now).
		SetStatus("ok").
		Save(ctx)
	if err != nil {
		t.Fatalf("create network: %v", err)
	}

	// Create facility linked to org.
	fac, err := client.Facility.Create().
		SetName("Test Facility").
		SetOrganization(org).
		SetCreated(now).
		SetUpdated(now).
		SetStatus("ok").
		Save(ctx)
	if err != nil {
		t.Fatalf("create facility: %v", err)
	}

	// Create campus linked to org.
	campus, err := client.Campus.Create().
		SetName("Test Campus").
		SetOrganization(org).
		SetCreated(now).
		SetUpdated(now).
		SetStatus("ok").
		Save(ctx)
	if err != nil {
		t.Fatalf("create campus: %v", err)
	}

	// Create carrier linked to org.
	carrier, err := client.Carrier.Create().
		SetName("Test Carrier").
		SetOrganization(org).
		SetCreated(now).
		SetUpdated(now).
		SetStatus("ok").
		Save(ctx)
	if err != nil {
		t.Fatalf("create carrier: %v", err)
	}

	// Create IX linked to org.
	ix, err := client.InternetExchange.Create().
		SetName("Test IX").
		SetOrganization(org).
		SetCreated(now).
		SetUpdated(now).
		SetStatus("ok").
		Save(ctx)
	if err != nil {
		t.Fatalf("create ix: %v", err)
	}

	// Create IXLan linked to IX.
	ixlan, err := client.IxLan.Create().
		SetInternetExchange(ix).
		SetCreated(now).
		SetUpdated(now).
		SetStatus("ok").
		Save(ctx)
	if err != nil {
		t.Fatalf("create ixlan: %v", err)
	}

	// Create POC linked to network.
	_, err = client.Poc.Create().
		SetName("Admin Contact").
		SetRole("Abuse").
		SetNetwork(net).
		SetCreated(now).
		SetUpdated(now).
		SetStatus("ok").
		Save(ctx)
	if err != nil {
		t.Fatalf("create poc: %v", err)
	}

	// Create network facility linking net and fac.
	netfac, err := client.NetworkFacility.Create().
		SetNetwork(net).
		SetFacility(fac).
		SetLocalAsn(65001).
		SetCreated(now).
		SetUpdated(now).
		SetStatus("ok").
		Save(ctx)
	if err != nil {
		t.Fatalf("create netfac: %v", err)
	}

	// Create network ix lan linking net and ixlan.
	_, err = client.NetworkIxLan.Create().
		SetNetwork(net).
		SetIxLan(ixlan).
		SetSpeed(10000).
		SetAsn(65001).
		SetCreated(now).
		SetUpdated(now).
		SetStatus("ok").
		Save(ctx)
	if err != nil {
		t.Fatalf("create netixlan: %v", err)
	}

	// Create ix prefix linked to ixlan.
	_, err = client.IxPrefix.Create().
		SetIxLan(ixlan).
		SetProtocol("IPv4").
		SetPrefix("10.0.0.0/24").
		SetCreated(now).
		SetUpdated(now).
		SetStatus("ok").
		Save(ctx)
	if err != nil {
		t.Fatalf("create ixpfx: %v", err)
	}

	// Create ix facility linking ix and fac.
	_, err = client.IxFacility.Create().
		SetInternetExchange(ix).
		SetFacility(fac).
		SetCreated(now).
		SetUpdated(now).
		SetStatus("ok").
		Save(ctx)
	if err != nil {
		t.Fatalf("create ixfac: %v", err)
	}

	// Create carrier facility linking carrier and fac.
	_, err = client.CarrierFacility.Create().
		SetCarrier(carrier).
		SetFacility(fac).
		SetCreated(now).
		SetUpdated(now).
		SetStatus("ok").
		Save(ctx)
	if err != nil {
		t.Fatalf("create carrierfac: %v", err)
	}

	// Suppress unused variable warnings by using all IDs transitively.
	_ = campus
	_ = netfac

	h := NewHandler(client, 0)
	mux := http.NewServeMux()
	h.Register(mux)
	return h, mux
}

func TestDepth(t *testing.T) {
	t.Parallel()
	_, mux := setupDepthTestData(t)

	// explicit_depth_zero locks the upstream-parity behaviour for an EXPLICIT
	// `?depth=0` override on a detail URL: upstream's
	// `peeringdb_server/serializers.py:prefetch_related` (line 852) returns
	// the bare queryset early when depth<=0, so no `_set` fields are
	// embedded. Mirror MUST honour the same escape hatch.
	t.Run("explicit_depth_zero", func(t *testing.T) {
		t.Parallel()
		// Get first org from list.
		req := httptest.NewRequest(http.MethodGet, "/api/org?limit=1", nil)
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("expected 200, got %d: %s", rec.Code, rec.Body.String())
		}

		var env testEnvelope
		if err := json.Unmarshal(rec.Body.Bytes(), &env); err != nil {
			t.Fatalf("unmarshal: %v", err)
		}
		var items []map[string]any
		if err := json.Unmarshal(env.Data, &items); err != nil {
			t.Fatalf("unmarshal items: %v", err)
		}
		if len(items) == 0 {
			t.Fatal("expected at least 1 org")
		}
		orgID := int(items[0]["id"].(float64))

		// Explicit ?depth=0 must return the bare row (matches upstream
		// 2.83.0 serializers.py:1068-1069 short-circuit).
		detReq := httptest.NewRequest(http.MethodGet, "/api/org/"+itoa(orgID)+"?depth=0", nil)
		detRec := httptest.NewRecorder()
		mux.ServeHTTP(detRec, detReq)
		if detRec.Code != http.StatusOK {
			t.Fatalf("expected 200, got %d: %s", detRec.Code, detRec.Body.String())
		}

		var detEnv testEnvelope
		if err := json.Unmarshal(detRec.Body.Bytes(), &detEnv); err != nil {
			t.Fatalf("unmarshal: %v", err)
		}
		var detItems []map[string]any
		if err := json.Unmarshal(detEnv.Data, &detItems); err != nil {
			t.Fatalf("unmarshal items: %v", err)
		}
		if len(detItems) != 1 {
			t.Fatalf("expected 1 item, got %d", len(detItems))
		}

		obj := detItems[0]
		// explicit ?depth=0: should NOT have _set fields.
		for _, setField := range []string{"net_set", "fac_set", "ix_set", "carrier_set", "campus_set"} {
			if _, ok := obj[setField]; ok {
				t.Errorf("explicit ?depth=0: %q should not be present", setField)
			}
		}
	})

	// default_detail_uses_depth_two locks the upstream-parity behaviour for
	// a bare detail URL with NO `?depth=` query param: upstream's
	// `peeringdb_server/serializers.py:default_depth(is_list=False)` (2.83.0
	// lines 1032-1039) returns 2 for single-object GETs, causing
	// `prefetch_related` (rest.py:774-777) to fire and embed every per-type
	// `_set` collection plus the parent FK objects (`org` for net/fac/ix/
	// carrier/campus). This is the canonical generalisation of commit
	// 0d39654 -- the IX `fac_set` fix at `?depth=2` -- extended to fire on
	// every detail URL regardless of explicit depth.
	t.Run("default_detail_uses_depth_two", func(t *testing.T) {
		t.Parallel()
		// Get first org from list.
		req := httptest.NewRequest(http.MethodGet, "/api/org?limit=1", nil)
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("expected 200, got %d: %s", rec.Code, rec.Body.String())
		}

		var env testEnvelope
		if err := json.Unmarshal(rec.Body.Bytes(), &env); err != nil {
			t.Fatalf("unmarshal: %v", err)
		}
		var items []map[string]any
		if err := json.Unmarshal(env.Data, &items); err != nil {
			t.Fatalf("unmarshal items: %v", err)
		}
		if len(items) == 0 {
			t.Fatal("expected at least 1 org")
		}
		orgID := int(items[0]["id"].(float64))

		// Bare detail URL (no ?depth=): upstream defaults to depth=2,
		// so all _set fields must be embedded.
		detReq := httptest.NewRequest(http.MethodGet, "/api/org/"+itoa(orgID), nil)
		detRec := httptest.NewRecorder()
		mux.ServeHTTP(detRec, detReq)
		if detRec.Code != http.StatusOK {
			t.Fatalf("expected 200, got %d: %s", detRec.Code, detRec.Body.String())
		}

		var detEnv testEnvelope
		if err := json.Unmarshal(detRec.Body.Bytes(), &detEnv); err != nil {
			t.Fatalf("unmarshal: %v", err)
		}
		var detItems []map[string]any
		if err := json.Unmarshal(detEnv.Data, &detItems); err != nil {
			t.Fatalf("unmarshal items: %v", err)
		}
		if len(detItems) != 1 {
			t.Fatalf("expected 1 item, got %d", len(detItems))
		}

		obj := detItems[0]
		for _, setField := range []string{"net_set", "fac_set", "ix_set", "carrier_set", "campus_set"} {
			val, ok := obj[setField]
			if !ok {
				t.Errorf("default detail (depth=2 implicit): %q missing -- upstream embeds it on every bare detail URL", setField)
				continue
			}
			arr, ok := val.([]any)
			if !ok {
				t.Errorf("default detail: %q is not an array", setField)
				continue
			}
			if len(arr) != 1 {
				t.Errorf("default detail: %q expected 1 item, got %d", setField, len(arr))
			}
		}
	})

	// default_detail_net_uses_depth_two extends the same upstream-parity
	// invariant to the Network detail surface: bare /api/net/<id> must
	// embed poc_set, netfac_set, netixlan_set, AND the expanded org
	// object (the four keys this debug session was opened to fix --
	// observed missing on /api/net/15169 against the deployed mirror
	// post-0d39654).
	t.Run("default_detail_net_uses_depth_two", func(t *testing.T) {
		t.Parallel()
		req := httptest.NewRequest(http.MethodGet, "/api/net?limit=1", nil)
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, req)
		var env testEnvelope
		_ = json.Unmarshal(rec.Body.Bytes(), &env)
		var items []map[string]any
		_ = json.Unmarshal(env.Data, &items)
		if len(items) == 0 {
			t.Fatal("expected at least 1 net")
		}
		netID := int(items[0]["id"].(float64))

		detReq := httptest.NewRequest(http.MethodGet, "/api/net/"+itoa(netID), nil)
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
		for _, setField := range []string{"poc_set", "netfac_set", "netixlan_set"} {
			val, ok := obj[setField]
			if !ok {
				t.Errorf("default detail net: %q missing -- upstream embeds on bare URL", setField)
				continue
			}
			if _, ok := val.([]any); !ok {
				t.Errorf("default detail net: %q is not an array", setField)
			}
		}
		orgVal, ok := obj["org"]
		if !ok {
			t.Error("default detail net: expanded org missing -- upstream embeds on bare URL")
		} else if orgObj, ok := orgVal.(map[string]any); !ok {
			t.Error("default detail net: org is not an object")
		} else if _, hasID := orgObj["id"]; !hasID {
			t.Error("default detail net: expanded org missing id field")
		}
	})

	t.Run("two_org", func(t *testing.T) {
		t.Parallel()
		// Get first org at depth=2.
		req := httptest.NewRequest(http.MethodGet, "/api/org?limit=1", nil)
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, req)
		var env testEnvelope
		_ = json.Unmarshal(rec.Body.Bytes(), &env)
		var items []map[string]any
		_ = json.Unmarshal(env.Data, &items)
		orgID := int(items[0]["id"].(float64))

		detReq := httptest.NewRequest(http.MethodGet, "/api/org/"+itoa(orgID)+"?depth=2", nil)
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
		// Should have all _set fields.
		for _, setField := range []string{"net_set", "fac_set", "ix_set", "carrier_set", "campus_set"} {
			val, ok := obj[setField]
			if !ok {
				t.Errorf("depth=2: %q missing", setField)
				continue
			}
			arr, ok := val.([]any)
			if !ok {
				t.Errorf("depth=2: %q is not an array", setField)
				continue
			}
			// We created one of each, so each _set should have 1 item.
			if len(arr) != 1 {
				t.Errorf("depth=2: %q expected 1 item, got %d", setField, len(arr))
			}
		}
	})

	t.Run("two_net", func(t *testing.T) {
		t.Parallel()
		// Get network at depth=2: should have poc_set, netfac_set, netixlan_set
		// and expanded org.
		req := httptest.NewRequest(http.MethodGet, "/api/net?limit=1", nil)
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, req)
		var env testEnvelope
		_ = json.Unmarshal(rec.Body.Bytes(), &env)
		var items []map[string]any
		_ = json.Unmarshal(env.Data, &items)
		netID := int(items[0]["id"].(float64))

		detReq := httptest.NewRequest(http.MethodGet, "/api/net/"+itoa(netID)+"?depth=2", nil)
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

		// Check _set fields.
		for _, setField := range []string{"poc_set", "netfac_set", "netixlan_set"} {
			val, ok := obj[setField]
			if !ok {
				t.Errorf("depth=2: %q missing", setField)
				continue
			}
			arr, ok := val.([]any)
			if !ok {
				t.Errorf("depth=2: %q is not an array", setField)
				continue
			}
			if len(arr) != 1 {
				t.Errorf("depth=2: %q expected 1 item, got %d", setField, len(arr))
			}
		}

		// Check that org is expanded (object, not just org_id).
		orgVal, ok := obj["org"]
		if !ok {
			t.Error("depth=2: expanded org missing")
		} else {
			orgObj, ok := orgVal.(map[string]any)
			if !ok {
				t.Error("depth=2: org is not an object")
			} else if _, hasID := orgObj["id"]; !hasID {
				t.Error("depth=2: expanded org missing id field")
			}
		}
	})

	// two_ix locks the upstream-parity InternetExchange depth=2 shape:
	// upstream PeeringDB's InternetExchangeSerializer
	// (2.83.0 peeringdb_server/serializers.py:4365-4370) emits `fac_set` as a list of
	// expanded Facility objects via nested(FacilitySerializer,
	// through="ixfac_set", getter="facility"). It does NOT emit `ixfac_set`
	// (that surface only appears on the facility-side serializer). Regression
	// guard against the prior divergence where the mirror exposed raw
	// IxFacility join rows under the wrong key.
	t.Run("two_ix", func(t *testing.T) {
		t.Parallel()
		req := httptest.NewRequest(http.MethodGet, "/api/ix?limit=1", nil)
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, req)
		var env testEnvelope
		_ = json.Unmarshal(rec.Body.Bytes(), &env)
		var items []map[string]any
		_ = json.Unmarshal(env.Data, &items)
		if len(items) == 0 {
			t.Fatal("expected at least 1 ix")
		}
		ixID := int(items[0]["id"].(float64))

		detReq := httptest.NewRequest(http.MethodGet, "/api/ix/"+itoa(ixID)+"?depth=2", nil)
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

		// Required _set fields.
		for _, setField := range []string{"ixlan_set", "fac_set"} {
			val, ok := obj[setField]
			if !ok {
				t.Errorf("depth=2: %q missing", setField)
				continue
			}
			arr, ok := val.([]any)
			if !ok {
				t.Errorf("depth=2: %q is not an array", setField)
				continue
			}
			if len(arr) != 1 {
				t.Errorf("depth=2: %q expected 1 item, got %d", setField, len(arr))
			}
		}

		// Upstream parity: ixfac_set MUST NOT appear on the IX surface.
		if _, ok := obj["ixfac_set"]; ok {
			t.Error("depth=2: upstream omits ixfac_set on IX surface; mirror must not expose it")
		}

		// fac_set entries must be expanded Facility objects (not raw join rows).
		// The shape distinction: an IxFacility join row has ix_id+fac_id but no
		// address1/latitude/longitude; a Facility has address1, latitude,
		// longitude (via FacilitySerializer.Meta.fields).
		facSet, _ := obj["fac_set"].([]any)
		if len(facSet) > 0 {
			fac0, ok := facSet[0].(map[string]any)
			if !ok {
				t.Fatal("depth=2: fac_set[0] is not an object")
			}
			for _, expectedField := range []string{"id", "name", "address1", "latitude", "longitude"} {
				if _, has := fac0[expectedField]; !has {
					t.Errorf("depth=2: fac_set[0] missing expected Facility field %q", expectedField)
				}
			}
			// Negative shape check: a raw IxFacility row has ix_id; a Facility does not.
			if _, hasIxID := fac0["ix_id"]; hasIxID {
				t.Error("depth=2: fac_set[0] looks like raw IxFacility row (has ix_id); must be expanded Facility")
			}
		}

		// Check that org is expanded.
		orgVal, ok := obj["org"]
		if !ok {
			t.Error("depth=2: expanded org missing")
		} else if orgObj, ok := orgVal.(map[string]any); !ok {
			t.Error("depth=2: org is not an object")
		} else if _, hasID := orgObj["id"]; !hasID {
			t.Error("depth=2: expanded org missing id field")
		}
	})

	t.Run("empty_sets", func(t *testing.T) {
		t.Parallel()
		// Create an org with no related entities.
		client := testutil.SetupClient(t)
		ctx := t.Context()
		now := time.Now().Truncate(time.Second).UTC()
		org, err := client.Organization.Create().
			SetName("Empty Org").
			SetCreated(now).
			SetUpdated(now).
			SetStatus("ok").
			Save(ctx)
		if err != nil {
			t.Fatalf("create org: %v", err)
		}

		h := NewHandler(client, 0)
		mux := http.NewServeMux()
		h.Register(mux)

		detReq := httptest.NewRequest(http.MethodGet, "/api/org/"+itoa(org.ID)+"?depth=2", nil)
		detRec := httptest.NewRecorder()
		mux.ServeHTTP(detRec, detReq)

		var detEnv testEnvelope
		_ = json.Unmarshal(detRec.Body.Bytes(), &detEnv)
		var detItems []map[string]any
		_ = json.Unmarshal(detEnv.Data, &detItems)

		obj := detItems[0]
		for _, setField := range []string{"net_set", "fac_set", "ix_set", "carrier_set", "campus_set"} {
			val, ok := obj[setField]
			if !ok {
				t.Errorf("empty_sets: %q missing", setField)
				continue
			}
			arr, ok := val.([]any)
			if !ok {
				t.Errorf("empty_sets: %q is not an array", setField)
				continue
			}
			if len(arr) != 0 {
				t.Errorf("empty_sets: %q expected empty array, got %d items", setField, len(arr))
			}
		}
	})

	t.Run("list_depth2_embeds_sets_without_fk_objects", func(t *testing.T) {
		t.Parallel()
		// A list row at depth 2 carries every reverse set as an array
		// and no forward FK object (upstream list_exclude, 2.83.0
		// serializers.py:1286-1290).
		req := httptest.NewRequest(http.MethodGet, "/api/org?depth=2", nil)
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("expected 200, got %d: %s", rec.Code, rec.Body.String())
		}

		var env testEnvelope
		_ = json.Unmarshal(rec.Body.Bytes(), &env)
		var items []map[string]any
		_ = json.Unmarshal(env.Data, &items)
		if len(items) == 0 {
			t.Fatal("expected at least 1 org in list")
		}

		for _, obj := range items {
			for _, setField := range []string{"net_set", "fac_set", "ix_set", "carrier_set", "campus_set"} {
				if _, ok := obj[setField].([]any); !ok {
					t.Errorf("org %v: %q is %T, want an array", obj["id"], setField, obj[setField])
				}
			}
		}
		req = httptest.NewRequest(http.MethodGet, "/api/net?depth=2", nil)
		rec = httptest.NewRecorder()
		mux.ServeHTTP(rec, req)
		_ = json.Unmarshal(rec.Body.Bytes(), &env)
		items = nil
		_ = json.Unmarshal(env.Data, &items)
		if len(items) == 0 {
			t.Fatal("expected at least 1 net in list")
		}
		for _, obj := range items {
			if _, ok := obj["org"]; ok {
				t.Errorf("net %v: list row has the org object", obj["id"])
			}
			if _, ok := obj["netixlan_set"].([]any); !ok {
				t.Errorf("net %v: netixlan_set is %T, want an array", obj["id"], obj["netixlan_set"])
			}
		}
	})

	t.Run("leaf_entity", func(t *testing.T) {
		t.Parallel()
		// netfac at depth=2 should expand FK edges but have no _set fields.
		req := httptest.NewRequest(http.MethodGet, "/api/netfac?limit=1", nil)
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, req)
		var env testEnvelope
		_ = json.Unmarshal(rec.Body.Bytes(), &env)
		var items []map[string]any
		_ = json.Unmarshal(env.Data, &items)
		if len(items) == 0 {
			t.Fatal("expected at least 1 netfac")
		}
		netfacID := int(items[0]["id"].(float64))

		detReq := httptest.NewRequest(http.MethodGet, "/api/netfac/"+itoa(netfacID)+"?depth=2", nil)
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

		// Should have expanded FK edges.
		netVal, ok := obj["net"]
		if !ok {
			t.Error("depth=2 leaf: expanded net missing")
		} else if netObj, ok := netVal.(map[string]any); !ok {
			t.Error("depth=2 leaf: net is not an object")
		} else if _, hasID := netObj["id"]; !hasID {
			t.Error("depth=2 leaf: expanded net missing id field")
		}

		facVal, ok := obj["fac"]
		if !ok {
			t.Error("depth=2 leaf: expanded fac missing")
		} else if facObj, ok := facVal.(map[string]any); !ok {
			t.Error("depth=2 leaf: fac is not an object")
		} else if _, hasID := facObj["id"]; !hasID {
			t.Error("depth=2 leaf: expanded fac missing id field")
		}
	})
}

// TestDepth_DefaultExpansion_RemainingEntities extends depth=2 expansion-shape
// coverage to the eight getters TestDepth's org/net/ix/netfac subtests don't
// reach. Each getXWithDepth in depth.go has DISTINCT edge-loading code
// (different WithX calls and _set keys), so a per-entity bug -- a wrong edge,
// a missing _set, an unexpanded FK -- would otherwise go uncaught. Reuses
// setupDepthTestData, which seeds exactly one row of every type.
func TestDepth_DefaultExpansion_RemainingEntities(t *testing.T) {
	t.Parallel()
	_, mux := setupDepthTestData(t)

	firstID := func(t *testing.T, tag string) int {
		t.Helper()
		req := httptest.NewRequest(http.MethodGet, "/api/"+tag+"?limit=1", nil)
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("list /api/%s: status %d: %s", tag, rec.Code, rec.Body.String())
		}
		var env testEnvelope
		if err := json.Unmarshal(rec.Body.Bytes(), &env); err != nil {
			t.Fatalf("unmarshal list env: %v", err)
		}
		var items []map[string]any
		if err := json.Unmarshal(env.Data, &items); err != nil {
			t.Fatalf("unmarshal list items: %v", err)
		}
		if len(items) == 0 {
			t.Fatalf("no %s rows seeded", tag)
		}
		return int(items[0]["id"].(float64))
	}

	detailAtDepth2 := func(t *testing.T, tag string, id int) map[string]any {
		t.Helper()
		req := httptest.NewRequest(http.MethodGet, "/api/"+tag+"/"+itoa(id)+"?depth=2", nil)
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("detail /api/%s/%d?depth=2: status %d: %s", tag, id, rec.Code, rec.Body.String())
		}
		var env testEnvelope
		if err := json.Unmarshal(rec.Body.Bytes(), &env); err != nil {
			t.Fatalf("unmarshal detail env: %v", err)
		}
		var items []map[string]any
		if err := json.Unmarshal(env.Data, &items); err != nil {
			t.Fatalf("unmarshal detail items: %v", err)
		}
		if len(items) != 1 {
			t.Fatalf("detail /api/%s/%d: expected 1 item, got %d", tag, id, len(items))
		}
		return items[0]
	}

	tests := []struct {
		tag     string
		objKeys []string       // FK edges expanded to objects (each must carry "id")
		sets    map[string]int // _set collection -> expected item count under setupDepthTestData
	}{
		{"carrier", []string{"org"}, map[string]int{"carrierfac_set": 1}},
		// campus has no campus-assigned facility in the fixture (its fac is
		// org-only), so fac_set is the correctly-shaped EMPTY array.
		{"campus", []string{"org"}, map[string]int{"fac_set": 0}},
		{"ixlan", []string{"ix"}, map[string]int{"ixpfx_set": 1, "net_set": 1}},
		{"ixpfx", []string{"ixlan"}, nil},
		{"poc", []string{"net"}, nil},
		{"netixlan", []string{"net", "ixlan"}, nil},
		{"ixfac", []string{"ix", "fac"}, nil},
		{"carrierfac", []string{"carrier", "fac"}, nil},
	}

	for _, tt := range tests {
		t.Run(tt.tag, func(t *testing.T) {
			t.Parallel()
			obj := detailAtDepth2(t, tt.tag, firstID(t, tt.tag))
			for _, k := range tt.objKeys {
				v, ok := obj[k]
				if !ok {
					t.Errorf("depth=2 %s: expanded %q missing", tt.tag, k)
					continue
				}
				o, ok := v.(map[string]any)
				if !ok {
					t.Errorf("depth=2 %s: %q is not an object", tt.tag, k)
					continue
				}
				if _, has := o["id"]; !has {
					t.Errorf("depth=2 %s: expanded %q missing id", tt.tag, k)
				}
			}
			for k, wantLen := range tt.sets {
				v, ok := obj[k]
				if !ok {
					t.Errorf("depth=2 %s: %q set missing", tt.tag, k)
					continue
				}
				arr, ok := v.([]any)
				if !ok {
					t.Errorf("depth=2 %s: %q is not an array", tt.tag, k)
					continue
				}
				if len(arr) != wantLen {
					t.Errorf("depth=2 %s: %q expected %d item(s), got %d", tt.tag, k, wantLen, len(arr))
				}
			}
		})
	}
}

// TestDepth_UpstreamParityShape locks the depth=2 nested-serialization fixes
// that bring single-object detail responses in line with upstream PeeringDB
// (validated against live www.peeringdb.com/api payloads, 2026-06-04):
//  1. nested reverse-set elements drop the parent back-reference FK -- a
//     netixlan embedded under a net carries no net_id;
//  2. an embedded FK object (the `org` on net/ix/fac/...) carries its own
//     reverse relations as bare ID lists, not full objects;
//  3. the Facility serializer does NOT embed netfac/ixfac/carrierfac reverse
//     sets at depth=2 -- it expands only its org and campus FK objects.
func TestDepth_UpstreamParityShape(t *testing.T) {
	t.Parallel()
	_, mux := setupDepthTestData(t)

	firstID := func(t *testing.T, tag string) int {
		t.Helper()
		req := httptest.NewRequest(http.MethodGet, "/api/"+tag+"?limit=1", nil)
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, req)
		var env testEnvelope
		_ = json.Unmarshal(rec.Body.Bytes(), &env)
		var items []map[string]any
		_ = json.Unmarshal(env.Data, &items)
		if len(items) == 0 {
			t.Fatalf("no %s rows", tag)
		}
		return int(items[0]["id"].(float64))
	}
	detail := func(t *testing.T, m *http.ServeMux, tag string, id int) map[string]any {
		t.Helper()
		req := httptest.NewRequest(http.MethodGet, "/api/"+tag+"/"+itoa(id)+"?depth=2", nil)
		rec := httptest.NewRecorder()
		m.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("detail %s/%d: %d: %s", tag, id, rec.Code, rec.Body.String())
		}
		var env testEnvelope
		_ = json.Unmarshal(rec.Body.Bytes(), &env)
		var items []map[string]any
		_ = json.Unmarshal(env.Data, &items)
		if len(items) != 1 {
			t.Fatalf("detail %s/%d: expected 1 item, got %d", tag, id, len(items))
		}
		return items[0]
	}

	t.Run("nested_reverse_set_drops_back_ref_fk", func(t *testing.T) {
		t.Parallel()
		obj := detail(t, mux, "net", firstID(t, "net"))
		for _, sk := range []string{"netixlan_set", "netfac_set", "poc_set"} {
			arr, _ := obj[sk].([]any)
			if len(arr) == 0 {
				t.Errorf("%s empty; cannot verify back-ref strip", sk)
				continue
			}
			if _, has := arr[0].(map[string]any)["net_id"]; has {
				t.Errorf("%s[0] retains net_id; upstream strips the parent back-ref in nested context", sk)
			}
		}
	})

	t.Run("nested_org_sets_are_id_lists", func(t *testing.T) {
		t.Parallel()
		obj := detail(t, mux, "net", firstID(t, "net"))
		org, ok := obj["org"].(map[string]any)
		if !ok {
			t.Fatal("net.org is not an object")
		}
		for _, sk := range []string{"net_set", "fac_set", "ix_set", "carrier_set", "campus_set"} {
			arr, ok := org[sk].([]any)
			if !ok {
				t.Errorf("nested org %s missing or not an array", sk)
				continue
			}
			for _, e := range arr {
				if _, isObj := e.(map[string]any); isObj {
					t.Errorf("nested org %s must be an ID list, found an embedded object", sk)
				}
			}
		}
		if netSet, _ := org["net_set"].([]any); len(netSet) != 1 {
			t.Errorf("nested org net_set: expected 1 id, got %d", len(netSet))
		}
	})

	t.Run("root_org_set_elements_drop_org_id_but_stay_full_objects", func(t *testing.T) {
		t.Parallel()
		obj := detail(t, mux, "org", firstID(t, "org"))
		arr, _ := obj["net_set"].([]any)
		if len(arr) == 0 {
			t.Fatal("org net_set empty")
		}
		el := arr[0].(map[string]any)
		if _, has := el["org_id"]; has {
			t.Error("org.net_set[0] retains org_id; upstream strips the back-ref")
		}
		if _, has := el["asn"]; !has {
			t.Error("org.net_set[0] should remain a full network object (asn missing)")
		}
	})

	t.Run("fac_omits_reverse_sets_expands_org_and_campus", func(t *testing.T) {
		t.Parallel()
		client := testutil.SetupClient(t)
		ctx := t.Context()
		now := time.Now().Truncate(time.Second).UTC()
		org := client.Organization.Create().SetName("FacOrg").SetCreated(now).SetUpdated(now).SetStatus("ok").SaveX(ctx)
		cmp := client.Campus.Create().SetName("FacCampus").SetOrganization(org).SetCreated(now).SetUpdated(now).SetStatus("ok").SaveX(ctx)
		fac := client.Facility.Create().SetName("ParityFac").SetOrganization(org).SetCampus(cmp).SetCreated(now).SetUpdated(now).SetStatus("ok").SaveX(ctx)
		net := client.Network.Create().SetName("N").SetAsn(65010).SetOrganization(org).SetCreated(now).SetUpdated(now).SetStatus("ok").SaveX(ctx)
		ix := client.InternetExchange.Create().SetName("X").SetOrganization(org).SetCreated(now).SetUpdated(now).SetStatus("ok").SaveX(ctx)
		car := client.Carrier.Create().SetName("C").SetOrganization(org).SetCreated(now).SetUpdated(now).SetStatus("ok").SaveX(ctx)
		// Reverse relations upstream does NOT embed on fac at depth=2:
		client.NetworkFacility.Create().SetNetwork(net).SetFacility(fac).SetLocalAsn(65010).SetCreated(now).SetUpdated(now).SetStatus("ok").SaveX(ctx)
		client.IxFacility.Create().SetInternetExchange(ix).SetFacility(fac).SetCreated(now).SetUpdated(now).SetStatus("ok").SaveX(ctx)
		client.CarrierFacility.Create().SetCarrier(car).SetFacility(fac).SetCreated(now).SetUpdated(now).SetStatus("ok").SaveX(ctx)

		h := NewHandler(client, 0)
		m := http.NewServeMux()
		h.Register(m)
		obj := detail(t, m, "fac", fac.ID)

		for _, sk := range []string{"netfac_set", "ixfac_set", "carrierfac_set"} {
			if _, has := obj[sk]; has {
				t.Errorf("fac depth=2 must NOT embed %s (upstream omits it)", sk)
			}
		}
		orgObj, ok := obj["org"].(map[string]any)
		if !ok {
			t.Fatal("fac.org missing or not an object")
		}
		if _, has := orgObj["net_set"]; !has {
			t.Error("fac.org should carry ID-list sets (net_set missing)")
		}
		cmpObj, ok := obj["campus"].(map[string]any)
		if !ok {
			t.Fatal("fac.campus missing or not an object")
		}
		if _, has := cmpObj["fac_set"]; !has {
			t.Error("fac.campus should carry fac_set")
		}
		if _, has := cmpObj["org"]; !has {
			t.Error("fac.campus should expand its org")
		}
	})

	// nested_ix_under_ixlan_carries_id_list_sets: a singular FK object embedded
	// one level down (the `ix` under an ixlan) carries its own reverse relations
	// as bare ID lists, matching upstream's recursive depth budget. (Previously
	// we stopped one level short and rendered it flat -- fixed for parity.)
	t.Run("nested_ix_under_ixlan_carries_id_list_sets", func(t *testing.T) {
		t.Parallel()
		obj := detail(t, mux, "ixlan", firstID(t, "ixlan"))
		ix, ok := obj["ix"].(map[string]any)
		if !ok {
			t.Fatal("ixlan.ix is not an object")
		}
		if _, has := ix["id"]; !has {
			t.Error("ixlan.ix should be an expanded object with id")
		}
		for _, sk := range []string{"ixlan_set", "fac_set"} {
			arr, ok := ix[sk].([]any)
			if !ok {
				t.Errorf("ixlan.ix.%s must be an ID-list array (upstream embeds it)", sk)
				continue
			}
			for _, e := range arr {
				if _, isObj := e.(map[string]any); isObj {
					t.Errorf("ixlan.ix.%s must be an ID list, found an embedded object", sk)
				}
			}
		}
	})
}

// TestDepth_LeafSecondLevelParity locks the depth=2 recursive shape for the
// leaf/join entities: each singular FK object they embed (poc.net,
// netixlan.{net,ixlan}, netfac.{net,fac}, ixfac.{ix,fac}, carrierfac.carrier,
// ixpfx.ixlan) is rendered as a full object carrying its OWN reverse relations
// as bare ID lists plus its own forward FK as a flat object -- exactly as
// upstream's depth budget does (verified against live payloads 2026-06-08).
// Previously these FK objects were rendered flat (no reverse sets), the
// intentional v1.19.3 bounded divergence now removed for full parity.
func TestDepth_LeafSecondLevelParity(t *testing.T) {
	t.Parallel()
	_, mux := setupDepthTestData(t)

	detail := func(t *testing.T, tag string) map[string]any {
		t.Helper()
		lreq := httptest.NewRequest(http.MethodGet, "/api/"+tag+"?limit=1", nil)
		lrec := httptest.NewRecorder()
		mux.ServeHTTP(lrec, lreq)
		var lenv testEnvelope
		_ = json.Unmarshal(lrec.Body.Bytes(), &lenv)
		var litems []map[string]any
		_ = json.Unmarshal(lenv.Data, &litems)
		if len(litems) == 0 {
			t.Fatalf("no %s rows", tag)
		}
		id := int(litems[0]["id"].(float64))
		req := httptest.NewRequest(http.MethodGet, "/api/"+tag+"/"+itoa(id)+"?depth=2", nil)
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("%s detail: %d: %s", tag, rec.Code, rec.Body.String())
		}
		var env testEnvelope
		_ = json.Unmarshal(rec.Body.Bytes(), &env)
		var items []map[string]any
		_ = json.Unmarshal(env.Data, &items)
		return items[0]
	}

	// idListSets asserts obj[fk] is an object whose listed keys are all ID-list
	// arrays (elements are numbers, never embedded objects).
	idListSets := func(t *testing.T, parent map[string]any, fk string, sets ...string) {
		t.Helper()
		o, ok := parent[fk].(map[string]any)
		if !ok {
			t.Fatalf("nested %q is not an object", fk)
		}
		for _, sk := range sets {
			arr, ok := o[sk].([]any)
			if !ok {
				t.Errorf("%s.%s must be an ID-list array (upstream embeds it)", fk, sk)
				continue
			}
			for _, e := range arr {
				if _, isObj := e.(map[string]any); isObj {
					t.Errorf("%s.%s must be an ID list, found an embedded object", fk, sk)
				}
			}
		}
	}
	hasFlatObj := func(t *testing.T, parent map[string]any, fk, sub string) {
		t.Helper()
		o, ok := parent[fk].(map[string]any)
		if !ok {
			t.Fatalf("nested %q is not an object", fk)
		}
		if _, ok := o[sub].(map[string]any); !ok {
			t.Errorf("%s.%s must be an expanded (flat) object", fk, sub)
		}
	}

	t.Run("poc_net", func(t *testing.T) {
		t.Parallel()
		obj := detail(t, "poc")
		idListSets(t, obj, "net", "poc_set", "netfac_set", "netixlan_set")
		hasFlatObj(t, obj, "net", "org")
	})
	t.Run("netixlan_net_and_ixlan", func(t *testing.T) {
		t.Parallel()
		obj := detail(t, "netixlan")
		idListSets(t, obj, "net", "poc_set", "netfac_set", "netixlan_set")
		hasFlatObj(t, obj, "net", "org")
		idListSets(t, obj, "ixlan", "net_set", "ixpfx_set")
		hasFlatObj(t, obj, "ixlan", "ix")
	})
	t.Run("netfac_net_and_fac", func(t *testing.T) {
		t.Parallel()
		obj := detail(t, "netfac")
		idListSets(t, obj, "net", "poc_set", "netfac_set", "netixlan_set")
		hasFlatObj(t, obj, "fac", "org")
	})
	t.Run("ixfac_ix_and_fac", func(t *testing.T) {
		t.Parallel()
		obj := detail(t, "ixfac")
		idListSets(t, obj, "ix", "ixlan_set", "fac_set")
		hasFlatObj(t, obj, "ix", "org")
		hasFlatObj(t, obj, "fac", "org")
	})
	t.Run("carrierfac_carrier", func(t *testing.T) {
		t.Parallel()
		obj := detail(t, "carrierfac")
		idListSets(t, obj, "carrier", "carrierfac_set")
		hasFlatObj(t, obj, "carrier", "org")
	})
	t.Run("ixpfx_ixlan", func(t *testing.T) {
		t.Parallel()
		obj := detail(t, "ixpfx")
		idListSets(t, obj, "ixlan", "net_set", "ixpfx_set")
		hasFlatObj(t, obj, "ixlan", "ix")
	})
}

// TestDepth_IxLanNetSetParity locks the IXLan reverse-relation surface to
// upstream. Upstream IXLanSerializer (2.83.0 serializers.py:4252-4257) exposes ONE
// reverse collection: net_set = nested(NetworkSerializer, through="netixlan_set",
// getter="network") -- a list of flat Network objects reached through the
// netixlan join (one per active join row, no dedup). There is NO netixlan_set
// on the ixlan surface. We previously exposed the raw netixlan join rows under
// netixlan_set and omitted net_set entirely (verified against live payloads).
func TestDepth_IxLanNetSetParity(t *testing.T) {
	t.Parallel()
	_, mux := setupDepthTestData(t)

	req := httptest.NewRequest(http.MethodGet, "/api/ixlan?limit=1", nil)
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	var env testEnvelope
	_ = json.Unmarshal(rec.Body.Bytes(), &env)
	var items []map[string]any
	_ = json.Unmarshal(env.Data, &items)
	if len(items) == 0 {
		t.Fatal("no ixlan rows")
	}
	ixlanID := int(items[0]["id"].(float64))

	detReq := httptest.NewRequest(http.MethodGet, "/api/ixlan/"+itoa(ixlanID)+"?depth=2", nil)
	detRec := httptest.NewRecorder()
	mux.ServeHTTP(detRec, detReq)
	if detRec.Code != http.StatusOK {
		t.Fatalf("ixlan detail: %d: %s", detRec.Code, detRec.Body.String())
	}
	var detEnv testEnvelope
	_ = json.Unmarshal(detRec.Body.Bytes(), &detEnv)
	var detItems []map[string]any
	_ = json.Unmarshal(detEnv.Data, &detItems)
	obj := detItems[0]

	if _, has := obj["netixlan_set"]; has {
		t.Error("ixlan must NOT expose netixlan_set (upstream IXLanSerializer has no such field)")
	}
	arr, ok := obj["net_set"].([]any)
	if !ok {
		t.Fatal("ixlan must expose net_set as an array")
	}
	if len(arr) != 1 {
		t.Fatalf("ixlan net_set: expected 1 network (one netixlan join row), got %d", len(arr))
	}
	el := arr[0].(map[string]any)
	// Element must be a flat Network (NetworkSerializer), not a NetworkIxLan
	// join row: a Network carries asn + info_* but no ipaddr4/speed.
	if _, has := el["asn"]; !has {
		t.Error("ixlan.net_set[0] must be a Network object (asn missing)")
	}
	if _, has := el["ipaddr4"]; has {
		t.Error("ixlan.net_set[0] looks like a raw NetworkIxLan join row (has ipaddr4); must be an expanded Network")
	}
	// The Network's id is the network's, and its asn matches the seeded net.
	if asn, _ := el["asn"].(float64); asn != 65001 {
		t.Errorf("ixlan.net_set[0].asn = %v, want 65001 (the seeded network reached through netixlan)", el["asn"])
	}
}

// TestDepth_FacilityLinkSetOrder locks the order of the three
// facility-link sets: net.netfac_set, ix.fac_set and
// carrier.carrierfac_set sort by facility id, not by link id, at depth=1
// (ID lists) and depth=2 (objects). Upstream's nested prefetch has no
// ORDER BY (2.83.0 serializers.py:1140-1148), and MySQL reads each set
// through the unique (<parent>, facility) index (models.py:3284, :5998,
// :6603). Live /api/net/20?depth=2 returned netfac ids
// [19931,15549,19929,15547,15548] for fac ids [7,64,440,466,1727].
//
// The seeded link ids run opposite to their facility ids, so id order
// and facility order disagree.
func TestDepth_FacilityLinkSetOrder(t *testing.T) {
	t.Parallel()
	client := testutil.SetupClient(t)
	ctx := t.Context()
	now := time.Date(2026, 9, 23, 0, 0, 0, 0, time.UTC)

	client.Organization.Create().SetID(1).SetName("Order Org").
		SetCreated(now).SetUpdated(now).SetStatus("ok").SaveX(ctx)
	client.Network.Create().SetID(1).SetName("Order Net").SetAsn(65001).SetOrgID(1).
		SetCreated(now).SetUpdated(now).SetStatus("ok").SaveX(ctx)
	client.InternetExchange.Create().SetID(1).SetName("Order IX").SetOrgID(1).
		SetCreated(now).SetUpdated(now).SetStatus("ok").SaveX(ctx)
	client.Carrier.Create().SetID(1).SetName("Order Carrier").SetOrgID(1).
		SetCreated(now).SetUpdated(now).SetStatus("ok").SaveX(ctx)

	facIDs := []int{7, 64, 440}     // facility order
	linkIDs := []int{300, 200, 100} // link id of each facility, descending
	for i, facID := range facIDs {
		client.Facility.Create().SetID(facID).SetName(fmt.Sprintf("Fac %d", facID)).SetOrgID(1).
			SetCreated(now).SetUpdated(now).SetStatus("ok").SaveX(ctx)
		client.NetworkFacility.Create().SetID(linkIDs[i]).SetNetID(1).SetFacID(facID).SetLocalAsn(65001).
			SetCreated(now).SetUpdated(now).SetStatus("ok").SaveX(ctx)
		client.IxFacility.Create().SetID(linkIDs[i]).SetIxID(1).SetFacID(facID).
			SetCreated(now).SetUpdated(now).SetStatus("ok").SaveX(ctx)
		client.CarrierFacility.Create().SetID(linkIDs[i]).SetCarrierID(1).SetFacID(facID).
			SetCreated(now).SetUpdated(now).SetStatus("ok").SaveX(ctx)
	}

	h := NewHandler(client, 0)
	mux := http.NewServeMux()
	h.Register(mux)

	// setIDs fetches path and returns the ids of the named set, from an
	// ID list or from expanded objects.
	setIDs := func(t *testing.T, path, set string) []int {
		t.Helper()
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, path, nil))
		if rec.Code != http.StatusOK {
			t.Fatalf("GET %s: %d: %s", path, rec.Code, rec.Body.String())
		}
		var env struct {
			Data []map[string]any `json:"data"`
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &env); err != nil || len(env.Data) != 1 {
			t.Fatalf("GET %s: decode (%v), %d rows", path, err, len(env.Data))
		}
		raw, ok := env.Data[0][set].([]any)
		if !ok {
			t.Fatalf("GET %s: %s missing or not a list", path, set)
		}
		ids := make([]int, 0, len(raw))
		for _, e := range raw {
			switch v := e.(type) {
			case float64:
				ids = append(ids, int(v))
			case map[string]any:
				ids = append(ids, int(v["id"].(float64)))
			default:
				t.Fatalf("GET %s: %s element %T", path, set, e)
			}
		}
		return ids
	}

	tests := []struct {
		path, set string
		want      []int
	}{
		{"/api/net/1?depth=1", "netfac_set", linkIDs},
		{"/api/net/1?depth=2", "netfac_set", linkIDs},
		{"/api/ix/1?depth=1", "fac_set", facIDs},
		{"/api/ix/1?depth=2", "fac_set", facIDs},
		{"/api/carrier/1?depth=1", "carrierfac_set", linkIDs},
		{"/api/carrier/1?depth=2", "carrierfac_set", linkIDs},
	}
	for _, tc := range tests {
		t.Run(tc.path, func(t *testing.T) {
			t.Parallel()
			if got := setIDs(t, tc.path, tc.set); !slices.Equal(got, tc.want) {
				t.Errorf("%s = %v, want %v (facility order)", tc.set, got, tc.want)
			}
		})
	}
}

// TestDepth_BackRefStripParity locks which parent-FK each nested reverse-set
// element keeps vs drops at depth=2, matching upstream's per-serializer
// `exclude=` lists (peeringdb_server/serializers.py, verified against live
// www.peeringdb.com payloads 2026-06-08):
//   - CampusSerializer.fac_set (2.83.0 serializers.py:4784-4788) excludes ["org_id","org"],
//     so a facility nested under a campus KEEPS campus_id and DROPS org_id.
//   - CarrierSerializer.carrierfac_set (2.83.0 serializers.py:2658-2662) excludes ["fac"],
//     so a carrierfac nested under a carrier KEEPS carrier_id.
func TestDepth_BackRefStripParity(t *testing.T) {
	t.Parallel()
	client := testutil.SetupClient(t)
	ctx := t.Context()
	now := time.Now().Truncate(time.Second).UTC()
	org := client.Organization.Create().SetName("BR Org").SetCreated(now).SetUpdated(now).SetStatus("ok").SaveX(ctx)
	cmp := client.Campus.Create().SetName("BR Campus").SetOrganization(org).SetCreated(now).SetUpdated(now).SetStatus("ok").SaveX(ctx)
	// Facility assigned to BOTH the org and the campus, so its serialized form
	// carries org_id and campus_id and we can observe which the nested context drops.
	fac := client.Facility.Create().SetName("BR Fac").SetOrganization(org).SetCampus(cmp).SetCreated(now).SetUpdated(now).SetStatus("ok").SaveX(ctx)
	car := client.Carrier.Create().SetName("BR Carrier").SetOrganization(org).SetCreated(now).SetUpdated(now).SetStatus("ok").SaveX(ctx)
	client.CarrierFacility.Create().SetCarrier(car).SetFacility(fac).SetCreated(now).SetUpdated(now).SetStatus("ok").SaveX(ctx)

	h := NewHandler(client, 0)
	mux := http.NewServeMux()
	h.Register(mux)

	detail := func(t *testing.T, tag string, id int) map[string]any {
		t.Helper()
		req := httptest.NewRequest(http.MethodGet, "/api/"+tag+"/"+itoa(id)+"?depth=2", nil)
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("detail %s/%d: %d: %s", tag, id, rec.Code, rec.Body.String())
		}
		var env testEnvelope
		_ = json.Unmarshal(rec.Body.Bytes(), &env)
		var items []map[string]any
		_ = json.Unmarshal(env.Data, &items)
		if len(items) != 1 {
			t.Fatalf("detail %s/%d: expected 1 item, got %d", tag, id, len(items))
		}
		return items[0]
	}

	t.Run("campus_fac_set_keeps_campus_id_drops_org_id", func(t *testing.T) {
		t.Parallel()
		arr, _ := detail(t, "campus", cmp.ID)["fac_set"].([]any)
		if len(arr) != 1 {
			t.Fatalf("campus fac_set: expected 1 item, got %d", len(arr))
		}
		el := arr[0].(map[string]any)
		if _, has := el["campus_id"]; !has {
			t.Error("campus.fac_set[0] must KEEP campus_id (upstream excludes only org_id/org)")
		}
		if _, has := el["org_id"]; has {
			t.Error("campus.fac_set[0] must DROP org_id (CampusSerializer.fac_set exclude=[\"org_id\",\"org\"])")
		}
	})

	t.Run("carrier_carrierfac_set_keeps_carrier_id", func(t *testing.T) {
		t.Parallel()
		arr, _ := detail(t, "carrier", car.ID)["carrierfac_set"].([]any)
		if len(arr) != 1 {
			t.Fatalf("carrier carrierfac_set: expected 1 item, got %d", len(arr))
		}
		el := arr[0].(map[string]any)
		if _, has := el["carrier_id"]; !has {
			t.Error("carrier.carrierfac_set[0] must KEEP carrier_id (CarrierSerializer.carrierfac_set exclude=[\"fac\"])")
		}
	})
}

// TestDepth_DepthOne locks the real ?depth=1 level, distinct from both depth=0
// (bare row) and depth=2 (fully expanded). Upstream (2.83.0 serializers.py:1032-1039 +
// the recursive prefetch_related budget) renders depth=1 as: forward FK objects
// FLAT (no sets of their own) and reverse _set fields as bare ID lists. The
// mirror previously honoured only ?depth=0/2 and silently coerced depth=1 to 2.
func TestDepth_DepthOne(t *testing.T) {
	t.Parallel()
	_, mux := setupDepthTestData(t)

	firstID := func(t *testing.T, tag string) int {
		t.Helper()
		req := httptest.NewRequest(http.MethodGet, "/api/"+tag+"?limit=1", nil)
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, req)
		var env testEnvelope
		_ = json.Unmarshal(rec.Body.Bytes(), &env)
		var items []map[string]any
		_ = json.Unmarshal(env.Data, &items)
		if len(items) == 0 {
			t.Fatalf("no %s rows", tag)
		}
		return int(items[0]["id"].(float64))
	}
	get := func(t *testing.T, tag string, id int, depthQuery string) map[string]any {
		t.Helper()
		req := httptest.NewRequest(http.MethodGet, "/api/"+tag+"/"+itoa(id)+depthQuery, nil)
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("%s%s: %d: %s", tag, depthQuery, rec.Code, rec.Body.String())
		}
		var env testEnvelope
		_ = json.Unmarshal(rec.Body.Bytes(), &env)
		var items []map[string]any
		_ = json.Unmarshal(env.Data, &items)
		return items[0]
	}
	isIDList := func(v any) bool {
		arr, ok := v.([]any)
		if !ok {
			return false
		}
		for _, e := range arr {
			if _, isObj := e.(map[string]any); isObj {
				return false
			}
		}
		return true
	}

	t.Run("org_reverse_sets_are_id_lists", func(t *testing.T) {
		t.Parallel()
		orgID := firstID(t, "org")
		d0 := get(t, "org", orgID, "?depth=0")
		d1 := get(t, "org", orgID, "?depth=1")
		d2 := get(t, "org", orgID, "?depth=2")
		for _, sk := range []string{"net_set", "fac_set", "ix_set", "carrier_set", "campus_set"} {
			if _, has := d0[sk]; has {
				t.Errorf("org depth=0 must NOT carry %s", sk)
			}
			if !isIDList(d1[sk]) {
				t.Errorf("org depth=1: %s must be an ID list (got %T / objects)", sk, d1[sk])
			}
		}
		// depth=2 keeps full objects -- proves depth=1 != depth=2.
		if arr, _ := d2["net_set"].([]any); len(arr) > 0 {
			if _, isObj := arr[0].(map[string]any); !isObj {
				t.Error("org depth=2 net_set must be full objects (regression: depth=1 and depth=2 collapsed)")
			}
		}
	})

	t.Run("net_fk_flat_sets_are_ids", func(t *testing.T) {
		t.Parallel()
		d1 := get(t, "net", firstID(t, "net"), "?depth=1")
		org, ok := d1["org"].(map[string]any)
		if !ok {
			t.Fatal("net depth=1: org must be a flat object")
		}
		if _, has := org["net_set"]; has {
			t.Error("net depth=1: nested org must be FLAT (no net_set)")
		}
		for _, sk := range []string{"poc_set", "netfac_set", "netixlan_set"} {
			if !isIDList(d1[sk]) {
				t.Errorf("net depth=1: %s must be an ID list", sk)
			}
		}
	})

	t.Run("leaf_fk_flat_no_sets", func(t *testing.T) {
		t.Parallel()
		id := firstID(t, "netixlan")
		d1 := get(t, "netixlan", id, "?depth=1")
		net, ok := d1["net"].(map[string]any)
		if !ok {
			t.Fatal("netixlan depth=1: net must be an object")
		}
		if _, has := net["poc_set"]; has {
			t.Error("netixlan depth=1: net must be FLAT (no poc_set at depth=1)")
		}
		// depth=2 DOES carry the set -- proves the levels differ.
		d2 := get(t, "netixlan", id, "?depth=2")
		if d2net, _ := d2["net"].(map[string]any); d2net != nil {
			if _, has := d2net["poc_set"]; !has {
				t.Error("netixlan depth=2: net must carry poc_set (regression)")
			}
		}
	})

	t.Run("depth_clamped_to_0_4", func(t *testing.T) {
		t.Parallel()
		orgID := firstID(t, "org")
		// depth >= 3 renders the depth=2 shape (full-object sets).
		for _, q := range []string{"?depth=3", "?depth=4", "?depth=99"} {
			arr, _ := get(t, "org", orgID, q)["net_set"].([]any)
			if len(arr) == 0 {
				t.Errorf("org %s: net_set missing", q)
				continue
			}
			if _, isObj := arr[0].(map[string]any); !isObj {
				t.Errorf("org %s: expected depth=2 shape (net_set objects)", q)
			}
		}
		// negative depth floors to 0 (bare row, no sets).
		if _, has := get(t, "org", orgID, "?depth=-1")["net_set"]; has {
			t.Error("org depth=-1 must clamp to 0 (no net_set)")
		}
		// A value that is not an integer is a 400, as upstream
		// (2.83.0 rest.py:520-523), empty included.
		for _, q := range []string{"?depth=foo", "?depth=", "?depth=2&depth=1.5"} {
			req := httptest.NewRequest(http.MethodGet, "/api/org/"+itoa(orgID)+q, nil)
			rec := httptest.NewRecorder()
			mux.ServeHTTP(rec, req)
			if rec.Code != http.StatusBadRequest {
				t.Errorf("org %s: status = %d, want 400", q, rec.Code)
				continue
			}
			if got := decodeTestMetaError(t, rec.Body.Bytes(), "meta"); got != "'depth' needs to be a number" {
				t.Errorf("org %s: meta.error = %q", q, got)
			}
		}
	})
}

// TestDepth_FacCampusNullParity locks upstream's FacilitySerializer.campus
// behaviour: campus is a related field (2.83.0 serializers.py:1963, related_fields
// 2087, list_exclude 2089) -- absent on the bare/list row but present at detail
// depth, emitting `campus: null` for a campus-less facility rather than omitting
// the key. Verified against live www.peeringdb.com payloads (up_fac_d1 carries
// campus; a carrierfac's campus-less fac carries campus:null).
func TestDepth_FacCampusNullParity(t *testing.T) {
	t.Parallel()
	client := testutil.SetupClient(t)
	ctx := t.Context()
	now := time.Now().Truncate(time.Second).UTC()
	org := client.Organization.Create().SetName("CN Org").SetCreated(now).SetUpdated(now).SetStatus("ok").SaveX(ctx)
	// Facility deliberately WITHOUT a campus.
	fac := client.Facility.Create().SetName("CN Fac").SetOrganization(org).SetCreated(now).SetUpdated(now).SetStatus("ok").SaveX(ctx)
	car := client.Carrier.Create().SetName("CN Carrier").SetOrganization(org).SetCreated(now).SetUpdated(now).SetStatus("ok").SaveX(ctx)
	client.CarrierFacility.Create().SetCarrier(car).SetFacility(fac).SetCreated(now).SetUpdated(now).SetStatus("ok").SaveX(ctx)

	h := NewHandler(client, 0)
	mux := http.NewServeMux()
	h.Register(mux)
	get := func(t *testing.T, tag string, id int, depth string) map[string]any {
		t.Helper()
		req := httptest.NewRequest(http.MethodGet, "/api/"+tag+"/"+itoa(id)+"?depth="+depth, nil)
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("%s/%d?depth=%s: %d: %s", tag, id, depth, rec.Code, rec.Body.String())
		}
		var env testEnvelope
		_ = json.Unmarshal(rec.Body.Bytes(), &env)
		var items []map[string]any
		_ = json.Unmarshal(env.Data, &items)
		return items[0]
	}
	assertCampusNull := func(t *testing.T, obj map[string]any, where string) {
		t.Helper()
		v, present := obj["campus"]
		if !present {
			t.Errorf("%s: campus key must be present (upstream emits it at detail depth)", where)
			return
		}
		if v != nil {
			t.Errorf("%s: campus-less facility must emit campus:null, got %T", where, v)
		}
	}

	t.Run("depth0_omits_campus", func(t *testing.T) {
		t.Parallel()
		if _, present := get(t, "fac", fac.ID, "0")["campus"]; present {
			t.Error("fac depth=0 must NOT carry campus (upstream list_exclude)")
		}
	})
	t.Run("depth1_top_level_emits_null", func(t *testing.T) {
		t.Parallel()
		assertCampusNull(t, get(t, "fac", fac.ID, "1"), "fac depth=1")
	})
	t.Run("depth2_top_level_emits_null", func(t *testing.T) {
		t.Parallel()
		assertCampusNull(t, get(t, "fac", fac.ID, "2"), "fac depth=2")
	})
	t.Run("depth2_nested_under_carrierfac_emits_null", func(t *testing.T) {
		t.Parallel()
		cfID := func() int {
			req := httptest.NewRequest(http.MethodGet, "/api/carrierfac?limit=1", nil)
			rec := httptest.NewRecorder()
			mux.ServeHTTP(rec, req)
			var env testEnvelope
			_ = json.Unmarshal(rec.Body.Bytes(), &env)
			var items []map[string]any
			_ = json.Unmarshal(env.Data, &items)
			return int(items[0]["id"].(float64))
		}()
		nestedFac, ok := get(t, "carrierfac", cfID, "2")["fac"].(map[string]any)
		if !ok {
			t.Fatal("carrierfac.fac is not an object")
		}
		assertCampusNull(t, nestedFac, "carrierfac.fac depth=2")
	})
}

// TestDepth_PKStatusMatrix_AllEntities covers root read permissions at every
// depth. PeeringDB PR #2073 denies pending non-campus rows without UPDATE
// permission. Neither mirror privacy tier grants organization membership.
func TestDepth_PKStatusMatrix_AllEntities(t *testing.T) {
	t.Parallel()
	for _, e := range statusMatrixEntities {
		t.Run(e.tag, func(t *testing.T) {
			t.Parallel()
			c := testutil.SetupClient(t)
			seedStatusParentsFor(t, c, e.tag)
			liveIDs := seedStatusMatrixRows(t, c, e.tag, e.live)
			mux := newMuxForOrdering(c)
			pendingCode := http.StatusNotFound
			if e.isCampus {
				pendingCode = http.StatusOK
			}
			cases := []struct{ id, want int }{{902, http.StatusNotFound}, {903, pendingCode}}
			for _, id := range liveIDs {
				cases = append(cases, struct{ id, want int }{id, http.StatusOK})
			}
			for _, tc := range cases {
				queries := []string{"?depth=0", "?depth=1", "?depth=2", ""}
				if tc.id == 903 {
					queries = append(queries, "?since=1&status=pending")
				}
				for _, query := range queries {
					for _, tier := range []privctx.Tier{privctx.TierPublic, privctx.TierUsers} {
						for _, method := range []string{http.MethodGet, http.MethodHead} {
							path := "/api/" + e.tag + "/" + itoa(tc.id) + query
							req := httptest.NewRequestWithContext(privctx.WithTier(t.Context(), tier), method, path, nil)
							rec := httptest.NewRecorder()
							mux.ServeHTTP(rec, req)
							want := tc.want
							// Upstream's ixlan viewset does not allow HEAD.
							if method == http.MethodHead && e.tag == peeringdb.TypeIXLan {
								want = http.StatusMethodNotAllowed
							}
							if rec.Code != want {
								t.Errorf("%s %s tier=%v: got %d, want %d", method, path, tier, rec.Code, want)
							}
							if tc.id == 903 && !e.isCampus {
								missing := httptest.NewRecorder()
								missingPath := "/api/" + e.tag + "/999" + query
								mux.ServeHTTP(missing, httptest.NewRequestWithContext(req.Context(), method, missingPath, nil))
								if rec.Body.String() != missing.Body.String() {
									t.Errorf("%s %s: hidden pending body %q differs from missing body %q", method, path, rec.Body.String(), missing.Body.String())
								}
							}
						}
					}
				}
			}
		})
	}
}

// The root get_object permission check does not filter singular FK objects
// embedded by a serializer. A live network still includes its pending org.
func TestDepth_PendingParentRemainsEmbedded(t *testing.T) {
	t.Parallel()
	c := testutil.SetupClient(t)
	seedStatusParentsFor(t, c, peeringdb.TypeNet)
	seedStatusRow(t, c, peeringdb.TypeNet, 901, "ok")
	c.Organization.UpdateOneID(1).SetStatus("pending").SaveX(t.Context())
	mux := newMuxForOrdering(c)
	for _, depth := range []int{1, 2} {
		t.Run(fmt.Sprintf("depth=%d", depth), func(t *testing.T) {
			path := fmt.Sprintf("/api/net/901?depth=%d", depth)
			rec := httptest.NewRecorder()
			mux.ServeHTTP(rec, httptest.NewRequestWithContext(t.Context(), http.MethodGet, path, nil))
			if rec.Code != http.StatusOK {
				t.Fatalf("%s: status %d, body %s", path, rec.Code, rec.Body.String())
			}
			var envelope struct {
				Data []struct {
					Org struct {
						ID     int    `json:"id"`
						Status string `json:"status"`
					} `json:"org"`
				} `json:"data"`
			}
			if err := json.Unmarshal(rec.Body.Bytes(), &envelope); err != nil {
				t.Fatal(err)
			}
			if len(envelope.Data) != 1 {
				t.Fatalf("got %d rows, want 1", len(envelope.Data))
			}
			if org := envelope.Data[0].Org; org.ID != 1 || org.Status != "pending" {
				t.Errorf("embedded org = %+v, want id=1 status=pending", org)
			}
		})
	}
}

// TestDepth_NotOperationalNetIXLanInSets locks the netixlan live set in the
// depth expansions: a not-operational netixlan is live (2.83.0
// models.py:109-122), so upstream's nested prefetch keeps it
// (serializers.py:1138-1150). It must appear in net.netixlan_set and, via
// its network, in ixlan.net_set at depth 1 (ID lists) and depth 2 (objects).
func TestDepth_NotOperationalNetIXLanInSets(t *testing.T) {
	t.Parallel()
	c := testutil.SetupClient(t)
	ctx := t.Context()
	now := time.Date(2026, 9, 23, 0, 0, 0, 0, time.UTC)

	org := c.Organization.Create().SetName("NotOp Org").SetStatus("ok").
		SetCreated(now).SetUpdated(now).SaveX(ctx)
	netA := c.Network.Create().SetName("NotOp Net A").SetAsn(65101).SetOrganization(org).
		SetStatus("ok").SetCreated(now).SetUpdated(now).SaveX(ctx)
	netB := c.Network.Create().SetName("NotOp Net B").SetAsn(65102).SetOrganization(org).
		SetStatus("ok").SetCreated(now).SetUpdated(now).SaveX(ctx)
	ix := c.InternetExchange.Create().SetName("NotOp IX").SetOrganization(org).
		SetStatus("ok").SetCreated(now).SetUpdated(now).SaveX(ctx)
	lan := c.IxLan.Create().SetInternetExchange(ix).
		SetStatus("ok").SetCreated(now).SetUpdated(now).SaveX(ctx)
	nixlOK := c.NetworkIxLan.Create().SetNetwork(netA).SetIxLan(lan).SetAsn(65101).SetSpeed(1000).
		SetStatus("ok").SetCreated(now).SetUpdated(now).SaveX(ctx)
	nixlNotOpA := c.NetworkIxLan.Create().SetNetwork(netA).SetIxLan(lan).SetAsn(65101).SetSpeed(1000).
		SetOperational(false).SetStatus("not-operational").SetCreated(now).SetUpdated(now).SaveX(ctx)
	// netB reaches the ixlan only through a not-operational row.
	c.NetworkIxLan.Create().SetNetwork(netB).SetIxLan(lan).SetAsn(65102).SetSpeed(1000).
		SetOperational(false).SetStatus("not-operational").SetCreated(now).SetUpdated(now).SaveX(ctx)

	mux := newMuxForOrdering(c)
	cases := []struct {
		path, key string
		want      []int
	}{
		{fmt.Sprintf("/api/net/%d?depth=1", netA.ID), "netixlan_set", []int{nixlOK.ID, nixlNotOpA.ID}},
		{fmt.Sprintf("/api/net/%d?depth=2", netA.ID), "netixlan_set", []int{nixlOK.ID, nixlNotOpA.ID}},
		// net_set keeps one network per netixlan join row (duplicates).
		{fmt.Sprintf("/api/ixlan/%d?depth=1", lan.ID), "net_set", []int{netA.ID, netA.ID, netB.ID}},
		{fmt.Sprintf("/api/ixlan/%d?depth=2", lan.ID), "net_set", []int{netA.ID, netA.ID, netB.ID}},
	}
	for _, tc := range cases {
		t.Run(tc.path+"/"+tc.key, func(t *testing.T) {
			t.Parallel()
			if got := depthSetIDs(t, mux, tc.path, tc.key); !slices.Equal(got, tc.want) {
				t.Errorf("%s %s = %v, want %v", tc.path, tc.key, got, tc.want)
			}
		})
	}
}

// TestToMap_MatchesJSONRoundTrip locks the reflect-based toMap against the
// json.Marshal/Unmarshal round-trip it replaced: marshalling the map must
// produce byte-equivalent wire JSON to marshalling the struct directly,
// including `omitempty` key omission (the privacy-load-bearing
// ixf_ixp_member_list_url case) and pointer/time field rendering.
func TestToMap_MatchesJSONRoundTrip(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)
	asn := 65001
	lat := 51.5

	tests := []struct {
		name string
		in   any
	}{
		{"ixlan redacted url omits key", ixLanResponse{
			ID: 1, IXID: 2, Name: "LAN", RSASN: &asn,
			IXFIXPMemberListURLVisible: "Users",
			IXFIXPMemberListURL:        nil, // redacted -> key absent
			Created:                    now, Updated: now, Status: "ok",
		}},
		{"ixlan public url keeps key", ixLanResponse{
			ID: 1, IXID: 2, Name: "LAN",
			IXFIXPMemberListURLVisible: "Public",
			IXFIXPMemberListURL:        new(new("https://example.com/members")),
			Created:                    now, Updated: now, Status: "ok",
		}},
		{"ixlan admitted empty url keeps key", ixLanResponse{
			ID: 1, IXID: 2, Name: "LAN",
			IXFIXPMemberListURLVisible: "Public",
			IXFIXPMemberListURL:        new(new("")),
			Created:                    now, Updated: now, Status: "ok",
		}},
		{"ixlan admitted null url keeps key with null", ixLanResponse{
			ID: 1, IXID: 2, Name: "LAN",
			IXFIXPMemberListURLVisible: "Public",
			IXFIXPMemberListURL:        new((*string)(nil)),
			Created:                    now, Updated: now, Status: "ok",
		}},
		{"organization with nil and set pointers", peeringdb.Organization{
			ID: 3, Name: "Org", Latitude: &lat, Logo: nil,
			SocialMedia: []peeringdb.SocialMedia{{Service: "website", Identifier: "https://example.com"}},
			Created:     now, Updated: now, Status: "ok",
		}},
		{"network zero values stay present", peeringdb.Network{
			ID: 4, OrgID: 3, Name: "Net", ASN: 65001,
			Created: now, Updated: now, Status: "ok",
		}},
		{"netixlan meta document", peeringdb.NetworkIxLan{
			ID: 5, NetID: 4, IXID: 2, IXLanID: 1, ASN: 65001,
			Meta: map[string]any{
				"planned_status_change": map[string]any{"status": "ok", "date": "2026-11-01"},
				"rfc8950":               true,
			},
			Created: now, Updated: now, Status: "ok",
		}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			direct, err := json.Marshal(tc.in)
			if err != nil {
				t.Fatalf("marshal struct: %v", err)
			}
			viaMap, err := json.Marshal(toMap(tc.in))
			if err != nil {
				t.Fatalf("marshal toMap: %v", err)
			}
			// Key order differs (map iteration); compare decoded shapes.
			var want, got map[string]any
			if err := json.Unmarshal(direct, &want); err != nil {
				t.Fatalf("unmarshal direct: %v", err)
			}
			if err := json.Unmarshal(viaMap, &got); err != nil {
				t.Fatalf("unmarshal viaMap: %v", err)
			}
			if !reflect.DeepEqual(want, got) {
				t.Errorf("toMap wire shape diverges from json round-trip:\n direct=%s\n viaMap=%s", direct, viaMap)
			}
		})
	}
}

// TestDepth_PocSetPrivacy_DIVERGENCE checks visibility on ID lists and objects.
// PeeringDB PR #2073 also filters nested contact IDs by permission. Its shared
// cached ID lists contain Public contacts only, even for authenticated callers.
// Uncached upstream lists use the caller's permissions. The mirror uses its
// local row policy on every query: Public for anonymous callers, Public and
// Users for the Users tier, and never Private. The cached Users-tier difference
// remains intentional; anonymous ID lists no longer differ on this rule.
func TestDepth_PocSetPrivacy_DIVERGENCE(t *testing.T) {
	t.Parallel()
	client := testutil.SetupClient(t)
	ctx := t.Context()
	now := time.Date(2026, 6, 1, 0, 0, 0, 0, time.UTC)

	org, err := client.Organization.Create().
		SetName("Privacy Org").SetCreated(now).SetUpdated(now).SetStatus("ok").
		Save(ctx)
	if err != nil {
		t.Fatalf("create org: %v", err)
	}
	net, err := client.Network.Create().
		SetName("Privacy Net").SetAsn(65010).SetOrganization(org).
		SetCreated(now).SetUpdated(now).SetStatus("ok").
		Save(ctx)
	if err != nil {
		t.Fatalf("create net: %v", err)
	}
	pocIDs := make(map[string]int, 3)
	for _, visible := range []string{"Public", "Users", "Private"} {
		p, err := client.Poc.Create().
			SetName(visible + " Contact").SetRole("Technical").SetVisible(visible).
			SetNetwork(net).SetCreated(now).SetUpdated(now).SetStatus("ok").
			Save(ctx)
		if err != nil {
			t.Fatalf("create %s poc: %v", visible, err)
		}
		pocIDs[visible] = p.ID
	}

	h := NewHandler(client, 0)
	mux := http.NewServeMux()
	h.Register(mux)

	// pocSet returns the poc ids of the poc_set of net at path: the ids
	// of an id list, or the ids of the objects at depth 2. A nil tier
	// leaves the request context unstamped, which fails closed to
	// TierPublic.
	pocSet := func(t *testing.T, tier *privctx.Tier, path string) []int {
		t.Helper()
		var handler http.Handler = mux
		if tier != nil {
			handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				mux.ServeHTTP(w, r.WithContext(privctx.WithTier(r.Context(), *tier)))
			})
		}
		srv := httptest.NewServer(handler)
		t.Cleanup(srv.Close)
		resp, err := http.Get(srv.URL + path) //nolint:noctx // test code, local httptest server
		if err != nil {
			t.Fatalf("GET %s: %v", path, err)
		}
		defer func() { _ = resp.Body.Close() }()
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("GET %s: status %d", path, resp.StatusCode)
		}
		var env struct {
			Data []struct {
				PocSet []json.RawMessage `json:"poc_set"`
			} `json:"data"`
		}
		if err := json.NewDecoder(resp.Body).Decode(&env); err != nil {
			t.Fatalf("decode envelope: %v", err)
		}
		if len(env.Data) != 1 {
			t.Fatalf("GET %s: got %d data rows, want 1", path, len(env.Data))
		}
		ids := make([]int, 0, len(env.Data[0].PocSet))
		for _, raw := range env.Data[0].PocSet {
			var id int
			if err := json.Unmarshal(raw, &id); err != nil {
				var obj struct {
					ID int `json:"id"`
				}
				if err := json.Unmarshal(raw, &obj); err != nil {
					t.Fatalf("GET %s: poc_set element %s: %v", path, raw, err)
				}
				id = obj.ID
			}
			ids = append(ids, id)
		}
		return ids
	}

	users := privctx.TierUsers
	// The detail at depth 1, and a list at depth 1 and 2: a list at
	// depth 1 renders the same id list as the detail.
	for _, path := range []string{
		"/api/net/" + itoa(net.ID) + "?depth=1",
		"/api/net?id=" + itoa(net.ID) + "&depth=1",
		"/api/net?id=" + itoa(net.ID) + "&depth=2",
	} {
		if got, want := pocSet(t, nil, path), []int{pocIDs["Public"]}; !slices.Equal(got, want) {
			t.Errorf("anonymous %s poc_set = %v, want %v (Public poc only)", path, got, want)
		}
		if got, want := pocSet(t, &users, path), []int{pocIDs["Public"], pocIDs["Users"]}; !slices.Equal(got, want) {
			t.Errorf("users-tier %s poc_set = %v, want %v (Public and Users pocs, never Private)", path, got, want)
		}
	}
}
