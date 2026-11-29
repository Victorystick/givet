package petclinic

import (
	"context"
	"fmt"

	"github.com/victorystick/givet"
	"github.com/victorystick/givet/examples/petclinic/api"
)

// NewRegistry describes every operation of the API as one graph. Each
// operation seeds its own generated params type and asks for its own
// generated response type; Run evaluates only what that response needs.
func NewRegistry(b Backends) *givet.Registry {
	reg := givet.NewRegistry()

	// Entry points: one declared seed per operation.
	givet.DeclareSeed[api.GetPetProfileParams](reg)
	givet.DeclareSeed[api.GetOwnerProfileParams](reg)

	givet.Provide(reg, func(_ context.Context, in struct{ P api.GetPetProfileParams }) (PetID, error) {
		return PetID(in.P.PetId), nil
	})
	givet.Provide(reg, func(_ context.Context, in struct{ P api.GetOwnerProfileParams }) (OwnerID, error) {
		return OwnerID(in.P.OwnerId), nil
	})

	// Domain nodes. Pet, LiveAppointments and Insurance depend only on
	// PetID, so they're fetched in parallel; PetOwner waits for Pet.
	// CachedAppointments is fetched only if LiveAppointments fails.
	givet.Provide(reg, func(ctx context.Context, in struct{ ID PetID }) (Pet, error) {
		return b.Pet(ctx, in.ID)
	})
	givet.Provide(reg, func(ctx context.Context, in struct{ P Pet }) (PetOwner, error) {
		o, err := b.Owner(ctx, in.P.Owner)
		if err != nil {
			// A pet's owner should always exist. Don't pass ErrNotFound
			// through, or the handler would report the pet as missing.
			return PetOwner{}, fmt.Errorf("owner %d of pet %d: %v", in.P.Owner, in.P.ID, err)
		}
		return PetOwner(o), nil
	})
	givet.Provide(reg, func(ctx context.Context, in struct{ ID PetID }) (LiveAppointments, error) {
		return b.Appointments(ctx, in.ID)
	})
	givet.Provide(reg, func(ctx context.Context, in struct{ ID PetID }) (CachedAppointments, error) {
		return b.CachedAppointments(ctx, in.ID)
	})
	givet.Provide(reg, appointments)
	givet.Provide(reg, func(ctx context.Context, in struct{ ID PetID }) (Insurance, error) {
		return b.Insurance(ctx, in.ID)
	})
	givet.Provide(reg, func(ctx context.Context, in struct{ ID OwnerID }) (Owner, error) {
		return b.Owner(ctx, in.ID)
	})
	givet.Provide(reg, func(ctx context.Context, in struct{ ID OwnerID }) (OwnedPets, error) {
		return b.PetsOf(ctx, in.ID)
	})

	// Responses, keyed by the generated sum types.
	givet.Provide(reg, petProfile)
	givet.Provide(reg, func(_ context.Context, in struct {
		O    Owner
		Pets OwnedPets
	}) (api.GetOwnerProfileRes, error) {
		res := &api.OwnerProfile{Owner: apiOwner(in.O), Pets: make([]api.Pet, len(in.Pets))}
		for i, p := range in.Pets {
			res.Pets[i] = apiPet(p)
		}
		return res, nil
	})

	return reg
}

// The providers below hold the API's logic rather than calling backends, so
// they're plain functions, tested on their own in providers_test.go.

type appointmentsIn struct {
	Live   givet.Try[LiveAppointments]
	Cached givet.Lazy[CachedAppointments] // fetched only if Live failed
}

// appointments prefers the scheduling service, and falls back to the cached
// copy only if the service fails. That's what makes Cached a Lazy: when the
// service answers, which is almost always, the cache isn't read.
func appointments(_ context.Context, in appointmentsIn) (Appointments, error) {
	live, err := in.Live.Get()
	if err == nil {
		return Appointments(live), nil
	}
	cached, cerr := in.Cached.Get()
	if cerr != nil {
		return nil, fmt.Errorf("scheduling service: %w; cache: %w", err, cerr)
	}
	return Appointments(cached), nil
}

type petProfileIn struct {
	P   Pet
	O   PetOwner
	A   Appointments
	Ins givet.Try[Insurance] // optional: a failure only leaves it out
}

// petProfile builds the GET /pets/{id} response. The profile is still
// useful without insurance, so Insurance is a Try: it's fetched alongside
// the rest, and if it fails the field is left out.
func petProfile(_ context.Context, in petProfileIn) (api.GetPetProfileRes, error) {
	res := &api.PetProfile{
		Pet:          apiPet(in.P),
		Owner:        apiOwner(Owner(in.O)),
		Appointments: make([]api.Appointment, len(in.A)),
	}
	for i, a := range in.A {
		res.Appointments[i] = api.Appointment{Date: a.Date, Reason: a.Reason}
	}
	if ins, err := in.Ins.Get(); err == nil {
		res.Insurance.SetTo(api.Insurance{Provider: ins.Provider, Policy: ins.Policy})
	}
	return res, nil
}

func apiPet(p Pet) api.Pet {
	return api.Pet{ID: int64(p.ID), Name: p.Name, Species: p.Species}
}

func apiOwner(o Owner) api.Owner {
	return api.Owner{ID: int64(o.ID), Name: o.Name}
}
