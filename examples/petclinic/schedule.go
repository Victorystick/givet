package petclinic

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"slices"
	"sync"
	"time"

	"github.com/victorystick/givet"
	"github.com/victorystick/givet/examples/petclinic/api"
)

// GET /clinics/{id}/schedule?date= lists a clinic's visits for one day,
// each with its pet, owner and insurance: a list whose items need data
// from several services.
//
// The graph has one node per data source, not one per visit. Each node
// takes the whole set of IDs from the level before and fetches them
// together, so the number of nodes doesn't grow with the number of visits:
//
//   - Visits, from the scheduling service;
//   - VisitPets, the pets those visits name, in one call;
//   - VisitOwners, the owners of those pets, in one call;
//   - VisitInsurance, the pets' insurance, with one call per pet, since
//     the insurer has no batch call.
//
// VisitPets and VisitInsurance need only the visits, so they're fetched in
// parallel. VisitOwners waits for the pets, since visits don't name owners.
// The response then joins them in memory.

// provideSchedule registers the nodes of GET /clinics/{id}/schedule. Its
// entry points, ClinicID and ScheduleDate, are declared in NewRegistry.
func provideSchedule(reg *givet.Registry, b Backends) {
	givet.Provide(reg, func(ctx context.Context, in struct {
		C ClinicID
		D ScheduleDate
	}) (Visits, error) {
		return b.Schedule(ctx, in.C, time.Time(in.D))
	})
	givet.Provide(reg, func(ctx context.Context, in struct{ V Visits }) (VisitPets, error) {
		return b.Pets(ctx, visitPetIDs(in.V))
	})
	givet.Provide(reg, func(ctx context.Context, in struct{ P VisitPets }) (VisitOwners, error) {
		ids := make([]OwnerID, 0, len(in.P))
		for _, p := range in.P {
			ids = append(ids, p.Owner)
		}
		return b.Owners(ctx, distinct(ids))
	})
	givet.Provide(reg, func(ctx context.Context, in struct{ V Visits }) (VisitInsurance, error) {
		return visitInsurance(ctx, b, visitPetIDs(in.V))
	})
	givet.Provide(reg, clinicSchedule)
}

// visitPetIDs returns the IDs of the pets that visits name, each once.
func visitPetIDs(visits Visits) []PetID {
	ids := make([]PetID, len(visits))
	for i, v := range visits {
		ids[i] = v.Pet
	}
	return distinct(ids)
}

// distinct sorts ids and removes duplicates: a pet can have two visits in
// a day, and an owner two pets, but each is fetched once. Sorting also
// makes the same visits always produce the same call.
func distinct[K cmp.Ordered](ids []K) []K {
	slices.Sort(ids)
	return slices.Compact(ids)
}

// insuranceLookups is how many insurance lookups run at once, so that a
// busy day doesn't send the insurer a request per pet all at the same
// moment.
const insuranceLookups = 4

// visitInsurance looks up each pet's insurance with a call of its own,
// because the insurer has no batch call. That's on purpose, to show how
// to handle a service like that (see Backends.Insurance), not because one
// call per ID is better. The calls run concurrently, at most
// insuranceLookups at a time, and all inside this one node: to the graph,
// a data source is still a single node.
//
// A failed lookup only leaves its pet out, so one visit losing its
// insurance doesn't cost the others theirs. The node fails only if every
// lookup failed, which most likely means the insurer is down. That way an
// outage shows as a failed node in traces, and the response, which takes
// VisitInsurance as a Try, leaves insurance out of every visit.
func visitInsurance(ctx context.Context, b Backends, ids []PetID) (VisitInsurance, error) {
	var (
		mu    sync.Mutex
		wg    sync.WaitGroup
		slots = make(chan struct{}, insuranceLookups)
		out   = VisitInsurance{}
		first error
	)
	for _, id := range ids {
		wg.Go(func() {
			slots <- struct{}{}
			defer func() { <-slots }()
			ins, err := b.Insurance(ctx, id)
			mu.Lock()
			defer mu.Unlock()
			if err != nil {
				// A real server would log err here.
				if first == nil {
					first = err
				}
				return
			}
			out[id] = ins
		})
	}
	wg.Wait()
	if len(out) == 0 && first != nil {
		return nil, fmt.Errorf("all %d insurance lookups failed, the first with: %w", len(ids), first)
	}
	return out, nil
}

type clinicScheduleIn struct {
	V      Visits
	Pets   VisitPets
	Owners VisitOwners
	Ins    givet.Try[VisitInsurance] // optional: a failure only leaves insurance out
}

// clinicSchedule builds the GET /clinics/{id}/schedule response by joining
// each visit with its pet, owner and insurance. The joins are map lookups;
// all I/O happened in the nodes above.
//
// A pet or owner that the batch calls didn't return means the services
// disagree, which is a server error. It doesn't wrap ErrNotFound, or the
// handler would report the clinic as missing.
func clinicSchedule(_ context.Context, in clinicScheduleIn) (api.GetClinicScheduleRes, error) {
	insurance, _ := in.Ins.Get() // nil if the insurer is down, so every lookup misses
	res := &api.ClinicSchedule{Visits: make([]api.Visit, len(in.V))}
	for i, v := range in.V {
		p, ok := in.Pets[v.Pet]
		if !ok {
			return nil, fmt.Errorf("pet %d of the visit at %v: not returned by the pet service", v.Pet, v.Time)
		}
		o, ok := in.Owners[p.Owner]
		if !ok {
			return nil, fmt.Errorf("owner %d of pet %d: not returned by the owner service", p.Owner, p.ID)
		}
		res.Visits[i] = api.Visit{Time: v.Time, Reason: v.Reason, Pet: apiPet(p), Owner: apiOwner(o)}
		if ins, ok := insurance[v.Pet]; ok {
			res.Visits[i].Insurance.SetTo(api.Insurance{Provider: ins.Provider, Policy: ins.Policy})
		}
	}
	return res, nil
}

func (h *handler) GetClinicSchedule(ctx context.Context, params api.GetClinicScheduleParams) (api.GetClinicScheduleRes, error) {
	res, err := serve[api.GetClinicScheduleRes](ctx, h,
		givet.Seed(ClinicID(params.ClinicId)),
		givet.Seed(ScheduleDate(params.Date)),
	)
	if errors.Is(err, ErrNotFound) {
		return &api.Error{Message: "no such clinic"}, nil
	}
	return res, err
}
