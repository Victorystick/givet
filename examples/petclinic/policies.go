package petclinic

import (
	"context"
	"errors"

	"github.com/victorystick/givet"
	"github.com/victorystick/givet/examples/petclinic/api"
)

// GET /pets/{id}/policies tells the staff UI what to show on a pet's page.
// The client names the policies it wants, and the run evaluates only what
// those need. A requested name ends up in exactly one of the response's
// policies, errors or unknown.
//
// Each policy is a property of PetPolicies in the spec, and a function
// named after it in a file of its own: the policy medicalRecord is
// medicalRecordPolicy, in medical_record_policy.go. go generate writes the
// rest into policies_gen.go: the table from names to response fields, and
// the Provide call for each function. A policy function takes only nodes,
// never backends; data that a policy needs and no node provides is a new
// node in graph.go.

// A policyField is how a request for one policy fills its field of the
// response. petPolicies, the table of them by name, is generated from the
// spec into policies_gen.go.
type policyField struct {
	// output returns the output that fills the field of p, and the
	// output's target, to match it with the output's error.
	output func(p *api.PetPolicies) (out givet.RunOption, target any)
}

// policy makes a policyField for the field that field returns. The output
// takes the policy's node, of type T, and wraps it in the field's Opt type
// O, so that a policy left unset is omitted from the response.
func policy[T, O any](field func(*api.PetPolicies) *O, wrap func(T) O) policyField {
	return policyField{
		output: func(p *api.PetPolicies) (givet.RunOption, any) {
			dst := field(p)
			return givet.Out(dst, func(_ context.Context, in struct{ V T }) (O, error) {
				return wrap(in.V), nil
			}), dst
		},
	}
}

func (h *handler) GetPetPolicies(ctx context.Context, params api.GetPetPoliciesParams) (*api.PetPoliciesResponse, error) {
	res := &api.PetPoliciesResponse{}
	opts := []givet.RunOption{
		h.instruments,
		givet.Seed(PetID(params.PetId)),
		givet.Seed(StaffID(params.XStaffID)),
	}
	names := map[any]string{} // output target -> policy name
	seen := map[string]bool{}
	for _, name := range params.Names {
		if seen[name] {
			continue // a second output for the same field would overlap
		}
		seen[name] = true
		field, ok := petPolicies[name]
		if !ok {
			res.Unknown = append(res.Unknown, name)
			continue
		}
		out, target := field.output(&res.Policies)
		opts = append(opts, out)
		names[target] = name
	}

	err := givet.Run(ctx, h.reg, opts...)
	failed := api.PetPoliciesResponseErrors{}
	for _, e := range unjoin(err) {
		oe, ok := e.(*givet.OutputError)
		if !ok {
			return nil, err // a configuration error: nothing ran
		}
		failed[names[oe.Target]] = policyError(oe.Err)
	}
	if len(failed) > 0 {
		res.Errors.SetTo(failed)
	}
	return res, nil
}

// The codes of api.PolicyError. Clients treat codes they don't know as
// codeInternal, so more can be added.
const (
	codeNotFound = "not_found"
	codeTimeout  = "timeout"
	codeInternal = "internal"
)

// policyError is what the client learns about a failed policy: a code, and
// never the error's text, which may describe internals. A real server
// would log err here.
func policyError(err error) api.PolicyError {
	switch {
	case errors.Is(err, ErrNotFound):
		return api.PolicyError{Code: codeNotFound}
	case errors.Is(err, context.DeadlineExceeded):
		return api.PolicyError{Code: codeTimeout}
	default:
		return api.PolicyError{Code: codeInternal}
	}
}

// unjoin returns the errors that errors.Join combined into err.
func unjoin(err error) []error {
	if j, ok := err.(interface{ Unwrap() []error }); ok {
		return j.Unwrap()
	}
	if err != nil {
		return []error{err}
	}
	return nil
}
