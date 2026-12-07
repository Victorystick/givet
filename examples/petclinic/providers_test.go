package petclinic

import (
	"context"
	"errors"
	"testing"

	"github.com/victorystick/givet"
	"github.com/victorystick/givet/examples/petclinic/api"
)

// These tests call providers directly, without a registry or a run: a
// provider is a plain function of its input struct. givet.NewTry and
// givet.NewLazy stand in for the Try and Lazy inputs a run would supply.

func TestAppointmentsPrefersLive(t *testing.T) {
	cached, fetched := givet.NewLazy(CachedAppointments(cachedSchedule[1]), nil)
	got, err := appointments(context.Background(), appointmentsIn{
		Live:   givet.NewTry(LiveAppointments(schedule[1]), nil),
		Cached: cached,
	})
	if err != nil || len(got) != 2 {
		t.Errorf("got %v, %v; want the two live appointments", got, err)
	}
	if fetched() {
		t.Error("read the cache although the scheduling service answered")
	}
}

func TestAppointmentsFallsBackToCache(t *testing.T) {
	cached, fetched := givet.NewLazy(CachedAppointments(cachedSchedule[1]), nil)
	got, err := appointments(context.Background(), appointmentsIn{
		Live:   givet.NewTry(LiveAppointments(nil), errors.New("scheduling service unavailable")),
		Cached: cached,
	})
	if err != nil || len(got) != 1 || got[0].Reason != "vaccination" {
		t.Errorf("got %v, %v; want the cached appointment", got, err)
	}
	if !fetched() {
		t.Error("didn't read the cache")
	}
}

func TestAppointmentsFailsIfBothFail(t *testing.T) {
	down := errors.New("scheduling service unavailable")
	cacheErr := errors.New("cache miss")
	cached, _ := givet.NewLazy(CachedAppointments(nil), cacheErr)
	_, err := appointments(context.Background(), appointmentsIn{
		Live:   givet.NewTry(LiveAppointments(nil), down),
		Cached: cached,
	})
	if !errors.Is(err, down) || !errors.Is(err, cacheErr) {
		t.Errorf("err = %v, want both the service's and the cache's error", err)
	}
}

func TestPetProfileResponse(t *testing.T) {
	in := petProfileIn{
		P:   pets[1],
		O:   PetOwner(owners[10]),
		A:   Appointments(schedule[1]),
		Ins: givet.NewTry(Insurance{Provider: "PetSure", Policy: "P-1"}, nil),
	}
	res, err := petProfile(context.Background(), in)
	if err != nil {
		t.Fatal(err)
	}
	p := res.(*api.PetProfile)
	if p.Pet.Name != "Rex" || p.Owner.Name != "Ada" || len(p.Appointments) != 2 {
		t.Errorf("profile = %+v", p)
	}
	if ins, ok := p.Insurance.Get(); !ok || ins.Policy != "P-1" {
		t.Errorf("insurance = %v, want P-1", p.Insurance)
	}

	// Without insurance, the profile still succeeds and leaves it out.
	in.Ins = givet.NewTry(Insurance{}, errors.New("insurer unavailable"))
	res, err = petProfile(context.Background(), in)
	if err != nil {
		t.Fatal(err)
	}
	if p := res.(*api.PetProfile); p.Insurance.IsSet() {
		t.Errorf("insurance = %v, want it left out", p.Insurance)
	}
}

func TestClinicScheduleResponse(t *testing.T) {
	in := clinicScheduleIn{
		V:      visits[day(7)],
		Pets:   VisitPets{1: pets[1], 2: pets[2]},
		Owners: VisitOwners{10: owners[10]},
		Ins:    givet.NewTry(VisitInsurance{1: {Provider: "PetSure", Policy: "P-1"}}, nil),
	}
	res, err := clinicSchedule(context.Background(), in)
	if err != nil {
		t.Fatal(err)
	}
	s := res.(*api.ClinicSchedule)
	if len(s.Visits) != 3 || s.Visits[1].Pet.Name != "Tom" || s.Visits[1].Owner.Name != "Ada" {
		t.Errorf("schedule = %+v", s)
	}
	// Rex is insured, at both of his visits; Tom isn't in the insurance.
	for i, want := range []bool{true, false, true} {
		if got := s.Visits[i].Insurance.IsSet(); got != want {
			t.Errorf("visit %d insured = %v, want %v", i, got, want)
		}
	}

	// With the insurer down, the schedule still succeeds, without insurance.
	in.Ins = givet.NewTry(VisitInsurance(nil), errors.New("insurer unavailable"))
	res, err = clinicSchedule(context.Background(), in)
	if err != nil {
		t.Fatal(err)
	}
	for i, v := range res.(*api.ClinicSchedule).Visits {
		if v.Insurance.IsSet() {
			t.Errorf("visit %d insurance = %v, want it left out", i, v.Insurance)
		}
	}

	// A pet or owner missing from the batch results fails the response,
	// and isn't reported as a missing clinic.
	for name, in := range map[string]clinicScheduleIn{
		"pet":   {V: in.V, Pets: VisitPets{1: pets[1]}, Owners: in.Owners, Ins: in.Ins},
		"owner": {V: in.V, Pets: in.Pets, Owners: VisitOwners{}, Ins: in.Ins},
	} {
		if _, err := clinicSchedule(context.Background(), in); err == nil || errors.Is(err, ErrNotFound) {
			t.Errorf("missing %s: err = %v, want a server error", name, err)
		}
	}
}
