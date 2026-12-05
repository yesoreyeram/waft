package obs

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"time"

	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/exporters/otlp/otlpmetric/otlpmetrichttp"
	"go.opentelemetry.io/otel/exporters/otlp/otlptrace/otlptracehttp"
	"go.opentelemetry.io/otel/metric"
	"go.opentelemetry.io/otel/propagation"
	sdkmetric "go.opentelemetry.io/otel/sdk/metric"
	"go.opentelemetry.io/otel/sdk/resource"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/trace"
)

// ErrInvalidConfig is wrapped by the errors [Setup] returns for an invalid
// [Config].
var ErrInvalidConfig = errors.New("obs: invalid telemetry config")

// Sampler selects how spans are sampled. The values match the
// OTEL_TRACES_SAMPLER names of the OpenTelemetry specification.
type Sampler string

const (
	// SamplerParentAlways samples a span when its parent was sampled, and
	// samples every root span. It is the default (the empty value).
	SamplerParentAlways Sampler = "parentbased_always_on"
	// SamplerAlways samples every span.
	SamplerAlways Sampler = "always_on"
	// SamplerNever samples no span.
	SamplerNever Sampler = "always_off"
	// SamplerParentRatio samples a span when its parent was sampled, and a
	// fraction [Config.SampleRatio] of root spans, chosen by trace id.
	SamplerParentRatio Sampler = "parentbased_traceidratio"
)

// DefaultExportInterval is how often metrics are exported when
// [Config.ExportInterval] is zero.
const DefaultExportInterval = time.Minute

// Config configures [Setup].
type Config struct {
	// ServiceName is the service.name resource attribute. Required.
	ServiceName string
	// ServiceVersion is the service.version resource attribute. Optional.
	ServiceVersion string
	// ServiceInstanceID is the service.instance.id resource attribute, for
	// example a host or pod name. Optional.
	ServiceInstanceID string

	// Endpoint is the base URL of an OTLP/HTTP receiver, for example
	// "http://localhost:4318". Traces are sent to Endpoint + "/v1/traces"
	// and metrics to Endpoint + "/v1/metrics". An http scheme sends in
	// plain text, https uses TLS. Empty means nothing is exported over the
	// network.
	Endpoint string
	// Headers are sent with every export request, for example an
	// authorization header. They are never logged.
	Headers map[string]string

	// Sampler selects the sampling strategy. Empty means
	// [SamplerParentAlways].
	Sampler Sampler
	// SampleRatio is the fraction of root spans sampled by
	// [SamplerParentRatio], from 0 to 1.
	SampleRatio float64

	// ExportInterval is how often metrics are exported. Zero means
	// [DefaultExportInterval].
	ExportInterval time.Duration

	// SpanExporter, when set, receives finished spans in addition to the
	// OTLP exporter. Use it for tests (tracetest.InMemoryExporter) or for
	// another backend.
	SpanExporter sdktrace.SpanExporter
	// MetricReader, when set, is registered in addition to the OTLP
	// exporter. Use it for tests (sdkmetric.ManualReader) or for another
	// backend.
	MetricReader sdkmetric.Reader
}

// Providers holds the tracer and meter providers built by [Setup]. Call
// [Providers.Shutdown] before the process exits to flush buffered data.
type Providers struct {
	tp *sdktrace.TracerProvider
	mp *sdkmetric.MeterProvider
}

// Setup builds a tracer provider and a meter provider from cfg. It does not
// register them globally; pass the providers (or tracers and meters made
// from them) to the code that needs them, or call [Providers.SetGlobal].
//
// When cfg.Endpoint is empty, spans are still created and sampled, so trace
// ids reach logs, but nothing is exported unless cfg.SpanExporter or
// cfg.MetricReader is set. Setup does not read OTEL_* environment variables
// for the resource; the OTLP exporters still read OTEL_EXPORTER_OTLP_*
// variables for settings that cfg does not set, such as timeouts.
func Setup(ctx context.Context, cfg Config) (*Providers, error) {
	sampler, err := cfg.sampler()
	if err != nil {
		return nil, err
	}
	if cfg.ServiceName == "" {
		return nil, fmt.Errorf("%w: service name is required", ErrInvalidConfig)
	}
	if cfg.ExportInterval < 0 {
		return nil, fmt.Errorf("%w: export interval must not be negative", ErrInvalidConfig)
	}
	var tracesURL, metricsURL string
	if cfg.Endpoint != "" {
		if tracesURL, metricsURL, err = otlpURLs(cfg.Endpoint); err != nil {
			return nil, err
		}
	}

	res, err := resource.New(ctx,
		resource.WithTelemetrySDK(),
		resource.WithAttributes(cfg.resourceAttrs()...),
	)
	if err != nil {
		return nil, fmt.Errorf("obs: build resource: %w", err)
	}

	tpOpts := []sdktrace.TracerProviderOption{
		sdktrace.WithResource(res),
		sdktrace.WithSampler(sampler),
	}
	mpOpts := []sdkmetric.Option{sdkmetric.WithResource(res)}

	if cfg.Endpoint != "" {
		te, err := otlptracehttp.New(ctx,
			otlptracehttp.WithEndpointURL(tracesURL),
			otlptracehttp.WithHeaders(cfg.Headers),
		)
		if err != nil {
			return nil, fmt.Errorf("obs: create OTLP trace exporter: %w", err)
		}
		me, err := otlpmetrichttp.New(ctx,
			otlpmetrichttp.WithEndpointURL(metricsURL),
			otlpmetrichttp.WithHeaders(cfg.Headers),
		)
		if err != nil {
			_ = te.Shutdown(ctx)
			return nil, fmt.Errorf("obs: create OTLP metric exporter: %w", err)
		}
		interval := cfg.ExportInterval
		if interval == 0 {
			interval = DefaultExportInterval
		}
		tpOpts = append(tpOpts, sdktrace.WithBatcher(te))
		mpOpts = append(mpOpts, sdkmetric.WithReader(
			sdkmetric.NewPeriodicReader(me, sdkmetric.WithInterval(interval)),
		))
	}
	if cfg.SpanExporter != nil {
		tpOpts = append(tpOpts, sdktrace.WithBatcher(cfg.SpanExporter))
	}
	if cfg.MetricReader != nil {
		mpOpts = append(mpOpts, sdkmetric.WithReader(cfg.MetricReader))
	}

	return &Providers{
		tp: sdktrace.NewTracerProvider(tpOpts...),
		mp: sdkmetric.NewMeterProvider(mpOpts...),
	}, nil
}

func (cfg Config) sampler() (sdktrace.Sampler, error) {
	switch cfg.Sampler {
	case "", SamplerParentAlways:
		return sdktrace.ParentBased(sdktrace.AlwaysSample()), nil
	case SamplerAlways:
		return sdktrace.AlwaysSample(), nil
	case SamplerNever:
		return sdktrace.NeverSample(), nil
	case SamplerParentRatio:
		if !(cfg.SampleRatio >= 0 && cfg.SampleRatio <= 1) { // also rejects NaN
			return nil, fmt.Errorf("%w: sample ratio %v is outside [0, 1]", ErrInvalidConfig, cfg.SampleRatio)
		}
		return sdktrace.ParentBased(sdktrace.TraceIDRatioBased(cfg.SampleRatio)), nil
	default:
		return nil, fmt.Errorf("%w: unknown sampler %q", ErrInvalidConfig, cfg.Sampler)
	}
}

func (cfg Config) resourceAttrs() []attribute.KeyValue {
	attrs := []attribute.KeyValue{attribute.String("service.name", cfg.ServiceName)}
	if cfg.ServiceVersion != "" {
		attrs = append(attrs, attribute.String("service.version", cfg.ServiceVersion))
	}
	if cfg.ServiceInstanceID != "" {
		attrs = append(attrs, attribute.String("service.instance.id", cfg.ServiceInstanceID))
	}
	return attrs
}

// otlpURLs validates the base endpoint and returns the signal URLs. The
// error never includes the endpoint itself, which may carry credentials.
func otlpURLs(endpoint string) (traces, metrics string, err error) {
	u, err := url.Parse(endpoint)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Hostname() == "" {
		return "", "", fmt.Errorf("%w: endpoint must be an http or https URL with a host", ErrInvalidConfig)
	}
	// The OTLP exporters drop user info, query and fragment, so a credential
	// put there would silently not be sent. Authentication goes in Headers.
	if u.User != nil || u.RawQuery != "" || u.ForceQuery || u.Fragment != "" {
		return "", "", fmt.Errorf("%w: endpoint must not contain user info, a query or a fragment; put credentials in Config.Headers", ErrInvalidConfig)
	}
	return u.JoinPath("v1", "traces").String(), u.JoinPath("v1", "metrics").String(), nil
}

// Tracer returns a named tracer, usually named after the package that uses
// it, for example "github.com/yesoreyeram/waft/engine".
func (p *Providers) Tracer(name string, opts ...trace.TracerOption) trace.Tracer {
	return p.tp.Tracer(name, opts...)
}

// Meter returns a named meter, usually named after the package that uses
// it.
func (p *Providers) Meter(name string, opts ...metric.MeterOption) metric.Meter {
	return p.mp.Meter(name, opts...)
}

// TracerProvider returns the tracer provider, for libraries that take a
// trace.TracerProvider.
func (p *Providers) TracerProvider() trace.TracerProvider { return p.tp }

// MeterProvider returns the meter provider, for libraries that take a
// metric.MeterProvider.
func (p *Providers) MeterProvider() metric.MeterProvider { return p.mp }

// SetGlobal registers the providers and a W3C trace context and baggage
// propagator as the OpenTelemetry globals. Only the program's main package
// (in Waft, the server) should call it; libraries must take providers as
// arguments instead.
func (p *Providers) SetGlobal() {
	otel.SetTracerProvider(p.tp)
	otel.SetMeterProvider(p.mp)
	otel.SetTextMapPropagator(propagation.NewCompositeTextMapPropagator(
		propagation.TraceContext{}, propagation.Baggage{},
	))
}

// ForceFlush exports all buffered spans and metrics now. It returns when
// the export is done or ctx is done.
func (p *Providers) ForceFlush(ctx context.Context) error {
	return errors.Join(p.tp.ForceFlush(ctx), p.mp.ForceFlush(ctx))
}

// Shutdown flushes buffered spans and metrics and stops the exporters. It
// gives up when ctx is done, so give ctx a deadline. After Shutdown, the
// providers produce no telemetry.
func (p *Providers) Shutdown(ctx context.Context) error {
	return errors.Join(p.tp.Shutdown(ctx), p.mp.Shutdown(ctx))
}
