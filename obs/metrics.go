package obs

import (
	"context"
	"fmt"
	"slices"
	"time"

	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/metric"
	"go.opentelemetry.io/otel/metric/noop"
)

// durationBuckets are the histogram bounds, in seconds, for dependency
// calls: from 5 ms to 1 minute.
var durationBuckets = []float64{0.005, 0.01, 0.025, 0.05, 0.1, 0.25, 0.5, 1, 2.5, 5, 10, 30, 60}

// DependencyMetrics records RED metrics (rate, errors, duration) for calls
// to one outside dependency, such as an upstream API or a database. Every
// measurement carries [AttrDependency]. It is safe for concurrent use.
//
// The instruments are:
//   - [MetricDependencyRequests]: counter of calls, unit {request}
//   - [MetricDependencyErrors]: counter of failed calls, unit {error},
//     with [AttrErrorCode] and [AttrErrorCategory] when the error has them
//   - [MetricDependencyDuration]: histogram of call durations, unit s
type DependencyMetrics struct {
	dependency attribute.KeyValue
	requests   metric.Int64Counter
	errors     metric.Int64Counter
	duration   metric.Float64Histogram
}

// NewDependencyMetrics creates the instruments on meter for the named
// dependency. A nil meter records nothing.
func NewDependencyMetrics(meter metric.Meter, dependency string) (*DependencyMetrics, error) {
	if meter == nil {
		meter = noop.NewMeterProvider().Meter("")
	}
	requests, err := meter.Int64Counter(MetricDependencyRequests,
		metric.WithDescription("Number of calls to a dependency."),
		metric.WithUnit("{request}"))
	if err != nil {
		return nil, fmt.Errorf("obs: create %s: %w", MetricDependencyRequests, err)
	}
	errs, err := meter.Int64Counter(MetricDependencyErrors,
		metric.WithDescription("Number of failed calls to a dependency."),
		metric.WithUnit("{error}"))
	if err != nil {
		return nil, fmt.Errorf("obs: create %s: %w", MetricDependencyErrors, err)
	}
	duration, err := meter.Float64Histogram(MetricDependencyDuration,
		metric.WithDescription("Duration of calls to a dependency."),
		metric.WithUnit("s"),
		metric.WithExplicitBucketBoundaries(durationBuckets...))
	if err != nil {
		return nil, fmt.Errorf("obs: create %s: %w", MetricDependencyDuration, err)
	}
	return &DependencyMetrics{
		dependency: attribute.String(AttrDependency, dependency),
		requests:   requests,
		errors:     errs,
		duration:   duration,
	}, nil
}

// Record records one call that took d and ended with err (nil for
// success). The optional attrs, such as [AttrOperation], are added to every
// measurement; keep their values to a small, fixed set to bound metric
// cardinality.
func (m *DependencyMetrics) Record(ctx context.Context, d time.Duration, err error, attrs ...attribute.KeyValue) {
	// The dependency goes last: attribute sets keep the last value of a
	// key, so attrs can never relabel which dependency is measured.
	all := append(slices.Clone(attrs), m.dependency)
	set := metric.WithAttributes(all...)
	m.requests.Add(ctx, 1, set)
	m.duration.Record(ctx, d.Seconds(), set)
	if err != nil {
		m.errors.Add(ctx, 1, metric.WithAttributes(slices.Concat(all, errorAttrs(err))...))
	}
}
