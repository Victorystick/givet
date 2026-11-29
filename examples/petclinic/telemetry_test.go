package petclinic

import (
	"context"
	"testing"

	"github.com/victorystick/givet/examples/petclinic/api"
	"github.com/victorystick/givet/otelgivet"
	"go.opentelemetry.io/otel/codes"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
)

// A pet profile with the insurer down: the trace shows each node under the
// request's server span, each backend call under the node that made it,
// and the failed insurance lookup, while the response still succeeds.
func TestPetProfileTrace(t *testing.T) {
	spans := tracetest.NewSpanRecorder()
	tp := sdktrace.NewTracerProvider(sdktrace.WithSpanProcessor(spans))
	c := newClientWith(t, &fakeBackends{insurerDown: true}, Telemetry{TracerProvider: tp})

	res, err := c.GetPetProfile(context.Background(), api.GetPetProfileParams{PetId: 1})
	if err != nil {
		t.Fatal(err)
	}
	if p, ok := res.(*api.PetProfile); !ok || p.Insurance.IsSet() {
		t.Fatalf("got %#v, want a profile without insurance", res)
	}

	byName := map[string]sdktrace.ReadOnlySpan{}
	for _, s := range spans.Ended() {
		byName[s.Name()] = s
	}
	server, ok := byName[api.GetPetProfileOperation]
	if !ok {
		t.Fatalf("no server span %q; got %v", api.GetPetProfileOperation, names(byName))
	}

	// node -> the backend it calls ("" for nodes that call none)
	nodes := map[string]string{
		"petclinic.PetID":            "",
		"petclinic.Pet":              "backend.Pet",
		"petclinic.PetOwner":         "backend.Owner",
		"petclinic.LiveAppointments": "backend.Appointments",
		"petclinic.Appointments":     "",
		"petclinic.Insurance":        "backend.Insurance",
		"api.GetPetProfileRes":       "",
	}
	for node, backend := range nodes {
		s, ok := byName[node]
		if !ok {
			t.Errorf("no span for node %s; got %v", node, names(byName))
			continue
		}
		if s.Parent().SpanID() != server.SpanContext().SpanID() {
			t.Errorf("%s isn't a child of the server span", node)
		}
		if backend == "" {
			continue
		}
		if b, ok := byName[backend]; !ok || b.Parent().SpanID() != s.SpanContext().SpanID() {
			t.Errorf("%s isn't a child of %s", backend, node)
		}
	}
	for _, unneeded := range []string{"petclinic.OwnedPets", "petclinic.CachedAppointments"} {
		if _, ok := byName[unneeded]; ok {
			t.Errorf("span for %s, which this request didn't need", unneeded)
		}
	}

	if s := byName["petclinic.Insurance"]; s.Status().Code != codes.Error {
		t.Errorf("Insurance status = %v, want an error", s.Status())
	}
	for _, kv := range byName["api.GetPetProfileRes"].Attributes() {
		if kv.Key == otelgivet.OutcomeKey && kv.Value.AsString() != "ok" {
			t.Errorf("response node outcome = %s, want ok: Insurance is a Try", kv.Value.AsString())
		}
	}
}

func names(m map[string]sdktrace.ReadOnlySpan) []string {
	var out []string
	for n := range m {
		out = append(out, n)
	}
	return out
}
