package obs_test

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"time"

	"go.opentelemetry.io/otel/attribute"
	sdkmetric "go.opentelemetry.io/otel/sdk/metric"
	"go.opentelemetry.io/otel/sdk/metric/metricdata"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"

	"github.com/yesoreyeram/waft/obs"
)

func ExampleNewLogger() {
	logger := obs.NewLogger(obs.Options{
		Format: obs.FormatJSON,
		Level:  slog.LevelInfo,
		Attrs:  []slog.Attr{slog.String("service", "waft")},
	})

	ctx := obs.WithRunID(context.Background(), "run-42")
	ctx = obs.WithTenant(ctx, "acme")
	// Every record logged with ctx carries waft.run.id and waft.tenant.
	logger.InfoContext(ctx, "query started")
}

func ExampleNewContextHandler() {
	// Drop the time so the output is stable.
	noTime := func(_ []string, a slog.Attr) slog.Attr {
		if a.Key == slog.TimeKey {
			return slog.Attr{}
		}
		return a
	}
	h := slog.NewTextHandler(os.Stdout, &slog.HandlerOptions{ReplaceAttr: noTime})
	logger := slog.New(obs.NewContextHandler(h))

	ctx := obs.WithRunID(context.Background(), "run-42")
	ctx = obs.WithNodeID(ctx, "fetch")
	logger.InfoContext(ctx, "node finished", "rows", 3)
	// Output:
	// level=INFO msg="node finished" rows=3 waft.run.id=run-42 waft.node.id=fetch
}

func ExampleSetup() {
	ctx := context.Background()
	// An empty Endpoint exports nothing over the network; here spans go to
	// an in-memory exporter instead.
	spans := tracetest.NewInMemoryExporter()
	providers, err := obs.Setup(ctx, obs.Config{
		ServiceName:  "waft-server",
		Sampler:      obs.SamplerParentRatio,
		SampleRatio:  1,
		SpanExporter: spans,
	})
	if err != nil {
		fmt.Println(err)
		return
	}

	tracer := providers.Tracer("example")
	_, span := obs.StartSpan(ctx, tracer, "connector.query",
		attribute.String(obs.AttrConnectorUID, "github"))
	obs.SetResultStatus(span, "complete", 3)
	obs.End(span, nil)

	// Flush before reading: the in-memory exporter forgets its spans on
	// Shutdown.
	if err := providers.ForceFlush(ctx); err != nil {
		fmt.Println(err)
	}
	for _, s := range spans.GetSpans() {
		fmt.Println(s.Name, len(s.Attributes), "attributes")
	}

	shutdownCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	if err := providers.Shutdown(shutdownCtx); err != nil {
		fmt.Println(err)
	}
	// Output:
	// connector.query 3 attributes
}

// codedError is an error with a stable code and category, like the errors
// of the faults module.
type codedError struct{}

func (codedError) Error() string         { return "rate limited" }
func (codedError) ErrorCode() string     { return "connector.rate_limited" }
func (codedError) ErrorCategory() string { return "limit" }

func ExampleEnd() {
	spans := tracetest.NewInMemoryExporter()
	providers, _ := obs.Setup(context.Background(), obs.Config{ServiceName: "example", SpanExporter: spans})

	_, span := obs.StartSpan(context.Background(), providers.Tracer("example"), "fetch")
	obs.End(span, fmt.Errorf("fetch page 2: %w", codedError{}))

	_ = providers.ForceFlush(context.Background())
	defer providers.Shutdown(context.Background())
	s := spans.GetSpans()[0]
	fmt.Println(s.Status.Code, s.Status.Description)
	for _, kv := range s.Attributes {
		fmt.Println(kv.Key, "=", kv.Value.AsString())
	}
	// Output:
	// Error fetch page 2: rate limited
	// waft.error.code = connector.rate_limited
	// waft.error.category = limit
}

func ExampleDependencyMetrics() {
	reader := sdkmetric.NewManualReader()
	providers, _ := obs.Setup(context.Background(), obs.Config{ServiceName: "example", MetricReader: reader})
	defer providers.Shutdown(context.Background())

	deps, err := obs.NewDependencyMetrics(providers.Meter("example"), "github")
	if err != nil {
		fmt.Println(err)
		return
	}
	ctx := context.Background()
	deps.Record(ctx, 120*time.Millisecond, nil, attribute.String(obs.AttrOperation, "listIssues"))
	deps.Record(ctx, 2*time.Second, errors.New("timeout"), attribute.String(obs.AttrOperation, "listIssues"))

	var rm metricdata.ResourceMetrics
	_ = reader.Collect(ctx, &rm)
	for _, m := range rm.ScopeMetrics[0].Metrics {
		switch d := m.Data.(type) {
		case metricdata.Sum[int64]:
			fmt.Println(m.Name, d.DataPoints[0].Value)
		case metricdata.Histogram[float64]:
			fmt.Println(m.Name, d.DataPoints[0].Count, "calls", d.DataPoints[0].Sum, m.Unit)
		}
	}
	// Unordered output:
	// waft.dependency.requests 2
	// waft.dependency.duration 2 calls 2.12 s
	// waft.dependency.errors 1
}
