package obs

import (
	"context"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/metric"
	metricnoop "go.opentelemetry.io/otel/metric/noop"
	sdkmetric "go.opentelemetry.io/otel/sdk/metric"
	"go.opentelemetry.io/otel/sdk/metric/metricdata"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
	"go.opentelemetry.io/otel/trace"
)

// faultErr mimics an error with a stable code and category.
type faultErr struct{ code, category string }

func (e faultErr) Error() string         { return "fault " + e.code }
func (e faultErr) ErrorCode() string     { return e.code }
func (e faultErr) ErrorCategory() string { return e.category }

func setupMemory(t *testing.T, cfg Config) (*Providers, *tracetest.InMemoryExporter, *sdkmetric.ManualReader) {
	t.Helper()
	exp := tracetest.NewInMemoryExporter()
	reader := sdkmetric.NewManualReader()
	if cfg.ServiceName == "" {
		cfg.ServiceName = "test"
	}
	cfg.SpanExporter = exp
	cfg.MetricReader = reader
	p, err := Setup(context.Background(), cfg)
	if err != nil {
		t.Fatalf("Setup: %v", err)
	}
	t.Cleanup(func() { _ = p.Shutdown(context.Background()) })
	return p, exp, reader
}

func attrMap(kvs []attribute.KeyValue) map[string]string {
	m := make(map[string]string, len(kvs))
	for _, kv := range kvs {
		m[string(kv.Key)] = kv.Value.String()
	}
	return m
}

func TestSetupInvalid(t *testing.T) {
	tests := []struct {
		name string
		cfg  Config
	}{
		{"missing service name", Config{}},
		{"unknown sampler", Config{ServiceName: "s", Sampler: "sometimes"}},
		{"ratio below zero", Config{ServiceName: "s", Sampler: SamplerParentRatio, SampleRatio: -0.1}},
		{"ratio above one", Config{ServiceName: "s", Sampler: SamplerParentRatio, SampleRatio: 1.5}},
		{"negative interval", Config{ServiceName: "s", ExportInterval: -time.Second}},
		{"bad scheme", Config{ServiceName: "s", Endpoint: "ftp://collector:4318"}},
		{"no host", Config{ServiceName: "s", Endpoint: "http://"}},
		{"unparsable", Config{ServiceName: "s", Endpoint: "http://user:sec%ret@host"}},
		{"NaN ratio", Config{ServiceName: "s", Sampler: SamplerParentRatio, SampleRatio: math.NaN()}},
		{"port only", Config{ServiceName: "s", Endpoint: "http://:4318"}},
		{"user info", Config{ServiceName: "s", Endpoint: "https://user:pass@collector:4318"}},
		{"query", Config{ServiceName: "s", Endpoint: "https://collector:4318?api_key=x"}},
		{"empty query", Config{ServiceName: "s", Endpoint: "https://collector:4318?"}},
		{"fragment", Config{ServiceName: "s", Endpoint: "https://collector:4318#x"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			p, err := Setup(context.Background(), tt.cfg)
			if !errors.Is(err, ErrInvalidConfig) {
				t.Fatalf("err = %v, want ErrInvalidConfig", err)
			}
			if p != nil {
				t.Fatal("providers returned with error")
			}
		})
	}
}

func TestSetupDoesNotLeakEndpointInError(t *testing.T) {
	_, err := Setup(context.Background(), Config{ServiceName: "s", Endpoint: "ftp://user:hunter2@host"})
	if err == nil || strings.Contains(err.Error(), "hunter2") {
		t.Fatalf("err = %v", err)
	}
}

func TestSampler(t *testing.T) {
	sampledParent := trace.ContextWithSpanContext(context.Background(), spanContext(t))
	tests := []struct {
		name   string
		cfg    Config
		ctx    context.Context
		wantOK bool
	}{
		{"default samples roots", Config{}, context.Background(), true},
		{"parent always", Config{Sampler: SamplerParentAlways}, context.Background(), true},
		{"always", Config{Sampler: SamplerAlways}, context.Background(), true},
		{"never", Config{Sampler: SamplerNever}, sampledParent, false},
		{"ratio zero drops roots", Config{Sampler: SamplerParentRatio, SampleRatio: 0}, context.Background(), false},
		{"ratio zero follows sampled parent", Config{Sampler: SamplerParentRatio, SampleRatio: 0}, sampledParent, true},
		{"ratio one samples roots", Config{Sampler: SamplerParentRatio, SampleRatio: 1}, context.Background(), true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			p, _, _ := setupMemory(t, tt.cfg)
			_, span := StartSpan(tt.ctx, p.Tracer("t"), "s")
			defer span.End()
			if got := span.SpanContext().IsSampled(); got != tt.wantOK {
				t.Fatalf("sampled = %v, want %v", got, tt.wantOK)
			}
		})
	}
}

func TestResource(t *testing.T) {
	p, exp, _ := setupMemory(t, Config{ServiceName: "svc", ServiceVersion: "1.2.3", ServiceInstanceID: "pod-1"})
	_, span := StartSpan(context.Background(), p.Tracer("t"), "s")
	span.End()
	if err := p.ForceFlush(context.Background()); err != nil {
		t.Fatal(err)
	}
	spans := exp.GetSpans()
	if len(spans) != 1 {
		t.Fatalf("got %d spans", len(spans))
	}
	got := attrMap(spans[0].Resource.Attributes())
	for k, v := range map[string]string{"service.name": "svc", "service.version": "1.2.3", "service.instance.id": "pod-1", "telemetry.sdk.language": "go"} {
		if got[k] != v {
			t.Errorf("resource %s = %q, want %q", k, got[k], v)
		}
	}
}

func TestEnd(t *testing.T) {
	tests := []struct {
		name       string
		err        error
		wantStatus codes.Code
		wantAttrs  map[string]string
		absent     []string
		wantEvents int
	}{
		{name: "success", wantStatus: codes.Unset, absent: []string{AttrErrorCode, AttrErrorCategory}},
		{
			name:       "plain error",
			err:        errors.New("boom"),
			wantStatus: codes.Error,
			absent:     []string{AttrErrorCode, AttrErrorCategory},
			wantEvents: 1,
		},
		{
			name:       "wrapped coded error",
			err:        fmt.Errorf("query: %w", faultErr{"connector.rate_limited", "limit"}),
			wantStatus: codes.Error,
			wantAttrs:  map[string]string{AttrErrorCode: "connector.rate_limited", AttrErrorCategory: "limit"},
			wantEvents: 1,
		},
		{
			name:       "empty code is skipped",
			err:        faultErr{"", "internal"},
			wantStatus: codes.Error,
			wantAttrs:  map[string]string{AttrErrorCategory: "internal"},
			absent:     []string{AttrErrorCode},
			wantEvents: 1,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			p, exp, _ := setupMemory(t, Config{})
			_, span := StartSpan(context.Background(), p.Tracer("t"), "op",
				attribute.String(AttrConnectorUID, "github"))
			End(span, tt.err)
			if err := p.ForceFlush(context.Background()); err != nil {
				t.Fatal(err)
			}
			spans := exp.GetSpans()
			if len(spans) != 1 {
				t.Fatalf("got %d spans", len(spans))
			}
			s := spans[0]
			if s.Name != "op" {
				t.Errorf("name = %q", s.Name)
			}
			if s.Status.Code != tt.wantStatus {
				t.Errorf("status = %v, want %v", s.Status.Code, tt.wantStatus)
			}
			if tt.err != nil && s.Status.Description != safeMessage(tt.err) {
				t.Errorf("status description = %q", s.Status.Description)
			}
			if len(s.Events) != tt.wantEvents {
				t.Errorf("events = %d, want %d", len(s.Events), tt.wantEvents)
			}
			got := attrMap(s.Attributes)
			if got[AttrConnectorUID] != "github" {
				t.Errorf("start attribute missing: %v", got)
			}
			for k, v := range tt.wantAttrs {
				if got[k] != v {
					t.Errorf("%s = %q, want %q", k, got[k], v)
				}
			}
			for _, k := range tt.absent {
				if _, ok := got[k]; ok {
					t.Errorf("unexpected attribute %s", k)
				}
			}
		})
	}
}

func TestRecordErrorNil(t *testing.T) {
	p, exp, _ := setupMemory(t, Config{})
	_, span := StartSpan(context.Background(), p.Tracer("t"), "op")
	RecordError(span, nil)
	span.End()
	_ = p.ForceFlush(context.Background())
	if s := exp.GetSpans()[0]; s.Status.Code != codes.Unset || len(s.Events) != 0 {
		t.Fatalf("nil error recorded: %+v", s.Status)
	}
}

func TestStartSpanNilTracer(t *testing.T) {
	parent := trace.ContextWithSpanContext(context.Background(), spanContext(t))
	ctx, span := StartSpan(parent, nil, "op")
	defer End(span, errors.New("ignored"))
	if span.IsRecording() {
		t.Fatal("nil tracer span should not record")
	}
	// The non-recording span keeps the parent's trace, so log correlation
	// still works.
	if !trace.SpanFromContext(ctx).SpanContext().Equal(spanContext(t)) {
		t.Fatal("span context not propagated")
	}
}

func TestStartSpanChild(t *testing.T) {
	p, exp, _ := setupMemory(t, Config{})
	ctx, parent := StartSpan(context.Background(), p.Tracer("t"), "parent")
	_, child := StartSpan(ctx, p.Tracer("t"), "child")
	End(child, nil)
	End(parent, nil)
	_ = p.ForceFlush(context.Background())
	spans := exp.GetSpans()
	if len(spans) != 2 {
		t.Fatalf("got %d spans", len(spans))
	}
	if spans[0].Parent.SpanID() != spans[1].SpanContext.SpanID() {
		t.Fatal("child is not linked to parent")
	}
}

func TestSetResultStatus(t *testing.T) {
	p, exp, _ := setupMemory(t, Config{})
	_, span := StartSpan(context.Background(), p.Tracer("t"), "op")
	SetResultStatus(span, "partial", 1000)
	End(span, nil)
	_ = p.ForceFlush(context.Background())
	got := attrMap(exp.GetSpans()[0].Attributes)
	if got[AttrFrameStatus] != "partial" || got[AttrFrameRows] != "1000" {
		t.Fatalf("attributes = %v", got)
	}
}

func collect(t *testing.T, r *sdkmetric.ManualReader) map[string]metricdata.Metrics {
	t.Helper()
	var rm metricdata.ResourceMetrics
	if err := r.Collect(context.Background(), &rm); err != nil {
		t.Fatal(err)
	}
	out := map[string]metricdata.Metrics{}
	for _, sm := range rm.ScopeMetrics {
		for _, m := range sm.Metrics {
			out[m.Name] = m
		}
	}
	return out
}

func TestDependencyMetrics(t *testing.T) {
	tests := []struct {
		name       string
		calls      []error
		attrs      []attribute.KeyValue
		wantReqs   int64
		wantErrs   int64
		wantErrAtt map[string]string
	}{
		{name: "successes", calls: []error{nil, nil}, wantReqs: 2},
		{name: "attrs cannot relabel the dependency", calls: []error{nil}, attrs: []attribute.KeyValue{attribute.String(AttrDependency, "other")}, wantReqs: 1},
		{name: "plain error", calls: []error{nil, errors.New("x")}, wantReqs: 2, wantErrs: 1},
		{
			name:       "coded error with operation",
			calls:      []error{fmt.Errorf("w: %w", faultErr{"upstream.timeout", "retryable"})},
			attrs:      []attribute.KeyValue{attribute.String(AttrOperation, "listIssues")},
			wantReqs:   1,
			wantErrs:   1,
			wantErrAtt: map[string]string{AttrErrorCode: "upstream.timeout", AttrErrorCategory: "retryable", AttrOperation: "listIssues"},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			p, _, reader := setupMemory(t, Config{})
			m, err := NewDependencyMetrics(p.Meter("t"), "github")
			if err != nil {
				t.Fatal(err)
			}
			for _, e := range tt.calls {
				m.Record(context.Background(), 250*time.Millisecond, e, tt.attrs...)
			}
			got := collect(t, reader)

			reqs := got[MetricDependencyRequests]
			if reqs.Unit != "{request}" {
				t.Errorf("requests unit = %q", reqs.Unit)
			}
			sum := reqs.Data.(metricdata.Sum[int64])
			if len(sum.DataPoints) != 1 || sum.DataPoints[0].Value != tt.wantReqs {
				t.Fatalf("requests = %+v, want %d", sum.DataPoints, tt.wantReqs)
			}
			if v, _ := sum.DataPoints[0].Attributes.Value(AttrDependency); v.AsString() != "github" {
				t.Errorf("dependency attribute = %q", v.AsString())
			}

			hist := got[MetricDependencyDuration]
			if hist.Unit != "s" {
				t.Errorf("duration unit = %q", hist.Unit)
			}
			h := hist.Data.(metricdata.Histogram[float64])
			if len(h.DataPoints) != 1 || h.DataPoints[0].Count != uint64(tt.wantReqs) || h.DataPoints[0].Sum != 0.25*float64(tt.wantReqs) {
				t.Fatalf("duration = %+v", h.DataPoints)
			}

			errsMetric, ok := got[MetricDependencyErrors]
			if tt.wantErrs == 0 {
				if ok {
					t.Fatalf("unexpected errors metric %+v", errsMetric)
				}
				return
			}
			es := errsMetric.Data.(metricdata.Sum[int64])
			if len(es.DataPoints) != 1 || es.DataPoints[0].Value != tt.wantErrs {
				t.Fatalf("errors = %+v, want %d", es.DataPoints, tt.wantErrs)
			}
			attrs := attrMap(es.DataPoints[0].Attributes.ToSlice())
			for k, v := range tt.wantErrAtt {
				if attrs[k] != v {
					t.Errorf("errors %s = %q, want %q", k, attrs[k], v)
				}
			}
		})
	}
}

func TestDependencyMetricsNilMeter(t *testing.T) {
	m, err := NewDependencyMetrics(nil, "db")
	if err != nil {
		t.Fatal(err)
	}
	m.Record(context.Background(), time.Second, errors.New("x"))
}

// failingMeter fails to create the instrument named fail.
type failingMeter struct {
	metric.Meter
	fail string
}

var errInstrument = errors.New("instrument failed")

func (f failingMeter) Int64Counter(name string, opts ...metric.Int64CounterOption) (metric.Int64Counter, error) {
	if name == f.fail {
		return nil, errInstrument
	}
	return f.Meter.Int64Counter(name, opts...)
}

func (f failingMeter) Float64Histogram(name string, opts ...metric.Float64HistogramOption) (metric.Float64Histogram, error) {
	if name == f.fail {
		return nil, errInstrument
	}
	return f.Meter.Float64Histogram(name, opts...)
}

func TestNewDependencyMetricsErrors(t *testing.T) {
	for _, name := range []string{MetricDependencyRequests, MetricDependencyErrors, MetricDependencyDuration} {
		t.Run(name, func(t *testing.T) {
			_, err := NewDependencyMetrics(failingMeter{Meter: metricnoop.NewMeterProvider().Meter(""), fail: name}, "db")
			if !errors.Is(err, errInstrument) {
				t.Fatalf("err = %v", err)
			}
		})
	}
}

// otlpReceiver records the paths and headers of OTLP export requests.
type otlpReceiver struct {
	mu      sync.Mutex
	paths   map[string]int
	headers []string
}

func (o *otlpReceiver) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	_, _ = io.Copy(io.Discard, r.Body)
	o.mu.Lock()
	o.paths[r.URL.Path]++
	o.headers = append(o.headers, r.Header.Get("X-Token"))
	o.mu.Unlock()
	w.WriteHeader(http.StatusOK)
}

func TestSetupOTLPHTTP(t *testing.T) {
	recv := &otlpReceiver{paths: map[string]int{}}
	srv := httptest.NewServer(recv)
	defer srv.Close()

	p, err := Setup(context.Background(), Config{
		ServiceName: "svc",
		Endpoint:    srv.URL + "/otlp",
		Headers:     map[string]string{"X-Token": "abc"},
	})
	if err != nil {
		t.Fatal(err)
	}
	_, span := StartSpan(context.Background(), p.Tracer("t"), "op")
	End(span, nil)
	c, _ := p.Meter("t").Int64Counter("c")
	c.Add(context.Background(), 1)

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := p.Shutdown(ctx); err != nil {
		t.Fatalf("Shutdown: %v", err)
	}
	recv.mu.Lock()
	defer recv.mu.Unlock()
	if recv.paths["/otlp/v1/traces"] == 0 || recv.paths["/otlp/v1/metrics"] == 0 {
		t.Fatalf("paths = %v", recv.paths)
	}
	for _, h := range recv.headers {
		if h != "abc" {
			t.Fatalf("header = %q", h)
		}
	}
}

func TestShutdownDeadline(t *testing.T) {
	p, err := Setup(context.Background(), Config{ServiceName: "svc", Endpoint: "http://127.0.0.1:1"})
	if err != nil {
		t.Fatal(err)
	}
	_, span := StartSpan(context.Background(), p.Tracer("t"), "op")
	span.End()
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := p.Shutdown(ctx); err == nil {
		t.Fatal("expected an error from a cancelled shutdown")
	}
}

func TestProvidersAccessorsAndGlobal(t *testing.T) {
	p, _, _ := setupMemory(t, Config{})
	if p.TracerProvider() == nil || p.MeterProvider() == nil {
		t.Fatal("nil provider")
	}
	prevTP, prevMP, prevProp := otel.GetTracerProvider(), otel.GetMeterProvider(), otel.GetTextMapPropagator()
	t.Cleanup(func() {
		otel.SetTracerProvider(prevTP)
		otel.SetMeterProvider(prevMP)
		otel.SetTextMapPropagator(prevProp)
	})
	p.SetGlobal()
	if otel.GetTracerProvider() != p.TracerProvider() || otel.GetMeterProvider() != p.MeterProvider() {
		t.Fatal("globals not set")
	}
	fields := otel.GetTextMapPropagator().Fields()
	if len(fields) < 2 {
		t.Fatalf("propagator fields = %v", fields)
	}
}

func TestSetupDoesNotSetGlobals(t *testing.T) {
	before := otel.GetTracerProvider()
	_, _, _ = setupMemory(t, Config{})
	if otel.GetTracerProvider() != before {
		t.Fatal("Setup changed the global tracer provider")
	}
}

func TestRecordErrorNeverExportsErrorText(t *testing.T) {
	const secret = "hunter2"
	errs := []error{
		fmt.Errorf("fetch: %w", &url.Error{Op: "Get", URL: "https://api.example.com/x?token=" + secret, Err: errors.New("timeout")}),
		fmt.Errorf("query %s: %w", secret, faultErr{"connector.unavailable", "retryable"}),
	}
	for _, err := range errs {
		p, exp, _ := setupMemory(t, Config{})
		_, span := StartSpan(context.Background(), p.Tracer("t"), "op")
		End(span, err)
		if err := p.ForceFlush(context.Background()); err != nil {
			t.Fatal(err)
		}
		s := exp.GetSpans()[0]
		if strings.Contains(s.Status.Description, secret) {
			t.Errorf("status leaked: %q", s.Status.Description)
		}
		for _, ev := range s.Events {
			for _, a := range ev.Attributes {
				if strings.Contains(a.Value.String(), secret) {
					t.Errorf("event %s attribute %s leaked: %q", ev.Name, a.Key, a.Value.String())
				}
			}
		}
	}
}

type nilSafeErr struct{ code, category string }

func (e *nilSafeErr) Error() string { return "nil-safe" }
func (e *nilSafeErr) ErrorCode() string {
	if e == nil {
		return ""
	}
	return e.code
}
func (e *nilSafeErr) ErrorCategory() string {
	if e == nil {
		return ""
	}
	return e.category
}

func TestErrorAttrsSkipTypedNil(t *testing.T) {
	var typedNil *nilSafeErr
	real := faultErr{"connector.unavailable", "retryable"}
	for name, err := range map[string]error{
		"join":         errors.Join(typedNil, real),
		"wrapped join": fmt.Errorf("op: %w", errors.Join(io.EOF, typedNil, real)),
		"multi %w":     fmt.Errorf("%w; %w", typedNil, real),
	} {
		t.Run(name, func(t *testing.T) {
			got := map[string]string{}
			for _, kv := range errorAttrs(err) {
				got[string(kv.Key)] = kv.Value.AsString()
			}
			if got[AttrErrorCode] != "connector.unavailable" || got[AttrErrorCategory] != "retryable" {
				t.Errorf("attrs = %v", got)
			}
			if msg := safeMessage(err); msg != "connector.unavailable" {
				t.Errorf("safeMessage = %q", msg)
			}
		})
	}
}
