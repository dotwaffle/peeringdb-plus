package otel

import (
	"context"
	"encoding/binary"
	"fmt"
	"io"
	"net"
	"net/http"
	"slices"
	"strings"
	"sync/atomic"
	"testing"

	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	sdkmetric "go.opentelemetry.io/otel/sdk/metric"
	"go.opentelemetry.io/otel/sdk/resource"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
	"go.opentelemetry.io/otel/trace"
)

func TestSetup_ReturnsNonNilShutdown(t *testing.T) {
	t.Setenv("OTEL_TRACES_EXPORTER", "none")
	t.Setenv("OTEL_METRICS_EXPORTER", "none")
	t.Setenv("OTEL_LOGS_EXPORTER", "none")

	ctx := t.Context()
	out, err := Setup(ctx, SetupInput{
		ServiceName: "test-service",
		SampleRate:  1.0,
	})
	if err != nil {
		t.Fatalf("Setup returned error: %v", err)
	}
	if out == nil {
		t.Fatal("Setup returned nil output")
		return
	}
	if out.Shutdown == nil {
		t.Fatal("Setup returned nil shutdown function")
	}
	t.Cleanup(func() { _ = out.Shutdown(ctx) })
}

func TestSetup_SetsGlobalTracerProvider(t *testing.T) {
	t.Setenv("OTEL_TRACES_EXPORTER", "none")
	t.Setenv("OTEL_METRICS_EXPORTER", "none")
	t.Setenv("OTEL_LOGS_EXPORTER", "none")

	ctx := t.Context()
	out, err := Setup(ctx, SetupInput{
		ServiceName: "test-service",
		SampleRate:  1.0,
	})
	if err != nil {
		t.Fatalf("Setup returned error: %v", err)
	}
	t.Cleanup(func() { _ = out.Shutdown(ctx) })

	tp := otel.GetTracerProvider()
	if _, ok := tp.(*sdktrace.TracerProvider); !ok {
		t.Errorf("global TracerProvider is %T, want *sdktrace.TracerProvider", tp)
	}
}

func TestSetup_SetsGlobalMeterProvider(t *testing.T) {
	t.Setenv("OTEL_TRACES_EXPORTER", "none")
	t.Setenv("OTEL_METRICS_EXPORTER", "none")
	t.Setenv("OTEL_LOGS_EXPORTER", "none")

	ctx := t.Context()
	out, err := Setup(ctx, SetupInput{
		ServiceName: "test-service",
		SampleRate:  1.0,
	})
	if err != nil {
		t.Fatalf("Setup returned error: %v", err)
	}
	t.Cleanup(func() { _ = out.Shutdown(ctx) })

	mp := otel.GetMeterProvider()
	if _, ok := mp.(*sdkmetric.MeterProvider); !ok {
		t.Errorf("global MeterProvider is %T, want *sdkmetric.MeterProvider", mp)
	}
}

func TestSetup_DisabledTraces(t *testing.T) {
	t.Setenv("OTEL_TRACES_EXPORTER", "none")
	t.Setenv("OTEL_METRICS_EXPORTER", "none")
	t.Setenv("OTEL_LOGS_EXPORTER", "none")

	ctx := t.Context()
	out, err := Setup(ctx, SetupInput{
		ServiceName: "test-disabled-traces",
		SampleRate:  0.0,
	})
	if err != nil {
		t.Fatalf("Setup with disabled traces returned error: %v", err)
	}
	t.Cleanup(func() { _ = out.Shutdown(ctx) })
}

func TestSetup_ShutdownFlushesWithoutError(t *testing.T) {
	t.Setenv("OTEL_TRACES_EXPORTER", "none")
	t.Setenv("OTEL_METRICS_EXPORTER", "none")
	t.Setenv("OTEL_LOGS_EXPORTER", "none")

	ctx := t.Context()
	out, err := Setup(ctx, SetupInput{
		ServiceName: "test-shutdown",
		SampleRate:  1.0,
	})
	if err != nil {
		t.Fatalf("Setup returned error: %v", err)
	}

	if err := out.Shutdown(ctx); err != nil {
		t.Errorf("Shutdown returned error: %v", err)
	}
}

func TestBuildResource_IncludesServiceName(t *testing.T) {
	res := mustBuildResource(t, "my-test-service")

	found := false
	for _, attr := range res.Attributes() {
		if string(attr.Key) == "service.name" && attr.Value.AsString() == "my-test-service" {
			found = true
			break
		}
	}
	if !found {
		t.Errorf("resource attributes %v do not contain service.name=my-test-service", res.Attributes())
	}
}

// mustBuildResource calls buildResource and fails the test on error. The
// error path is exercised separately by TestBuildResource_SchemaURLNonEmpty;
// the attribute-set tests only care about a successfully built resource.
func mustBuildResource(t *testing.T, serviceName string) *resource.Resource {
	t.Helper()
	res, err := buildResource(t.Context(), serviceName)
	if err != nil {
		t.Fatalf("buildResource(%q): %v", serviceName, err)
	}
	return res
}

// mustBuildMetricResource is the buildMetricResource analogue of
// mustBuildResource.
func mustBuildMetricResource(t *testing.T, serviceName string) *resource.Resource {
	t.Helper()
	res, err := buildMetricResource(t.Context(), serviceName)
	if err != nil {
		t.Fatalf("buildMetricResource(%q): %v", serviceName, err)
	}
	return res
}

// findAttr returns the string value of an attribute key on a resource's
// attribute set, plus a bool indicating presence. Centralises the
// scan-the-attribute-set loop used across the resource tests.
func findAttr(res interface{ Attributes() []attribute.KeyValue }, key string) (string, bool) {
	for _, attr := range res.Attributes() {
		if string(attr.Key) == key {
			return attr.Value.AsString(), true
		}
	}
	return "", false
}

func TestBuildResource_WithCloudRegion(t *testing.T) {
	t.Setenv("FLY_REGION", "iad")

	res := mustBuildResource(t, "test-service")

	got, ok := findAttr(res, "cloud.region")
	if !ok || got != "iad" {
		t.Errorf("resource attributes %v do not contain cloud.region=iad", res.Attributes())
	}
}

func TestBuildResource_IncludesServiceVersion(t *testing.T) {
	res := mustBuildResource(t, "test-service")

	found := false
	for _, attr := range res.Attributes() {
		if string(attr.Key) == "service.version" {
			found = true
			break
		}
	}
	if !found {
		t.Errorf("resource attributes %v do not contain service.version", res.Attributes())
	}
}

// TestBuildMetricResource_OmitsServiceVersion locks in the per-deploy
// cardinality reduction: Grafana Cloud promotes service.version to a label
// on every series, so the metric resource must not carry it. The
// pdbplus.build.info gauge carries the version instead.
func TestBuildMetricResource_OmitsServiceVersion(t *testing.T) {
	res := mustBuildMetricResource(t, "test-service")

	if got, ok := findAttr(res, "service.version"); ok {
		t.Errorf("metric resource must not contain service.version; found %q", got)
	}
}

// TestBuildMetricResource_OmitsServiceInstanceID locks in the metric
// resource's per-VM cardinality reduction: service.instance.id must NOT
// appear on metric resource attributes so the backend aggregates across
// VMs rather than fanning out per series. service.namespace, cloud.region,
// cloud.provider and cloud.platform stay on the metric resource because
// they answer the operator's actual breakdown questions (process group +
// region) at low cardinality.
func TestBuildMetricResource_OmitsServiceInstanceID(t *testing.T) {
	t.Setenv("FLY_MACHINE_ID", "abc123")
	t.Setenv("FLY_PROCESS_GROUP", "primary")
	t.Setenv("FLY_REGION", "iad")

	res := mustBuildMetricResource(t, "test-service")

	if got, ok := findAttr(res, "service.instance.id"); ok {
		t.Errorf("metric resource must not contain service.instance.id; found %q", got)
	}

	// Sanity: service.name must still be present so the metric is attributed.
	if got, ok := findAttr(res, "service.name"); !ok || got != "test-service" {
		t.Errorf("metric resource missing service.name=test-service; got %v", res.Attributes())
	}
	// GC-allowlisted attrs the dashboard depends on must remain on metrics.
	for _, want := range []struct{ key, val string }{
		{"service.namespace", "primary"},
		{"cloud.region", "iad"},
		{"cloud.provider", "fly_io"},
		{"cloud.platform", "fly_io_apps"},
	} {
		if got, ok := findAttr(res, want.key); !ok || got != want.val {
			t.Errorf("metric resource missing %s=%s; got %v", want.key, want.val, res.Attributes())
		}
	}
}

// TestBuildResource_IncludesServiceInstanceID locks in the trace/log
// resource's per-VM debuggability: service.instance.id MUST remain on
// buildResource so a future refactor cannot accidentally strip it from
// traces and logs.
func TestBuildResource_IncludesServiceInstanceID(t *testing.T) {
	t.Setenv("FLY_MACHINE_ID", "abc123")

	res := mustBuildResource(t, "test-service")

	if got, ok := findAttr(res, "service.instance.id"); !ok || got != "abc123" {
		t.Errorf("trace/log resource must contain service.instance.id=abc123; got %v", res.Attributes())
	}
}

// TestBuildResource_IncludesServiceNamespace asserts FLY_PROCESS_GROUP is
// emitted as semconv service.namespace on the trace/log resource.
func TestBuildResource_IncludesServiceNamespace(t *testing.T) {
	t.Setenv("FLY_PROCESS_GROUP", "primary")

	res := mustBuildResource(t, "test-service")

	if got, ok := findAttr(res, "service.namespace"); !ok || got != "primary" {
		t.Errorf("resource must contain service.namespace=primary; got %v", res.Attributes())
	}
}

// TestBuildResource_CloudProviderConstant asserts cloud.provider /
// cloud.platform are emitted unconditionally (independent of any FLY_*
// env vars). These are 1-cardinality semconv keys that GC allowlists for
// free.
func TestBuildResource_CloudProviderConstant(t *testing.T) {
	// Explicitly clear FLY_* env vars so we prove the unconditional path.
	t.Setenv("FLY_REGION", "")
	t.Setenv("FLY_MACHINE_ID", "")
	t.Setenv("FLY_APP_NAME", "")
	t.Setenv("FLY_PROCESS_GROUP", "")

	res := mustBuildResource(t, "test-service")

	if got, ok := findAttr(res, "cloud.provider"); !ok || got != "fly_io" {
		t.Errorf("resource must contain cloud.provider=fly_io; got %v", res.Attributes())
	}
	if got, ok := findAttr(res, "cloud.platform"); !ok || got != "fly_io_apps" {
		t.Errorf("resource must contain cloud.platform=fly_io_apps; got %v", res.Attributes())
	}
}

// TestBuildResource_EmptyEnvOmitsAttr asserts that an unset env var does
// NOT leak as an empty-string attribute (existing behaviour preserved).
func TestBuildResource_EmptyEnvOmitsAttr(t *testing.T) {
	t.Setenv("FLY_REGION", "")
	t.Setenv("FLY_PROCESS_GROUP", "")
	t.Setenv("FLY_APP_NAME", "")
	t.Setenv("FLY_MACHINE_ID", "")

	res := mustBuildResource(t, "test-service")

	for _, key := range []string{"cloud.region", "service.namespace", "fly.app_name", "service.instance.id"} {
		if _, ok := findAttr(res, key); ok {
			t.Errorf("resource must omit %s when its source env var is empty; got %v", key, res.Attributes())
		}
	}
}

// TestBuildMetricResource_IncludesServiceNamespace asserts the metric
// resource still carries service.namespace (process group is a desired
// 2-cardinality dimension on metrics, distinct from the per-VM
// service.instance.id strip).
func TestBuildMetricResource_IncludesServiceNamespace(t *testing.T) {
	t.Setenv("FLY_PROCESS_GROUP", "replica")

	res := mustBuildMetricResource(t, "test-service")

	if got, ok := findAttr(res, "service.namespace"); !ok || got != "replica" {
		t.Errorf("metric resource must contain service.namespace=replica; got %v", res.Attributes())
	}
}

// TestBuildMetricResource_IncludesCloudRegion asserts the metric resource
// keeps cloud.region (8-cardinality fly region is a desired dimension on
// metrics, distinct from per-VM strip).
func TestBuildMetricResource_IncludesCloudRegion(t *testing.T) {
	t.Setenv("FLY_REGION", "lhr")

	res := mustBuildMetricResource(t, "test-service")

	if got, ok := findAttr(res, "cloud.region"); !ok || got != "lhr" {
		t.Errorf("metric resource must contain cloud.region=lhr; got %v", res.Attributes())
	}
}

// TestBuildResource_SchemaURLNonEmpty locks the semconv-version alignment
// fix. resource.Merge of resource.Default() and resource.NewWithAttributes
// blanks the merged SchemaURL whenever the two carry DIFFERENT non-empty
// schema URLs (resource.ErrSchemaURLConflict), which then exports every
// signal with schema_url="" and breaks backend semconv processing. The
// provider.go semconv import is pinned to the same version the installed
// SDK builds resource.Default() from; this test fails the moment a future
// SDK bump drifts the two versions, instead of silently shipping a blank
// schema URL. Covers both the trace/log resource (buildResource) and the
// metric resource (buildMetricResource).
func TestBuildResource_SchemaURLNonEmpty(t *testing.T) {
	for _, tc := range []struct {
		name  string
		build func(*testing.T, string) *resource.Resource
	}{
		{"trace_log", mustBuildResource},
		{"metric", mustBuildMetricResource},
	} {
		t.Run(tc.name, func(t *testing.T) {
			res := tc.build(t, "test-service")
			if got := res.SchemaURL(); got == "" {
				t.Fatalf("%s resource SchemaURL is empty: resource.Merge likely hit "+
					"ErrSchemaURLConflict (semconv import drifted from the SDK's "+
					"resource.Default() schema URL); attrs=%v", tc.name, res.Attributes())
			}
		})
	}
}

func TestSetup_RuntimeMetrics(t *testing.T) {
	t.Setenv("OTEL_TRACES_EXPORTER", "none")
	t.Setenv("OTEL_METRICS_EXPORTER", "none")
	t.Setenv("OTEL_LOGS_EXPORTER", "none")

	ctx := t.Context()
	out, err := Setup(ctx, SetupInput{
		ServiceName: "test-runtime",
		SampleRate:  1.0,
	})
	if err != nil {
		t.Fatalf("Setup returned error (runtime.Start should succeed): %v", err)
	}
	t.Cleanup(func() { _ = out.Shutdown(ctx) })
	// If we get here without error, runtime.Start was called successfully.
}

func TestSetup_InvalidSpanExporter(t *testing.T) {
	t.Setenv("OTEL_TRACES_EXPORTER", "invalid_exporter_that_does_not_exist")
	t.Setenv("OTEL_METRICS_EXPORTER", "none")
	t.Setenv("OTEL_LOGS_EXPORTER", "none")

	ctx := t.Context()
	_, err := Setup(ctx, SetupInput{ServiceName: "test", SampleRate: 1.0})
	if err == nil {
		t.Fatal("expected error for invalid span exporter")
	}
	if !strings.Contains(err.Error(), "creating span exporter") {
		t.Errorf("error = %q, want substring %q", err, "creating span exporter")
	}
}

func TestSetup_InvalidMetricReader(t *testing.T) {
	t.Setenv("OTEL_TRACES_EXPORTER", "none")
	t.Setenv("OTEL_METRICS_EXPORTER", "invalid_exporter_that_does_not_exist")
	t.Setenv("OTEL_LOGS_EXPORTER", "none")

	ctx := t.Context()
	_, err := Setup(ctx, SetupInput{ServiceName: "test", SampleRate: 1.0})
	if err == nil {
		t.Fatal("expected error for invalid metric reader")
	}
	if !strings.Contains(err.Error(), "creating metric reader") {
		t.Errorf("error = %q, want substring %q", err, "creating metric reader")
	}
}

func TestSetup_InvalidLogExporter(t *testing.T) {
	t.Setenv("OTEL_TRACES_EXPORTER", "none")
	t.Setenv("OTEL_METRICS_EXPORTER", "none")
	t.Setenv("OTEL_LOGS_EXPORTER", "invalid_exporter_that_does_not_exist")

	ctx := t.Context()
	_, err := Setup(ctx, SetupInput{ServiceName: "test", SampleRate: 1.0})
	if err == nil {
		t.Fatal("expected error for invalid log exporter")
	}
	if !strings.Contains(err.Error(), "creating log exporter") {
		t.Errorf("error = %q, want substring %q", err, "creating log exporter")
	}
}

// TestSetup_InvertedSamplerDefault locks the inverted per-route sampler
// policy: DefaultRatio=0.01 (deny-by-default for unknown paths), explicit
// /. and /wp- deny-prefixes at 0.001, and the four known app surfaces
// driven by in.SampleRate. Asserts on the config object directly via
// defaultSamplerInput so the test does not have to wrestle with the
// opaque sdktrace.Sampler interface. Health-probe / static / UI ratios
// must survive unchanged.
func TestSetup_InvertedSamplerDefault(t *testing.T) {
	t.Parallel()

	rates := []float64{0.0, 0.5, 1.0}
	for _, rate := range rates {
		t.Run(fmt.Sprintf("rate=%v", rate), func(t *testing.T) {
			t.Parallel()
			out := defaultSamplerInput(SetupInput{
				ServiceName: "test-service",
				SampleRate:  rate,
			})

			if out.DefaultRatio != 0.01 {
				t.Errorf("DefaultRatio = %v, want 0.01 (inverted deny-by-default policy)", out.DefaultRatio)
			}

			// Scanner-bait deny-prefixes -- fixed at 0.001 regardless of in.SampleRate.
			for _, prefix := range []string{"/.", "/wp-"} {
				got, ok := out.Routes[prefix]
				if !ok {
					t.Errorf("Routes missing %q deny-prefix entry", prefix)
					continue
				}
				if got != 0.001 {
					t.Errorf("Routes[%q] = %v, want 0.001", prefix, got)
				}
			}

			// Known app surfaces -- operator-controlled via in.SampleRate.
			for _, prefix := range []string{"/api/", "/rest/v1/", "/peeringdb.v1.", "/graphql"} {
				got, ok := out.Routes[prefix]
				if !ok {
					t.Errorf("Routes missing %q app-surface entry", prefix)
					continue
				}
				if got != rate {
					t.Errorf("Routes[%q] = %v, want %v (must equal in.SampleRate)", prefix, got, rate)
				}
			}

			// Health-probe / static / UI ratios -- unchanged by this plan.
			wantUnchanged := map[string]float64{
				"/healthz":                0.01,
				"/readyz":                 0.01,
				"/grpc.health.v1.Health/": 0.01,
				"/ui/":                    0.5,
				"/static/":                0.01,
				"/favicon.ico":            0.01,
			}
			for prefix, want := range wantUnchanged {
				got, ok := out.Routes[prefix]
				if !ok {
					t.Errorf("Routes missing %q (unchanged-policy entry)", prefix)
					continue
				}
				if got != want {
					t.Errorf("Routes[%q] = %v, want %v (must be unchanged by inversion)", prefix, got, want)
				}
			}
		})
	}
}

// TestSetup_SyncRatioFromSyncSampleRate locks the plumbing of
// PDBPLUS_OTEL_SYNC_SAMPLE_RATE: SyncRatio equals in.SyncSampleRate and
// does not follow in.SampleRate.
func TestSetup_SyncRatioFromSyncSampleRate(t *testing.T) {
	t.Parallel()

	tests := []struct {
		sampleRate, syncSampleRate float64
	}{
		{sampleRate: 1.0, syncSampleRate: 0.0},
		{sampleRate: 0.0, syncSampleRate: 1.0},
		{sampleRate: 1.0, syncSampleRate: 0.25},
	}
	for _, tt := range tests {
		out := defaultSamplerInput(SetupInput{
			ServiceName:    "test-service",
			SampleRate:     tt.sampleRate,
			SyncSampleRate: tt.syncSampleRate,
		})
		if out.SyncRatio != tt.syncSampleRate {
			t.Errorf("SampleRate=%v SyncSampleRate=%v: SyncRatio = %v, want %v",
				tt.sampleRate, tt.syncSampleRate, out.SyncRatio, tt.syncSampleRate)
		}
	}
}

// allOnesIDs is an sdktrace.IDGenerator that gives each trace
// allOnesTraceID. Each ratio below 1.0 drops that TraceID, so a span that
// does not follow a sampled root span is dropped.
type allOnesIDs struct{ next atomic.Uint64 }

func (g *allOnesIDs) NewIDs(context.Context) (trace.TraceID, trace.SpanID) {
	return allOnesTraceID, g.spanID()
}

func (g *allOnesIDs) NewSpanID(context.Context, trace.TraceID) trace.SpanID {
	return g.spanID()
}

func (g *allOnesIDs) spanID() trace.SpanID {
	var id trace.SpanID
	binary.BigEndian.PutUint64(id[:], g.next.Add(1))
	return id
}

// TestSetup_SyncCycleChildSpansFollowRoot runs the root span of a sync
// cycle and one of its step spans through the sampler of Setup. The step
// span has no URL path, so without sdktrace.ParentBased it would get the 1%
// default ratio and drop. Asserts that the step span follows the root
// decision for each trace choice. TestRootSpanAttributes in internal/sync locks the attributes
// that each choice sets.
func TestSetup_SyncCycleChildSpansFollowRoot(t *testing.T) {
	t.Parallel()

	origin := attribute.String(AttrSyncOrigin, SyncOriginValue)
	tests := []struct {
		name      string
		syncRatio float64
		attrs     []attribute.KeyValue
		traced    bool
	}{
		{name: "scheduled cycle at ratio 1", syncRatio: 1, attrs: []attribute.KeyValue{origin}, traced: true},
		{name: "scheduled cycle at ratio 0", syncRatio: 0, attrs: []attribute.KeyValue{origin}, traced: false},
		{name: "POST /sync at ratio 0", syncRatio: 0, attrs: []attribute.KeyValue{origin, attribute.Bool(AttrForceSample, true)}, traced: true},
		{name: "POST /sync?trace=0 at ratio 1", syncRatio: 1, attrs: []attribute.KeyValue{origin, attribute.Bool(AttrForceSample, false)}, traced: false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			rec := tracetest.NewSpanRecorder()
			tp := sdktrace.NewTracerProvider(
				sdktrace.WithSampler(newSampler(SetupInput{SampleRate: 1, SyncSampleRate: tt.syncRatio})),
				sdktrace.WithIDGenerator(&allOnesIDs{}),
				sdktrace.WithSpanProcessor(rec),
			)
			t.Cleanup(func() { _ = tp.Shutdown(context.Background()) })

			ctx, root := tp.Tracer("sync").Start(t.Context(), "sync-incremental", trace.WithAttributes(tt.attrs...))
			_, child := tp.Tracer("sync").Start(ctx, "sync-upsert-org")
			child.End()
			root.End()

			var got []string
			for _, s := range rec.Ended() {
				got = append(got, s.Name())
			}
			var want []string
			if tt.traced {
				want = []string{"sync-upsert-org", "sync-incremental"}
			}
			if !slices.Equal(got, want) {
				t.Errorf("recorded spans = %v, want %v", got, want)
			}
		})
	}
}

func TestSetup_PrometheusExporter(t *testing.T) {
	// Find an available port to avoid conflicts with parallel tests.
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("finding free port: %v", err)
	}
	port := ln.Addr().(*net.TCPAddr).Port
	ln.Close()

	t.Setenv("OTEL_TRACES_EXPORTER", "none")
	t.Setenv("OTEL_METRICS_EXPORTER", "prometheus")
	t.Setenv("OTEL_EXPORTER_PROMETHEUS_PORT", fmt.Sprintf("%d", port))
	t.Setenv("OTEL_EXPORTER_PROMETHEUS_HOST", "127.0.0.1")
	t.Setenv("OTEL_LOGS_EXPORTER", "none")

	ctx := t.Context()
	out, err := Setup(ctx, SetupInput{
		ServiceName: "test-prometheus",
		SampleRate:  1.0,
	})
	if err != nil {
		t.Fatalf("Setup with prometheus exporter returned error: %v", err)
	}
	t.Cleanup(func() { _ = out.Shutdown(ctx) })

	// No wait is needed: autoexport binds the listener before Setup returns
	// and only starts server.Serve in a goroutine. The kernel queues the
	// connection in the accept backlog until Serve accepts it.

	// Verify the /metrics endpoint responds with Prometheus text format.
	resp, err := http.Get(fmt.Sprintf("http://127.0.0.1:%d/metrics", port))
	if err != nil {
		t.Fatalf("GET /metrics: %v", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		t.Fatalf("GET /metrics status = %d, want 200", resp.StatusCode)
	}

	body, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatalf("reading /metrics body: %v", err)
	}

	// Prometheus text format should contain at least the target_info metric
	// or HELP/TYPE declarations.
	bodyStr := string(body)
	if !strings.Contains(bodyStr, "# HELP") && !strings.Contains(bodyStr, "# TYPE") {
		t.Errorf("/metrics response does not contain Prometheus text format markers; got:\n%s", bodyStr[:min(len(bodyStr), 500)])
	}
}
