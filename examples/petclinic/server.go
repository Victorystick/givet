package petclinic

import (
	"context"
	"errors"

	"github.com/victorystick/givet"
	"github.com/victorystick/givet/examples/petclinic/api"
	"github.com/victorystick/givet/otelgivet"
	"go.opentelemetry.io/otel/metric"
	"go.opentelemetry.io/otel/trace"
)

// Telemetry is where the server sends traces and metrics. A nil provider
// means the global one, which does nothing unless the application sets it.
type Telemetry struct {
	TracerProvider trace.TracerProvider
	MeterProvider  metric.MeterProvider
}

// NewServer returns the HTTP server for the API. The graph is validated
// here, at startup, rather than on the first request.
//
// ogen creates a server span per request, and every node of its run gets a
// child span of that, with pprof labels naming the node. Backend calls made
// with a node's context nest under the node's span.
func NewServer(b Backends, tel Telemetry, opts ...api.ServerOption) (*api.Server, error) {
	reg := NewRegistry(b)
	if err := reg.Validate(); err != nil {
		return nil, err
	}
	h := &handler{
		reg: reg,
		instruments: givet.Instrumented(
			otelgivet.New(
				otelgivet.WithTracerProvider(tel.TracerProvider),
				otelgivet.WithMeterProvider(tel.MeterProvider),
			),
			givet.ProfileLabels(), // after tracing, so it labels the node's span's context
		),
	}
	opts = append([]api.ServerOption{
		api.WithTracerProvider(tel.TracerProvider),
		api.WithMeterProvider(tel.MeterProvider),
	}, opts...)
	return api.NewServer(h, opts...)
}

// handler implements the generated api.Handler. Each profile method seeds
// the ID from its params, asks for its response, and maps the domain's
// not-found errors to the API's 404 responses. GetPetPolicies is in
// policies.go, and GetClinicSchedule in schedule.go.
type handler struct {
	reg         *givet.Registry
	instruments givet.RunOption // for every run
}

var _ api.Handler = (*handler)(nil)

func (h *handler) GetPetProfile(ctx context.Context, params api.GetPetProfileParams) (api.GetPetProfileRes, error) {
	res, err := serve[api.GetPetProfileRes](ctx, h, givet.Seed(PetID(params.PetId)))
	if errors.Is(err, ErrNotFound) {
		return &api.Error{Message: "no such pet"}, nil
	}
	return res, err
}

func (h *handler) GetOwnerProfile(ctx context.Context, params api.GetOwnerProfileParams) (api.GetOwnerProfileRes, error) {
	res, err := serve[api.GetOwnerProfileRes](ctx, h, givet.Seed(OwnerID(params.OwnerId)))
	if errors.Is(err, ErrNotFound) {
		return &api.Error{Message: "no such owner"}, nil
	}
	return res, err
}

// serve runs h's graph with seeds and returns the value of type R.
func serve[R any](ctx context.Context, h *handler, seeds ...givet.RunOption) (R, error) {
	var res R
	opts := append([]givet.RunOption{h.instruments, givet.Into(&res)}, seeds...)
	err := givet.Run(ctx, h.reg, opts...)
	return res, err
}
