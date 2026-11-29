package grpcserver

import (
	"errors"
	"fmt"
	"math"
	"slices"
	"strings"
	"testing"
	"time"

	"connectrpc.com/connect/v2"
	"entgo.io/ent/dialect"
	"entgo.io/ent/dialect/sql"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/reflect/protoreflect"

	pb "github.com/dotwaffle/peeringdb-plus/gen/peeringdb/v1"
)

// testReq is a synthetic proto-shaped request used exclusively by the
// generic filter-layer tests. It deliberately avoids importing pb types
// so that filter.go remains verified in isolation from entity wiring.
type testReq struct {
	ID    *int64
	Name  *string
	Flag  *bool
	Ratio *float64
	Since *time.Time
}

// sqlitePredSQL applies a predicate closure to a fresh sqlite3-dialect
// selector and returns the rendered WHERE clause plus any positional args.
// Used by the predicate builder tests to assert the produced SQL fragment
// references the expected field name. sql.Selector parameterizes literal
// values, so assertions on concrete values should check the args slice,
// not the SQL string.
func sqlitePredSQL(t *testing.T, field string, pred func(*sql.Selector)) (string, []any) {
	t.Helper()
	if pred == nil {
		t.Fatal("predicate closure is nil")
	}
	sel := sql.Dialect(dialect.SQLite).Select("*").From(sql.Table("t"))
	pred(sel)
	q, args := sel.Query()
	if !strings.Contains(q, field) {
		t.Errorf("rendered query %q does not mention field %q", q, field)
	}
	return q, args
}

func TestEqFilter_NilPointerReturnsNilNilPredicate(t *testing.T) {
	t.Parallel()

	fn := eqFilter(func(r *testReq) *int64 { return r.ID }, fieldEQInt("id"))
	req := &testReq{} // ID is nil
	pred, err := fn(req)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if pred != nil {
		t.Error("expected nil predicate when extractor returns nil pointer")
	}
}

func TestEqFilter_NonNilPointerReturnsPredicate(t *testing.T) {
	t.Parallel()

	fn := eqFilter(func(r *testReq) *int64 { return r.ID }, fieldEQInt("id"))
	id := int64(42)
	req := &testReq{ID: &id}
	pred, err := fn(req)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if pred == nil {
		t.Fatal("expected non-nil predicate when extractor returns non-nil pointer")
	}
	_, args := sqlitePredSQL(t, "id", pred)
	if len(args) != 1 {
		t.Fatalf("args = %v, want exactly one positional arg", args)
	}
	// fieldEQInt truncates int64 → int at the sql layer.
	if got, ok := args[0].(int); !ok || got != 42 {
		t.Errorf("args[0] = %v (%T), want int(42)", args[0], args[0])
	}
}

func TestValidatingFilter_NilPointerSkipsValidator(t *testing.T) {
	t.Parallel()

	calls := 0
	validate := func(int64) error {
		calls++
		return errors.New("should not be called")
	}
	fn := validatingFilter("id", func(r *testReq) *int64 { return r.ID }, validate, fieldEQInt("id"))
	pred, err := fn(&testReq{}) // ID nil
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if pred != nil {
		t.Error("expected nil predicate")
	}
	if calls != 0 {
		t.Errorf("validator called %d times, want 0", calls)
	}
}

func TestValidatingFilter_ValidatorErrorWrappedAsInvalidArgument(t *testing.T) {
	t.Parallel()

	fn := validatingFilter("testfield",
		func(r *testReq) *int64 { return r.ID },
		func(int64) error { return errors.New("boom") },
		fieldEQInt("id"))

	id := int64(1)
	pred, err := fn(&testReq{ID: &id})
	if err == nil {
		t.Fatal("expected error, got nil")
	}
	if pred != nil {
		t.Error("expected nil predicate on validation failure")
	}
	if code := connect.CodeOf(err); code != connect.CodeInvalidArgument {
		t.Errorf("error code = %v, want %v", code, connect.CodeInvalidArgument)
	}
	msg := err.Error()
	// Format is "invalid filter: <name> <validator_err>" -- matches the
	// earlier per-entity error strings so existing grpcserver_test.go
	// containsStr assertions stay green without test modification.
	if !strings.Contains(msg, "invalid filter: testfield ") {
		t.Errorf("error %q does not contain the filter name prefix", msg)
	}
	if !strings.Contains(msg, "boom") {
		t.Errorf("error %q does not contain the underlying validator message", msg)
	}
}

func TestValidatingFilter_ValidatorSuccessCallsPredicate(t *testing.T) {
	t.Parallel()

	predCalls := 0
	pred := func(v int64) func(*sql.Selector) {
		predCalls++
		return fieldEQInt("id")(v)
	}
	fn := validatingFilter("id",
		func(r *testReq) *int64 { return r.ID },
		func(int64) error { return nil },
		pred)

	id := int64(7)
	got, err := fn(&testReq{ID: &id})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if got == nil {
		t.Fatal("expected non-nil predicate")
	}
	if predCalls != 1 {
		t.Errorf("predicate constructor called %d times, want 1", predCalls)
	}
}

func TestApplyFilters_EmptySlice(t *testing.T) {
	t.Parallel()

	req := &testReq{}

	predsNil, err := applyFilters(req, nil)
	if err != nil {
		t.Fatalf("applyFilters(nil): %v", err)
	}
	if predsNil == nil {
		t.Error("applyFilters(nil) returned nil slice; want non-nil empty slice")
	}
	if len(predsNil) != 0 {
		t.Errorf("applyFilters(nil) len = %d, want 0", len(predsNil))
	}

	predsEmpty, err := applyFilters(req, []filterFn[testReq]{})
	if err != nil {
		t.Fatalf("applyFilters([]): %v", err)
	}
	if predsEmpty == nil {
		t.Error("applyFilters([]) returned nil slice; want non-nil empty slice")
	}
	if len(predsEmpty) != 0 {
		t.Errorf("applyFilters([]) len = %d, want 0", len(predsEmpty))
	}
}

func TestApplyFilters_AllNilPredicates(t *testing.T) {
	t.Parallel()

	fns := []filterFn[testReq]{
		func(*testReq) (func(*sql.Selector), error) { return nil, nil },
		func(*testReq) (func(*sql.Selector), error) { return nil, nil },
		func(*testReq) (func(*sql.Selector), error) { return nil, nil },
	}
	preds, err := applyFilters(&testReq{}, fns)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(preds) != 0 {
		t.Errorf("len = %d, want 0", len(preds))
	}
}

func TestApplyFilters_MixedNonNilAndNil(t *testing.T) {
	t.Parallel()

	p1 := sql.FieldEQ("a", 1)
	p3 := sql.FieldEQ("c", 3)
	fns := []filterFn[testReq]{
		func(*testReq) (func(*sql.Selector), error) { return p1, nil },
		func(*testReq) (func(*sql.Selector), error) { return nil, nil },
		func(*testReq) (func(*sql.Selector), error) { return p3, nil },
	}
	preds, err := applyFilters(&testReq{}, fns)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(preds) != 2 {
		t.Fatalf("len = %d, want 2", len(preds))
	}

	// Verify the emitted predicates are the ones we expect, in order.
	sel1 := sql.Dialect(dialect.SQLite).Select("*").From(sql.Table("t"))
	preds[0](sel1)
	q1, _ := sel1.Query()
	if !strings.Contains(q1, "a") {
		t.Errorf("first surviving predicate = %q, want one referencing column a", q1)
	}

	sel2 := sql.Dialect(dialect.SQLite).Select("*").From(sql.Table("t"))
	preds[1](sel2)
	q2, _ := sel2.Query()
	if !strings.Contains(q2, "c") {
		t.Errorf("second surviving predicate = %q, want one referencing column c", q2)
	}
}

func TestApplyFilters_ShortCircuitsOnError(t *testing.T) {
	t.Parallel()

	thirdCalls := 0
	sentinel := errors.New("stop")
	fns := []filterFn[testReq]{
		func(*testReq) (func(*sql.Selector), error) { return sql.FieldEQ("a", 1), nil },
		func(*testReq) (func(*sql.Selector), error) { return nil, sentinel },
		func(*testReq) (func(*sql.Selector), error) {
			thirdCalls++
			return sql.FieldEQ("c", 3), nil
		},
	}
	preds, err := applyFilters(&testReq{}, fns)
	if !errors.Is(err, sentinel) {
		t.Errorf("err = %v, want wrapping sentinel", err)
	}
	if preds != nil {
		t.Errorf("preds = %v, want nil on error", preds)
	}
	if thirdCalls != 0 {
		t.Errorf("third filter invoked %d times, want 0 (short-circuit)", thirdCalls)
	}
}

func TestFieldEQInt_WrapsSQLFieldEQ(t *testing.T) {
	t.Parallel()

	builder := fieldEQInt("asn")
	pred := builder(int64(13335))
	_, args := sqlitePredSQL(t, "asn", pred)
	if len(args) != 1 {
		t.Fatalf("args = %v, want one positional arg", args)
	}
	// fieldEQInt truncates int64 → int to match the earlier behavior.
	if got, ok := args[0].(int); !ok || got != 13335 {
		t.Errorf("args[0] = %v (%T), want int(13335)", args[0], args[0])
	}
}

func TestFieldEQString_WrapsSQLFieldEQ(t *testing.T) {
	t.Parallel()

	builder := fieldEQString("name")
	pred := builder("cloudflare")
	_, args := sqlitePredSQL(t, "name", pred)
	if len(args) != 1 {
		t.Fatalf("args = %v, want one positional arg", args)
	}
	if got, ok := args[0].(string); !ok || got != "cloudflare" {
		t.Errorf("args[0] = %v (%T), want string(\"cloudflare\")", args[0], args[0])
	}
}

func TestFieldContainsFold_WrapsSQLFieldContainsFold(t *testing.T) {
	t.Parallel()

	builder := fieldContainsFold("name")
	pred := builder("cloud")
	q, _ := sqlitePredSQL(t, "name", pred)
	// sql.FieldContainsFold lowercases both sides -- the rendered SQL should
	// include a LOWER(...) or similar case-insensitive comparison.
	if !strings.Contains(strings.ToLower(q), "lower") {
		t.Errorf("rendered query %q does not look case-insensitive", q)
	}
}

func TestFieldEQBool_WrapsSQLFieldEQ(t *testing.T) {
	t.Parallel()

	builder := fieldEQBool("info_ipv6")

	// ent renders `sql.FieldEQ(col, true)` as `WHERE col` (no args) and
	// `sql.FieldEQ(col, false)` as `WHERE NOT col` -- no positional arg is
	// emitted. Assert on the rendered SQL directly to exercise both
	// branches of the closure.
	predTrue := builder(true)
	qTrue, argsTrue := sqlitePredSQL(t, "info_ipv6", predTrue)
	if len(argsTrue) != 0 {
		t.Errorf("true-arg: got args %v, want none", argsTrue)
	}
	if strings.Contains(qTrue, "NOT") {
		t.Errorf("true-arg: query %q unexpectedly contains NOT", qTrue)
	}

	predFalse := builder(false)
	qFalse, argsFalse := sqlitePredSQL(t, "info_ipv6", predFalse)
	if len(argsFalse) != 0 {
		t.Errorf("false-arg: got args %v, want none", argsFalse)
	}
	if !strings.Contains(qFalse, "NOT") {
		t.Errorf("false-arg: query %q missing NOT clause", qFalse)
	}
}

func TestFieldEQFloat64_WrapsSQLFieldEQ(t *testing.T) {
	t.Parallel()

	builder := fieldEQFloat64("ratio")
	pred := builder(1.5)
	_, args := sqlitePredSQL(t, "ratio", pred)
	if len(args) != 1 {
		t.Fatalf("args = %v, want one positional arg", args)
	}
	if got, ok := args[0].(float64); !ok || got != 1.5 {
		t.Errorf("args[0] = %v (%T), want float64(1.5)", args[0], args[0])
	}
}

func TestFieldInTimeRange_WrapsSQLFieldGT(t *testing.T) {
	t.Parallel()

	builder := fieldInTimeRange("updated")
	ts := time.Unix(1_700_000_000, 0).UTC()
	pred := builder(ts)
	q, args := sqlitePredSQL(t, "updated", pred)
	// Lower-bound-exclusive semantic should render a `>` comparison.
	if !strings.Contains(q, ">") {
		t.Errorf("rendered query %q does not contain a > comparison", q)
	}
	if len(args) != 1 {
		t.Fatalf("args = %v, want one positional arg", args)
	}
	if got, ok := args[0].(time.Time); !ok || !got.Equal(ts) {
		t.Errorf("args[0] = %v (%T), want time.Time(%v)", args[0], args[0], ts)
	}
}

func TestPositiveInt64(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name    string
		v       int64
		wantErr bool
	}{
		{name: "zero rejected", v: 0, wantErr: true},
		{name: "negative rejected", v: -1, wantErr: true},
		{name: "min int64 rejected", v: math.MinInt64, wantErr: true},
		{name: "one accepted", v: 1, wantErr: false},
		{name: "max int64 accepted", v: math.MaxInt64, wantErr: false},
	}

	v := positiveInt64()
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			err := v(tc.v)
			if tc.wantErr {
				if err == nil {
					t.Fatalf("positiveInt64(%d) = nil, want error", tc.v)
				}
				if !strings.Contains(err.Error(), "must be positive") {
					t.Errorf("error %q does not contain 'must be positive'", err.Error())
				}
				return
			}
			if err != nil {
				t.Errorf("positiveInt64(%d) = %v, want nil", tc.v, err)
			}
		})
	}
}

func TestNonNegativeInt64(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name    string
		v       int64
		wantErr bool
	}{
		{name: "negative rejected", v: -1, wantErr: true},
		{name: "min int64 rejected", v: math.MinInt64, wantErr: true},
		{name: "zero accepted", v: 0, wantErr: false},
		{name: "max int64 accepted", v: math.MaxInt64, wantErr: false},
	}

	v := nonNegativeInt64()
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			err := v(tc.v)
			if tc.wantErr {
				if err == nil {
					t.Fatalf("nonNegativeInt64(%d) = nil, want error", tc.v)
				}
				if !strings.Contains(err.Error(), "must not be negative") {
					t.Errorf("error %q does not contain 'must not be negative'", err.Error())
				}
				return
			}
			if err != nil {
				t.Errorf("nonNegativeInt64(%d) = %v, want nil", tc.v, err)
			}
		})
	}
}

func TestNonEmptyString(t *testing.T) {
	t.Parallel()

	v := nonEmptyString()

	if err := v(""); err == nil {
		t.Error("nonEmptyString(\"\") = nil, want error")
	} else if !strings.Contains(err.Error(), "must not be empty") {
		t.Errorf("error %q does not contain 'must not be empty'", err.Error())
	}

	if err := v("x"); err != nil {
		t.Errorf("nonEmptyString(\"x\") = %v, want nil", err)
	}
}

// =======================================================================
// TestAllFilterFieldsExercised -- reflection-based coverage gate
//
// Reflects over every ListXRequest / StreamXRequest proto message
// descriptor and asserts that the per-entity filter slice has an entry
// count equal to the number of optional filterable fields on the proto
// descriptor (after excluding the canonical pagination/metadata fields).
//
// This is a count-only check: closures cannot be introspected to prove
// they extract the CORRECT field. The per-entity behavior tests in
// grpcserver_test.go (TestListXFilters etc.) exercise every field
// individually -- the combination catches both missing entries (count
// drift) and wrong extractors (behavior test failure).
//
// All 13 entities are migrated and the gate enforces
// full 13/13 coverage with zero skips.
// =======================================================================

// paginationFields are excluded from per-entity filter coverage. page_size
// and page_token are non-optional int32/string on ListX requests (they do
// not satisfy HasOptionalKeyword, but the explicit exclusion is defensive).
// since_id and updated_since are declared optional on StreamX requests but
// are handled by generic.StreamEntities at generic.go:99-104, not by the
// per-entity filter tables. request_id is reserved for future use.
var paginationFields = map[string]struct{}{
	"page_size":     {},
	"page_token":    {},
	"since_id":      {},
	"updated_since": {},
	"request_id":    {},
}

// deprecatedFilterFields are proto fields that remain on the wire for
// backward compatibility but are NOT wired into the server-side filter
// tables -- and therefore are legitimately missing from the per-entity
// filter slices. The reflection invariant subtracts these from the
// expected filter count so the test still catches newly added fields
// that are missing from the filter table.
//
// Keyed by "{entity}/{field_name}". Add entries here only when a field
// is intentionally dropped from the filter surface (e.g. ent schema no
// longer declares it) but proto cannot be renumbered without breaking
// wire compatibility. Each entry should cite the reason it was dropped.
//
// v1.15: ixpfx.notes dropped from ent schema, so
// ixprefix ListNotes / StreamNotes filter wiring was removed. Proto
// retains the field because proto/peeringdb/v1/v1.proto is frozen
// since v1.6 (entproto.SkipGenFile in ent/entc.go).
var deprecatedFilterFields = map[string]struct{}{
	"ixprefix/notes": {},
}

// entityFilterSpec couples a proto request type with the filter-slice
// length that should match its descriptor count.
type entityFilterSpec struct {
	name          string
	listReq       protoreflect.Message
	streamReq     protoreflect.Message
	listFilters   int // len of the xListFilters slice
	streamFilters int // len of the xStreamFilters slice

	// renderList/renderStream render every predicate the entity's filter
	// table produces for a fully-populated request (see renderTableSQL).
	// renderList skips the id field -- Stream tables intentionally omit
	// it because StreamEntities paginates by since_id.
	renderList   func(t *testing.T) []string
	renderStream func(t *testing.T) []string
}

func allEntityFilterSpecs() []entityFilterSpec {
	return []entityFilterSpec{
		{
			name:          "network",
			listReq:       (&pb.ListNetworksRequest{}).ProtoReflect(),
			streamReq:     (&pb.StreamNetworksRequest{}).ProtoReflect(),
			listFilters:   len(networkListFilters),
			streamFilters: len(networkStreamFilters),
			renderList: func(t *testing.T) []string {
				return renderTableSQL[pb.ListNetworksRequest, *pb.ListNetworksRequest](t, networkListFilters, "id")
			},
			renderStream: func(t *testing.T) []string {
				return renderTableSQL[pb.StreamNetworksRequest, *pb.StreamNetworksRequest](t, networkStreamFilters)
			},
		},
		{
			name:          "facility",
			listReq:       (&pb.ListFacilitiesRequest{}).ProtoReflect(),
			streamReq:     (&pb.StreamFacilitiesRequest{}).ProtoReflect(),
			listFilters:   len(facilityListFilters),
			streamFilters: len(facilityStreamFilters),
			renderList: func(t *testing.T) []string {
				return renderTableSQL[pb.ListFacilitiesRequest, *pb.ListFacilitiesRequest](t, facilityListFilters, "id")
			},
			renderStream: func(t *testing.T) []string {
				return renderTableSQL[pb.StreamFacilitiesRequest, *pb.StreamFacilitiesRequest](t, facilityStreamFilters)
			},
		},
		{
			name:          "internetexchange",
			listReq:       (&pb.ListInternetExchangesRequest{}).ProtoReflect(),
			streamReq:     (&pb.StreamInternetExchangesRequest{}).ProtoReflect(),
			listFilters:   len(internetExchangeListFilters),
			streamFilters: len(internetExchangeStreamFilters),
			renderList: func(t *testing.T) []string {
				return renderTableSQL[pb.ListInternetExchangesRequest, *pb.ListInternetExchangesRequest](t, internetExchangeListFilters, "id")
			},
			renderStream: func(t *testing.T) []string {
				return renderTableSQL[pb.StreamInternetExchangesRequest, *pb.StreamInternetExchangesRequest](t, internetExchangeStreamFilters)
			},
		},
		{
			name:          "ixfacility",
			listReq:       (&pb.ListIxFacilitiesRequest{}).ProtoReflect(),
			streamReq:     (&pb.StreamIxFacilitiesRequest{}).ProtoReflect(),
			listFilters:   len(ixFacilityListFilters),
			streamFilters: len(ixFacilityStreamFilters),
			renderList: func(t *testing.T) []string {
				return renderTableSQL[pb.ListIxFacilitiesRequest, *pb.ListIxFacilitiesRequest](t, ixFacilityListFilters, "id")
			},
			renderStream: func(t *testing.T) []string {
				return renderTableSQL[pb.StreamIxFacilitiesRequest, *pb.StreamIxFacilitiesRequest](t, ixFacilityStreamFilters)
			},
		},
		{
			name:          "ixlan",
			listReq:       (&pb.ListIxLansRequest{}).ProtoReflect(),
			streamReq:     (&pb.StreamIxLansRequest{}).ProtoReflect(),
			listFilters:   len(ixLanListFilters),
			streamFilters: len(ixLanStreamFilters),
			renderList: func(t *testing.T) []string {
				return renderTableSQL[pb.ListIxLansRequest, *pb.ListIxLansRequest](t, ixLanListFilters, "id")
			},
			renderStream: func(t *testing.T) []string {
				return renderTableSQL[pb.StreamIxLansRequest, *pb.StreamIxLansRequest](t, ixLanStreamFilters)
			},
		},
		{
			name:          "ixprefix",
			listReq:       (&pb.ListIxPrefixesRequest{}).ProtoReflect(),
			streamReq:     (&pb.StreamIxPrefixesRequest{}).ProtoReflect(),
			listFilters:   len(ixPrefixListFilters),
			streamFilters: len(ixPrefixStreamFilters),
			renderList: func(t *testing.T) []string {
				return renderTableSQL[pb.ListIxPrefixesRequest, *pb.ListIxPrefixesRequest](t, ixPrefixListFilters, "id")
			},
			renderStream: func(t *testing.T) []string {
				return renderTableSQL[pb.StreamIxPrefixesRequest, *pb.StreamIxPrefixesRequest](t, ixPrefixStreamFilters)
			},
		},
		{
			name:          "networkfacility",
			listReq:       (&pb.ListNetworkFacilitiesRequest{}).ProtoReflect(),
			streamReq:     (&pb.StreamNetworkFacilitiesRequest{}).ProtoReflect(),
			listFilters:   len(networkFacilityListFilters),
			streamFilters: len(networkFacilityStreamFilters),
			renderList: func(t *testing.T) []string {
				return renderTableSQL[pb.ListNetworkFacilitiesRequest, *pb.ListNetworkFacilitiesRequest](t, networkFacilityListFilters, "id")
			},
			renderStream: func(t *testing.T) []string {
				return renderTableSQL[pb.StreamNetworkFacilitiesRequest, *pb.StreamNetworkFacilitiesRequest](t, networkFacilityStreamFilters)
			},
		},
		{
			name:          "networkixlan",
			listReq:       (&pb.ListNetworkIxLansRequest{}).ProtoReflect(),
			streamReq:     (&pb.StreamNetworkIxLansRequest{}).ProtoReflect(),
			listFilters:   len(networkIxLanListFilters),
			streamFilters: len(networkIxLanStreamFilters),
			renderList: func(t *testing.T) []string {
				return renderTableSQL[pb.ListNetworkIxLansRequest, *pb.ListNetworkIxLansRequest](t, networkIxLanListFilters, "id")
			},
			renderStream: func(t *testing.T) []string {
				return renderTableSQL[pb.StreamNetworkIxLansRequest, *pb.StreamNetworkIxLansRequest](t, networkIxLanStreamFilters)
			},
		},
		{
			name:          "carrier",
			listReq:       (&pb.ListCarriersRequest{}).ProtoReflect(),
			streamReq:     (&pb.StreamCarriersRequest{}).ProtoReflect(),
			listFilters:   len(carrierListFilters),
			streamFilters: len(carrierStreamFilters),
			renderList: func(t *testing.T) []string {
				return renderTableSQL[pb.ListCarriersRequest, *pb.ListCarriersRequest](t, carrierListFilters, "id")
			},
			renderStream: func(t *testing.T) []string {
				return renderTableSQL[pb.StreamCarriersRequest, *pb.StreamCarriersRequest](t, carrierStreamFilters)
			},
		},
		{
			name:          "carrierfacility",
			listReq:       (&pb.ListCarrierFacilitiesRequest{}).ProtoReflect(),
			streamReq:     (&pb.StreamCarrierFacilitiesRequest{}).ProtoReflect(),
			listFilters:   len(carrierFacilityListFilters),
			streamFilters: len(carrierFacilityStreamFilters),
			renderList: func(t *testing.T) []string {
				return renderTableSQL[pb.ListCarrierFacilitiesRequest, *pb.ListCarrierFacilitiesRequest](t, carrierFacilityListFilters, "id")
			},
			renderStream: func(t *testing.T) []string {
				return renderTableSQL[pb.StreamCarrierFacilitiesRequest, *pb.StreamCarrierFacilitiesRequest](t, carrierFacilityStreamFilters)
			},
		},
		{
			name:          "campus",
			listReq:       (&pb.ListCampusesRequest{}).ProtoReflect(),
			streamReq:     (&pb.StreamCampusesRequest{}).ProtoReflect(),
			listFilters:   len(campusListFilters),
			streamFilters: len(campusStreamFilters),
			renderList: func(t *testing.T) []string {
				return renderTableSQL[pb.ListCampusesRequest, *pb.ListCampusesRequest](t, campusListFilters, "id")
			},
			renderStream: func(t *testing.T) []string {
				return renderTableSQL[pb.StreamCampusesRequest, *pb.StreamCampusesRequest](t, campusStreamFilters)
			},
		},
		{
			name:          "organization",
			listReq:       (&pb.ListOrganizationsRequest{}).ProtoReflect(),
			streamReq:     (&pb.StreamOrganizationsRequest{}).ProtoReflect(),
			listFilters:   len(organizationListFilters),
			streamFilters: len(organizationStreamFilters),
			renderList: func(t *testing.T) []string {
				return renderTableSQL[pb.ListOrganizationsRequest, *pb.ListOrganizationsRequest](t, organizationListFilters, "id")
			},
			renderStream: func(t *testing.T) []string {
				return renderTableSQL[pb.StreamOrganizationsRequest, *pb.StreamOrganizationsRequest](t, organizationStreamFilters)
			},
		},
		{
			name:          "poc",
			listReq:       (&pb.ListPocsRequest{}).ProtoReflect(),
			streamReq:     (&pb.StreamPocsRequest{}).ProtoReflect(),
			listFilters:   len(pocListFilters),
			streamFilters: len(pocStreamFilters),
			renderList: func(t *testing.T) []string {
				return renderTableSQL[pb.ListPocsRequest, *pb.ListPocsRequest](t, pocListFilters, "id")
			},
			renderStream: func(t *testing.T) []string {
				return renderTableSQL[pb.StreamPocsRequest, *pb.StreamPocsRequest](t, pocStreamFilters)
			},
		},
	}
}

// countFilterableFields returns the number of proto fields on the given
// message descriptor that are filter candidates -- optional scalar fields
// that are not pagination/metadata and not listed as deprecated for the
// given entity. entityName keys into deprecatedFilterFields so that
// intentionally-unwired proto fields (e.g. dropped ent schema fields on
// a frozen proto surface) are subtracted from the expected count.
func countFilterableFields(entityName string, msg protoreflect.Message) int {
	desc := msg.Descriptor()
	fields := desc.Fields()
	n := 0
	for i := range fields.Len() {
		fd := fields.Get(i)
		name := string(fd.Name())
		if _, skip := paginationFields[name]; skip {
			continue
		}
		if _, skip := deprecatedFilterFields[entityName+"/"+name]; skip {
			continue
		}
		// HasOptionalKeyword catches proto3 `optional` fields. Non-optional
		// scalars on ListX/StreamX requests do not exist in the current
		// proto surface, but the check is defensive against future proto
		// additions that might use repeated fields or non-optional scalars.
		if !fd.HasOptionalKeyword() {
			continue
		}
		n++
	}
	return n
}

func TestAllFilterFieldsExercised(t *testing.T) {
	t.Parallel()

	for _, spec := range allEntityFilterSpecs() {
		t.Run(spec.name, func(t *testing.T) {
			t.Parallel()
			wantList := countFilterableFields(spec.name, spec.listReq)
			if spec.listFilters != wantList {
				t.Errorf("%sListFilters: got %d entries, want %d (reflected from %s ListRequest proto descriptor); a new field was likely added without a filter table entry",
					spec.name, spec.listFilters, wantList, spec.name)
			}
			wantStream := countFilterableFields(spec.name, spec.streamReq)
			if spec.streamFilters != wantStream {
				t.Errorf("%sStreamFilters: got %d entries, want %d (reflected from %s StreamRequest proto descriptor); a new field was likely added without a filter table entry",
					spec.name, spec.streamFilters, wantStream, spec.name)
			}
		})
	}
}

// populateFilterFields sets every filterable optional scalar on msg to a
// deterministic non-zero value that passes the table validators
// (positiveInt64 accepts 1, nonEmptyString accepts "x"). Pagination and
// metadata fields plus any names in skip are left unset.
func populateFilterFields(t *testing.T, msg protoreflect.Message, skip map[string]struct{}) {
	t.Helper()
	fields := msg.Descriptor().Fields()
	for i := range fields.Len() {
		fd := fields.Get(i)
		name := string(fd.Name())
		if _, s := paginationFields[name]; s {
			continue
		}
		if _, s := skip[name]; s {
			continue
		}
		if !fd.HasOptionalKeyword() {
			continue
		}
		//nolint:exhaustive // The default t.Fatalf covers every unlisted
		// kind -- failing loudly on a new field kind is the desired signal.
		switch fd.Kind() {
		case protoreflect.StringKind:
			msg.Set(fd, protoreflect.ValueOfString("x"))
		case protoreflect.Int64Kind:
			msg.Set(fd, protoreflect.ValueOfInt64(1))
		case protoreflect.Int32Kind:
			msg.Set(fd, protoreflect.ValueOfInt32(1))
		case protoreflect.BoolKind:
			msg.Set(fd, protoreflect.ValueOfBool(true))
		case protoreflect.DoubleKind:
			msg.Set(fd, protoreflect.ValueOfFloat64(1))
		case protoreflect.FloatKind:
			msg.Set(fd, protoreflect.ValueOfFloat32(1))
		default:
			t.Fatalf("populateFilterFields: unhandled proto kind %v for field %s", fd.Kind(), name)
		}
	}
}

// renderTableSQL runs the filter table over a fully-populated request and
// returns the sorted rendered SQL of every predicate it produces (WHERE
// clause plus positional args on a sqlite selector). skipFields names
// proto fields to leave unset, so their table entries emit no predicate.
func renderTableSQL[REQ any, PR interface {
	*REQ
	proto.Message
}](t *testing.T, table []filterFn[REQ], skipFields ...string) []string {
	t.Helper()
	skip := make(map[string]struct{}, len(skipFields))
	for _, f := range skipFields {
		skip[f] = struct{}{}
	}
	var req REQ
	populateFilterFields(t, PR(&req).ProtoReflect(), skip)
	preds, err := applyFilters(&req, table)
	if err != nil {
		t.Fatalf("applyFilters over populated request: %v", err)
	}
	out := make([]string, 0, len(preds))
	for _, pred := range preds {
		q, args := sqlitePredSQL(t, "", pred)
		out = append(out, fmt.Sprintf("%s %v", q, args))
	}
	slices.Sort(out)
	return out
}

// TestFilterTables_ListStreamSQLParity locks each entity's List and Stream
// filter tables to identical rendered SQL, field by field. The count-based
// TestAllFilterFieldsExercised catches a MISSING entry but not a DIVERGENT
// one -- e.g. a Stream entry pointing fieldEQString at the wrong column, or
// dropping the fold variant its List sibling uses, would keep the counts
// equal while making the same filter behave differently across the two
// RPCs. Rendering every predicate over a fully-populated request and
// comparing the sorted SQL makes any such divergence concrete and visible.
// The id field is excluded from the List side: Stream tables intentionally
// omit it (StreamEntities paginates by since_id).
func TestFilterTables_ListStreamSQLParity(t *testing.T) {
	t.Parallel()

	for _, spec := range allEntityFilterSpecs() {
		t.Run(spec.name, func(t *testing.T) {
			t.Parallel()
			listSQL := spec.renderList(t)
			streamSQL := spec.renderStream(t)
			if len(listSQL) == 0 {
				t.Fatal("rendered zero predicates -- populated request produced no filters, parity check is vacuous")
			}
			if !slices.Equal(listSQL, streamSQL) {
				t.Errorf("%s List vs Stream rendered filter SQL diverges:\nlist (id excluded):\n  %s\nstream:\n  %s",
					spec.name, strings.Join(listSQL, "\n  "), strings.Join(streamSQL, "\n  "))
			}
		})
	}
}
