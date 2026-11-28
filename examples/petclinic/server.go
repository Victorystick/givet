package petclinic

import (
	"context"
	"errors"

	"github.com/Victorystick/givet"
	"github.com/Victorystick/givet/examples/petclinic/api"
)

// NewServer returns the HTTP server for the API. The graph is validated
// here, at startup, rather than on the first request.
func NewServer(b Backends, opts ...api.ServerOption) (*api.Server, error) {
	reg := NewRegistry(b)
	if err := reg.Validate(); err != nil {
		return nil, err
	}
	return api.NewServer(&handler{reg: reg}, opts...)
}

// handler implements the generated api.Handler. Each method seeds its
// params, asks for its response, and maps the domain's not-found errors to
// the API's 404 responses.
type handler struct {
	reg *givet.Registry
}

var _ api.Handler = (*handler)(nil)

func (h *handler) GetPetProfile(ctx context.Context, params api.GetPetProfileParams) (api.GetPetProfileRes, error) {
	res, err := serve[api.GetPetProfileRes](ctx, h.reg, params)
	if errors.Is(err, ErrNotFound) {
		return &api.Error{Message: "no such pet"}, nil
	}
	return res, err
}

func (h *handler) GetOwnerProfile(ctx context.Context, params api.GetOwnerProfileParams) (api.GetOwnerProfileRes, error) {
	res, err := serve[api.GetOwnerProfileRes](ctx, h.reg, params)
	if errors.Is(err, ErrNotFound) {
		return &api.Error{Message: "no such owner"}, nil
	}
	return res, err
}

// serve runs reg with params as the seed and returns the value of type R.
func serve[R, P any](ctx context.Context, reg *givet.Registry, params P) (R, error) {
	var res R
	err := givet.Run(ctx, reg, givet.Seed(params), givet.Into(&res))
	return res, err
}
