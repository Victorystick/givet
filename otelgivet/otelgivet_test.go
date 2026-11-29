package otelgivet_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/victorystick/givet"
	"github.com/victorystick/givet/otelgivet"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	sdkmetric "go.opentelemetry.io/otel/sdk/metric"
	"go.opentelemetry.io/otel/sdk/metric/metricdata"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
	"go.opentelemetry.io/otel/trace"
)

type (
	Profile struct{ Name string }
	Avatar  string
	Broken  int
	Page    string
)

func TestSpansAndMetrics(t *testing.T) {
	spans := tracetest.NewSpanRecorder()
	tp := sdktrace.NewTracerProvider(sdktrace.WithSpanProcessor(spans))
	metrics := sdkmetric.NewManualReader()
	mp := sdkmetric.NewMeterProvider(sdkmetric.WithReader(metrics))

	var profileSpan trace.SpanContext
	reg := givet.NewRegistry()
	givet.Provide(reg, func(ctx context.Context, _ struct{}) (Profile, error) {
		profileSpan = trace.SpanContextFromContext(ctx)
		time.Sleep(10 * time.Millisecond)
		return Profile{"Ada"}, nil
	})
	givet.Provide(reg, func(ctx context.Context, _ struct{}) (Avatar, error) {
		return "", errors.New("avatar service down")
	})
	givet.Provide(reg, func(ctx context.Context, in struct{ A Avatar }) (Broken, error) {
		t.Error("Broken called despite a failed input")
		return 0, nil
	})
	givet.Provide(reg, func(ctx context.Context, in struct {
		P Profile
		A givet.Try[Avatar]
	}) (Page, error) {
		return Page("Hi " + in.P.Name), nil
	})

	ctx, root := tp.Tracer("test").Start(context.Background(), "request")
	var page Page
	var broken Broken
	err := givet.Run(ctx, reg,
		givet.Instrumented(otelgivet.New(
			otelgivet.WithTracerProvider(tp),
			otelgivet.WithMeterProvider(mp),
		)),
		givet.Into(&page),
		givet.Into(&broken),
	)
	root.End()
	if err == nil || page != "Hi Ada" {
		t.Fatalf("page, err = %q, %v; want the page and Broken's error", page, err)
	}

	byName := map[string]sdktrace.ReadOnlySpan{}
	for _, s := range spans.Ended() {
		byName[s.Name()] = s
	}
	attrs := func(s sdktrace.ReadOnlySpan) map[attribute.Key]attribute.Value {
		m := map[attribute.Key]attribute.Value{}
		for _, kv := range s.Attributes() {
			m[kv.Key] = kv.Value
		}
		return m
	}

	for _, name := range []string{"otelgivet_test.Profile", "otelgivet_test.Avatar", "otelgivet_test.Broken", "otelgivet_test.Page"} {
		s, ok := byName[name]
		if !ok {
			t.Errorf("no span %q; got %v", name, byName)
			continue
		}
		// Every node span is a child of the request's span.
		if s.Parent().SpanID() != root.SpanContext().SpanID() {
			t.Errorf("%s: parent = %v, want the request span", name, s.Parent().SpanID())
		}
		if got := attrs(s)[otelgivet.NodeKey].AsString(); got != name {
			t.Errorf("%s: %s = %q", name, otelgivet.NodeKey, got)
		}
	}
	if len(byName) != 5 { // the four nodes and the request; Into outputs aren't nodes
		t.Errorf("got %d spans, want 5: %v", len(byName), byName)
	}

	// The provider gets its own span in its context.
	if p := byName["otelgivet_test.Profile"]; profileSpan.SpanID() != p.SpanContext().SpanID() {
		t.Error("Profile's provider didn't receive its span in its context")
	}

	outcome := func(name string) string { return attrs(byName[name])[otelgivet.OutcomeKey].AsString() }
	if got := outcome("otelgivet_test.Page"); got != "ok" {
		t.Errorf("Page outcome = %q, want ok", got)
	}
	if s := byName["otelgivet_test.Avatar"]; outcome(s.Name()) != "error" || s.Status().Code != codes.Error {
		t.Errorf("Avatar: outcome %q, status %v; want an error", outcome(s.Name()), s.Status())
	}
	if s := byName["otelgivet_test.Broken"]; outcome(s.Name()) != "skipped" || s.Status().Code != codes.Error {
		t.Errorf("Broken: outcome %q, status %v; want skipped with an error status", outcome(s.Name()), s.Status())
	}
	if w := attrs(byName["otelgivet_test.Page"])[otelgivet.WaitedKey].AsFloat64(); w < 0.005 {
		t.Errorf("Page waited %vs, want about 0.01s for Profile", w)
	}

	// Metrics: provider time for nodes that ran, wait time for all.
	var rm metricdata.ResourceMetrics
	if err := metrics.Collect(context.Background(), &rm); err != nil {
		t.Fatal(err)
	}
	counts := map[string]map[string]uint64{} // metric -> node/outcome -> count
	for _, sm := range rm.ScopeMetrics {
		for _, m := range sm.Metrics {
			counts[m.Name] = map[string]uint64{}
			for _, dp := range m.Data.(metricdata.Histogram[float64]).DataPoints {
				// The buckets suit seconds, not the SDK's millisecond-sized defaults.
				if len(dp.Bounds) == 0 || dp.Bounds[0] != 0.005 || dp.Bounds[len(dp.Bounds)-1] != 10 {
					t.Errorf("%s: bounds = %v, want 0.005 ... 10 seconds", m.Name, dp.Bounds)
				}
				node, _ := dp.Attributes.Value(otelgivet.NodeKey)
				out, _ := dp.Attributes.Value(otelgivet.OutcomeKey)
				counts[m.Name][node.AsString()+"/"+out.AsString()] = dp.Count
			}
		}
	}
	ran := counts["givet.node.duration"]
	if ran["otelgivet_test.Profile/ok"] != 1 || ran["otelgivet_test.Avatar/error"] != 1 || len(ran) != 3 {
		t.Errorf("givet.node.duration = %v, want Profile, Avatar and Page, not Broken", ran)
	}
	if waited := counts["givet.node.wait.duration"]; waited["otelgivet_test.Broken/skipped"] != 1 || len(waited) != 4 {
		t.Errorf("givet.node.wait.duration = %v, want all four nodes", waited)
	}
}

func TestNilProvidersUseGlobals(t *testing.T) {
	reg := givet.NewRegistry()
	givet.Provide(reg, func(ctx context.Context, _ struct{}) (Page, error) { return "ok", nil })
	var p Page
	ins := otelgivet.New(otelgivet.WithTracerProvider(nil), otelgivet.WithMeterProvider(nil))
	if err := givet.Run(context.Background(), reg, givet.Instrumented(ins), givet.Into(&p)); err != nil || p != "ok" {
		t.Errorf("p, err = %q, %v", p, err)
	}
}
