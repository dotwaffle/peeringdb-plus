package sync_test

import (
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"golang.org/x/time/rate"

	"github.com/dotwaffle/peeringdb-plus/internal/peeringdb"
	"github.com/dotwaffle/peeringdb-plus/internal/sync"
	"github.com/dotwaffle/peeringdb-plus/internal/testutil"
)

// TestFKFilter_NetworkIxLan_NullsSideFKOnMiss is the regression guard for
// the NetworkIxLan side-FK null-on-miss behavior. The side FKs (net_side_id,
// ix_side_id) are upstream-declared as `null=True, on_delete=SET_NULL`.
// Previously the worker would drop the entire NetworkIxLan row when either
// side FK pointed at a missing facility. Now the row survives,
// the side FK is nulled in place, and an orphan is recorded with
// action="null".
func TestFKFilter_NetworkIxLan_NullsSideFKOnMiss(t *testing.T) {
	t.Parallel()

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		typeName := strings.TrimPrefix(r.URL.Path, "/api/")
		// Suppress backfill (cap=0 in worker config below) -- the test
		// asserts the SET_NULL contract, not the backfill recovery
		// path.
		if r.URL.Query().Get("id__in") != "" {
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"meta":{},"data":[]}`))
			return
		}
		skip := r.URL.Query().Get("skip")
		if skip != "" && skip != "0" {
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"meta":{},"data":[]}`))
			return
		}

		var data json.RawMessage
		switch typeName {
		case "org":
			data = mustJSON([]any{map[string]any{
				"id": 1, "name": "Org1", "aka": "", "name_long": "",
				"website": "", "social_media": []any{}, "notes": "",
				"address1": "", "address2": "", "city": "", "state": "", "country": "US",
				"zipcode": "", "suite": "", "floor": "",
				"created": "2026-04-01T00:00:00Z", "updated": "2026-04-01T00:00:00Z",
				"status": "ok",
			}})
		case "net":
			data = mustJSON([]any{map[string]any{
				"id": 1, "org_id": 1, "name": "N1", "aka": "", "name_long": "",
				"website": "", "social_media": []any{}, "asn": 65001,
				"looking_glass": "", "route_server": "", "irr_as_set": "",
				"info_type": "", "info_types": []any{},
				"info_traffic": "", "info_ratio": "", "info_scope": "",
				"info_unicast": true, "info_multicast": false, "info_ipv6": true,
				"info_never_via_route_servers": false, "notes": "",
				"policy_url": "", "policy_general": "", "policy_locations": "",
				"policy_ratio": false, "policy_contracts": "", "allow_ixp_update": false,
				"ix_count": 0, "fac_count": 0,
				"created": "2026-04-01T00:00:00Z", "updated": "2026-04-01T00:00:00Z",
				"status": "ok",
			}})
		case "ix":
			data = mustJSON([]any{sideFKIX()})
		case "ixlan":
			data = mustJSON([]any{sideFKIXLan()})
		case "netixlan":
			// netixlan referencing missing fac 999 in net_side_id.
			data = mustJSON([]any{sideFKNetIxLan(999)})
		default:
			data = json.RawMessage(`[]`)
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"meta":{},"data":`))
		_, _ = w.Write(data)
		_, _ = w.Write([]byte(`}`))
	}))
	defer server.Close()

	client, db := testutil.SetupClientWithDB(t)
	pdbClient := peeringdb.NewClient(server.URL, slog.Default())
	pdbClient.SetRateLimit(rate.NewLimiter(rate.Inf, 1))
	pdbClient.SetRetryBaseDelay(0)

	if err := sync.InitStatusTable(t.Context(), db); err != nil {
		t.Fatalf("init: %v", err)
	}
	w := sync.NewWorker(pdbClient, client, db, sync.WorkerConfig{
		FKBackfillMaxRequestsPerCycle: 0, // disable backfill -- test SET_NULL only
	}, slog.Default())

	if err := w.Sync(t.Context(), "full"); err != nil {
		t.Fatalf("sync: %v", err)
	}

	// netixlan 10 must SURVIVE (the row is NOT dropped).
	got, err := client.NetworkIxLan.Get(t.Context(), 10)
	if err != nil {
		t.Fatalf("netixlan 10 missing -- drop behavior leaked: %v", err)
	}
	// net_side_id should now be NULL (NetSideID is *int; nil means NULL).
	if got.NetSideID != nil {
		t.Errorf("net_side_id = %d, want nil (SET_NULL contract violated)", *got.NetSideID)
	}
	// ix_side_id was already nil in the fixture and should remain nil.
	if got.IxSideID != nil {
		t.Errorf("ix_side_id = %d, want nil", *got.IxSideID)
	}
}

// sideFKIX returns ix 1 of org 1 for the side-FK tests.
func sideFKIX() map[string]any {
	return map[string]any{
		"id": 1, "org_id": 1, "name": "IX1", "aka": "", "name_long": "",
		"city": "", "country": "US", "region_continent": "",
		"media": "Ethernet", "notes": "",
		"proto_unicast": true, "proto_multicast": false, "proto_ipv6": true,
		"website": "", "social_media": []any{}, "url_stats": "",
		"tech_email": "", "tech_phone": "",
		"policy_email": "", "policy_phone": "",
		"sales_email": "", "sales_phone": "",
		"net_count": 0, "fac_count": 0, "ixf_net_count": 0,
		"ixf_last_import": nil, "ixf_import_request": nil,
		"ixf_import_request_status": "",
		"service_level":             "", "terms": "",
		"created": "2026-04-01T00:00:00Z", "updated": "2026-04-01T00:00:00Z",
		"status": "ok",
	}
}

// sideFKIXLan returns ixlan 1 of ix 1 for the side-FK tests.
func sideFKIXLan() map[string]any {
	return map[string]any{
		"id": 1, "ix_id": 1, "name": "L1", "descr": "",
		"mtu": 9000, "dot1q_support": false, "rs_asn": 65500,
		"arp_sponge": nil, "ixf_ixp_member_list_url_visible": "Public",
		"ixf_ixp_import_enabled": true,
		"created":                "2026-04-01T00:00:00Z", "updated": "2026-04-01T00:00:00Z",
		"status": "ok",
	}
}

// sideFKNetIxLan returns netixlan 10 of net 1 on ixlan 1, with
// net_side_id set to netSideID and no ix_side_id.
func sideFKNetIxLan(netSideID int) map[string]any {
	return map[string]any{
		"id": 10, "net_id": 1, "ix_id": 1, "ixlan_id": 1,
		"name": "", "notes": "", "speed": 10000, "asn": 65001,
		"ipaddr4": "192.0.2.1", "ipaddr6": nil,
		"is_rs_peer": false, "bfd_support": false, "operational": true,
		"net_side_id": netSideID, "ix_side_id": nil,
		"created": "2026-04-01T00:00:00Z", "updated": "2026-04-01T00:00:00Z",
		"status": "ok",
	}
}

// TestFKFilter_NetworkIxLan_BackfillsSideFK locks the backfill step of
// nullOptionalFK for the side FKs. The side FKs are not in the netixlan
// fkRefs, so the per-row path is their only backfill. With backfill on,
// a missing side facility is fetched with one
// /api/fac?since=1&id__in= request, and net_side_id keeps its value.
// TestFKFilter_NetworkIxLan_NullsSideFKOnMiss runs with backfill off.
func TestFKFilter_NetworkIxLan_BackfillsSideFK(t *testing.T) {
	t.Parallel()

	rec := newBatchedFetchRecorder()
	server := newBatchedTestServer(t, rec,
		map[string][]json.RawMessage{
			"org":      {orgJSON(1, "Org1", "ok")},
			"net":      {mustJSON(makeMinimalNet(1, 1))},
			"ix":       {mustJSON(sideFKIX())},
			"ixlan":    {mustJSON(sideFKIXLan())},
			"netixlan": {mustJSON(sideFKNetIxLan(999))},
		},
		map[string]func(int) json.RawMessage{
			"fac": func(id int) json.RawMessage { return mustJSON(makeMinimalFac(id, 1)) },
		},
	)
	t.Cleanup(server.Close)

	client, log := fullSyncWithDebugLog(t, server.URL, 5)

	_, _, byType := rec.snapshot()
	if want := []string{"999"}; !slices.Equal(byType["fac"], want) {
		t.Errorf("fac backfill requests = %q, want %q", byType["fac"], want)
	}
	got, err := client.NetworkIxLan.Get(t.Context(), 10)
	if err != nil {
		t.Fatalf("netixlan 10: %v", err)
	}
	if got.NetSideID == nil || *got.NetSideID != 999 {
		t.Errorf("net_side_id = %v, want 999 (backfill recovered fac 999)", got.NetSideID)
	}
	if _, err := client.Facility.Get(t.Context(), 999); err != nil {
		t.Errorf("fac 999: %v (want it stored by backfill)", err)
	}
	if strings.Contains(log, `msg="fk orphan" child_type=netixlan`) {
		t.Errorf("netixlan orphan recorded, want none, log:\n%s", log)
	}
}
