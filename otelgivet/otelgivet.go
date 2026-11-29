// Package otelgivet instruments givet runs with OpenTelemetry: a span and
// duration metrics per node.
//
//	ins := otelgivet.New(otelgivet.WithTracerProvider(tp))
//	err := givet.Run(ctx, reg, givet.Instrumented(ins, givet.ProfileLabels()), ...)
//
// Each node's span is a child of the span in the context passed to Run,
// typically the server span of the request, and covers only the node's own
// work: it starts once the node's inputs are ready. Spans of nodes are
// siblings rather than nested by dependency, since a node gets the run's
// context, not the context of whichever node first needed it. A node's
// HTTP or database calls, made with the context it receives, nest under
// its span.
//
// A node that was skipped because an input failed gets a zero-length span
// with an error status, so a trace shows why it never ran.
package otelgivet

import (
	"context"

	"github.com/victorystick/givet"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/metric"
	"go.opentelemetry.io/otel/trace"
)

// ScopeName is the instrumentation scope of the tracer and meter.
const ScopeName = "github.com/victorystick/givet/otelgivet"

// Attribute keys set on spans and metrics. Their values come from Go types
// and the registry, never from request data, so their cardinality is
// bounded by the number of nodes.
const (
	NodeKey    = attribute.Key("givet.node")         // the node's name, such as "petclinic.Pet"
	OutputKey  = attribute.Key("givet.node.output")  // true for an Out output
	LazyKey    = attribute.Key("givet.node.lazy")    // true if started by Lazy.Get
	OutcomeKey = attribute.Key("givet.node.outcome") // "ok", "error" or "skipped"
	WaitedKey  = attribute.Key("givet.node.waited")  // seconds spent waiting for inputs
)

type config struct {
	tp trace.TracerProvider
	mp metric.MeterProvider
}

// An Option configures New.
type Option func(*config)

// WithTracerProvider sets the TracerProvider. The default, also used when tp
// is nil, is the global one from otel.GetTracerProvider.
func WithTracerProvider(tp trace.TracerProvider) Option {
	return func(c *config) {
		if tp != nil {
			c.tp = tp
		}
	}
}

// WithMeterProvider sets the MeterProvider. The default, also used when mp
// is nil, is the global one from otel.GetMeterProvider.
func WithMeterProvider(mp metric.MeterProvider) Option {
	return func(c *config) {
		if mp != nil {
			c.mp = mp
		}
	}
}

// secondsBuckets are the default histogram boundaries, in seconds, from
// OpenTelemetry's semantic conventions for HTTP durations. Without them, the
// SDK's defaults (0, 5, 10, 25, ... 10000) assume milliseconds and would put
// nearly every node in one bucket. An application's Views override them.
var secondsBuckets = []float64{0.005, 0.01, 0.025, 0.05, 0.075, 0.1, 0.25, 0.5, 0.75, 1, 2.5, 5, 7.5, 10}

type instrument struct {
	tracer trace.Tracer
	ran    metric.Float64Histogram
	waited metric.Float64Histogram
}

// New returns a givet.Instrument that records a span per node and two
// histograms, givet.node.duration (time in the provider) and
// givet.node.wait.duration (time waiting for inputs), both in seconds and
// with the node and outcome as attributes.
//
// Create it once at startup and pass it to every Run.
func New(opts ...Option) givet.Instrument {
	c := config{tp: otel.GetTracerProvider(), mp: otel.GetMeterProvider()}
	for _, o := range opts {
		o(&c)
	}
	meter := c.mp.Meter(ScopeName)
	ran, err := meter.Float64Histogram("givet.node.duration",
		metric.WithUnit("s"),
		metric.WithDescription("Time a givet node spent in its provider."),
		metric.WithExplicitBucketBoundaries(secondsBuckets...))
	if err != nil {
		otel.Handle(err)
	}
	waited, err := meter.Float64Histogram("givet.node.wait.duration",
		metric.WithUnit("s"),
		metric.WithDescription("Time a givet node spent waiting for its inputs."),
		metric.WithExplicitBucketBoundaries(secondsBuckets...))
	if err != nil {
		otel.Handle(err)
	}
	return &instrument{tracer: c.tp.Tracer(ScopeName), ran: ran, waited: waited}
}

func (in *instrument) StartNode(ctx context.Context, n givet.Node) (context.Context, func(givet.Result)) {
	node := NodeKey.String(n.Name)
	ctx, span := in.tracer.Start(ctx, n.Name,
		trace.WithSpanKind(trace.SpanKindInternal),
		trace.WithAttributes(node, OutputKey.Bool(n.Output), LazyKey.Bool(n.Lazy)))

	return ctx, func(res givet.Result) {
		outcome := "ok"
		switch {
		case res.Skipped:
			outcome = "skipped"
		case res.Err != nil:
			outcome = "error"
		}
		span.SetAttributes(OutcomeKey.String(outcome), WaitedKey.Float64(res.Waited.Seconds()))
		if res.Err != nil {
			span.RecordError(res.Err)
			span.SetStatus(codes.Error, res.Err.Error())
		}
		span.End()

		// Use a context without the run's cancellation: the run may
		// already be cancelled, and the measurement must still count.
		mctx := context.WithoutCancel(ctx)
		attrs := metric.WithAttributes(node, OutcomeKey.String(outcome))
		if in.waited != nil {
			in.waited.Record(mctx, res.Waited.Seconds(), attrs)
		}
		if in.ran != nil && !res.Skipped {
			in.ran.Record(mctx, res.Ran.Seconds(), attrs)
		}
	}
}
