package petclinic

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/victorystick/givet/examples/petclinic/api"
	"go.opentelemetry.io/otel/trace"
)

// fakeBackends serves fixed data with a small delay per call. It counts
// calls and records the peak number of calls in flight.
type fakeBackends struct {
	insurerDown   bool
	schedulerDown bool
	billingDown   bool
	// Insurance lookups fail for these pets only, as if the insurer had
	// trouble with their records.
	insuranceFails map[PetID]bool

	mu        sync.Mutex
	calls     map[string]int
	petsArg   []PetID   // the IDs of the last Pets call
	ownersArg []OwnerID // the IDs of the last Owners call
	inFlight  int
	peak      int
}

var (
	day      = func(d int) time.Time { return time.Date(2026, 12, d, 0, 0, 0, 0, time.UTC) }
	pets     = map[PetID]Pet{1: {1, "Rex", "dog", 10, 1}, 2: {2, "Tom", "cat", 10, 1}, 3: {3, "Stray", "cat", 99, 1}}
	owners   = map[OwnerID]Owner{10: {10, "Ada"}}
	schedule = map[PetID][]Appointment{1: {{day(3), "vaccination"}, {day(17), "check-up"}}}
	// The cache is a sync behind: it hasn't seen the check-up yet.
	cachedSchedule = map[PetID][]Appointment{1: {{day(3), "vaccination"}}}

	staff = map[StaffID]Staff{
		100: {100, "Dr. Lind", Vet, 1},
		101: {101, "Dr. Berg", Vet, 2}, // at another clinic than the pets
		102: {102, "Sam", Nurse, 1},
		103: {103, "Kim", Reception, 1},
	}
	octDay  = func(d int) time.Time { return time.Date(2026, 10, d, 0, 0, 0, 0, time.UTC) }
	overdue = map[OwnerID][]Invoice{10: {{2000, octDay(30)}, {4500, octDay(15)}}}

	at = func(d, hour, min int) time.Time {
		return day(d).Add(time.Duration(hour)*time.Hour + time.Duration(min)*time.Minute)
	}
	// Clinic 1's visits by day. On the 7th, Rex comes twice, and both pets
	// are Ada's. On the 8th, Stray's owner doesn't exist, and on the 9th,
	// neither does the pet.
	visits = map[time.Time][]Visit{
		day(7): {{at(7, 9, 0), "vaccination", 1}, {at(7, 9, 30), "check-up", 2}, {at(7, 16, 0), "follow-up", 1}},
		day(8): {{at(8, 10, 0), "check-up", 3}},
		day(9): {{at(9, 10, 0), "check-up", 404}},
	}
)

// enter records a call to the backend name. Like an instrumented client,
// it starts a span from ctx, so the call shows up in traces under the node
// that made it.
func (f *fakeBackends) enter(ctx context.Context, name string) func() {
	_, span := trace.SpanFromContext(ctx).TracerProvider().Tracer("fakebackends").Start(ctx, "backend."+name)
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.calls == nil {
		f.calls = map[string]int{}
	}
	f.calls[name]++
	f.inFlight++
	f.peak = max(f.peak, f.inFlight)
	return func() {
		time.Sleep(10 * time.Millisecond)
		f.mu.Lock()
		f.inFlight--
		f.mu.Unlock()
		span.End()
	}
}

func (f *fakeBackends) Pet(ctx context.Context, id PetID) (Pet, error) {
	defer f.enter(ctx, "Pet")()
	if p, ok := pets[id]; ok {
		return p, nil
	}
	return Pet{}, ErrNotFound
}

func (f *fakeBackends) PetsOf(ctx context.Context, id OwnerID) ([]Pet, error) {
	defer f.enter(ctx, "PetsOf")()
	var out []Pet
	for i := PetID(1); i <= PetID(len(pets)); i++ {
		if pets[i].Owner == id {
			out = append(out, pets[i])
		}
	}
	return out, nil
}

func (f *fakeBackends) Owner(ctx context.Context, id OwnerID) (Owner, error) {
	defer f.enter(ctx, "Owner")()
	if o, ok := owners[id]; ok {
		return o, nil
	}
	return Owner{}, ErrNotFound
}

func (f *fakeBackends) Appointments(ctx context.Context, id PetID) ([]Appointment, error) {
	defer f.enter(ctx, "Appointments")()
	if f.schedulerDown {
		return nil, errors.New("scheduling service unavailable")
	}
	return schedule[id], nil
}

func (f *fakeBackends) CachedAppointments(ctx context.Context, id PetID) ([]Appointment, error) {
	defer f.enter(ctx, "CachedAppointments")()
	return cachedSchedule[id], nil
}

func (f *fakeBackends) Insurance(ctx context.Context, id PetID) (Insurance, error) {
	defer f.enter(ctx, "Insurance")()
	if f.insurerDown || f.insuranceFails[id] {
		return Insurance{}, errors.New("insurer unavailable")
	}
	return Insurance{Provider: "PetSure", Policy: "P-1"}, nil
}

func (f *fakeBackends) Staff(ctx context.Context, id StaffID) (Staff, error) {
	defer f.enter(ctx, "Staff")()
	if s, ok := staff[id]; ok {
		return s, nil
	}
	return Staff{}, ErrNotFound
}

func (f *fakeBackends) OverdueInvoices(ctx context.Context, id OwnerID) ([]Invoice, error) {
	defer f.enter(ctx, "OverdueInvoices")()
	if f.billingDown {
		return nil, errors.New("billing service unavailable")
	}
	return overdue[id], nil
}

func (f *fakeBackends) Schedule(ctx context.Context, clinic ClinicID, date time.Time) ([]Visit, error) {
	defer f.enter(ctx, "Schedule")()
	if clinic != 1 {
		return nil, ErrNotFound
	}
	return visits[date], nil
}

func (f *fakeBackends) Pets(ctx context.Context, ids []PetID) (map[PetID]Pet, error) {
	defer f.enter(ctx, "Pets")()
	f.mu.Lock()
	f.petsArg = ids
	f.mu.Unlock()
	out := map[PetID]Pet{}
	for _, id := range ids {
		if p, ok := pets[id]; ok {
			out[id] = p
		}
	}
	return out, nil
}

func (f *fakeBackends) Owners(ctx context.Context, ids []OwnerID) (map[OwnerID]Owner, error) {
	defer f.enter(ctx, "Owners")()
	f.mu.Lock()
	f.ownersArg = ids
	f.mu.Unlock()
	out := map[OwnerID]Owner{}
	for _, id := range ids {
		if o, ok := owners[id]; ok {
			out[id] = o
		}
	}
	return out, nil
}

// newClient serves the API over HTTP and returns the generated client.
func newClient(t *testing.T, b Backends) *api.Client {
	t.Helper()
	return newClientWith(t, b, Telemetry{})
}

func newClientWith(t *testing.T, b Backends, tel Telemetry) *api.Client {
	t.Helper()
	srv, err := NewServer(b, tel)
	if err != nil {
		t.Fatal(err)
	}
	ts := httptest.NewServer(srv)
	t.Cleanup(ts.Close)
	c, err := api.NewClient(ts.URL, api.WithClient(ts.Client()))
	if err != nil {
		t.Fatal(err)
	}
	return c
}

func TestPetProfile(t *testing.T) {
	b := &fakeBackends{}
	res, err := newClient(t, b).GetPetProfile(context.Background(), api.GetPetProfileParams{PetId: 1})
	if err != nil {
		t.Fatal(err)
	}
	p, ok := res.(*api.PetProfile)
	if !ok {
		t.Fatalf("got %T, want *api.PetProfile", res)
	}
	if p.Pet.Name != "Rex" || p.Owner.Name != "Ada" {
		t.Errorf("pet, owner = %v, %v", p.Pet, p.Owner)
	}
	if len(p.Appointments) != 2 || !p.Appointments[0].Date.Equal(day(3)) || p.Appointments[1].Reason != "check-up" {
		t.Errorf("appointments = %v", p.Appointments)
	}
	if ins, ok := p.Insurance.Get(); !ok || ins.Policy != "P-1" {
		t.Errorf("insurance = %v", p.Insurance)
	}

	// Each backend is called once, and Pet, Appointments and Insurance
	// overlap because they depend only on the PetID.
	for _, name := range []string{"Pet", "Owner", "Appointments", "Insurance"} {
		if n := b.calls[name]; n != 1 {
			t.Errorf("%s called %d times, want 1", name, n)
		}
	}
	if b.calls["PetsOf"] != 0 {
		t.Error("PetsOf called; it isn't needed for a pet profile")
	}
	if b.calls["CachedAppointments"] != 0 {
		t.Error("CachedAppointments called, although the scheduling service answered")
	}
	if b.peak < 3 {
		t.Errorf("at most %d backend calls overlapped, want 3", b.peak)
	}
}

func TestPetProfileWithoutInsurance(t *testing.T) {
	res, err := newClient(t, &fakeBackends{insurerDown: true}).GetPetProfile(context.Background(), api.GetPetProfileParams{PetId: 1})
	if err != nil {
		t.Fatal(err)
	}
	p, ok := res.(*api.PetProfile)
	if !ok {
		t.Fatalf("got %T, want *api.PetProfile", res)
	}
	if p.Insurance.IsSet() {
		t.Errorf("insurance = %v, want it omitted", p.Insurance)
	}
}

func TestPetProfileWithSchedulerDown(t *testing.T) {
	b := &fakeBackends{schedulerDown: true}
	res, err := newClient(t, b).GetPetProfile(context.Background(), api.GetPetProfileParams{PetId: 1})
	if err != nil {
		t.Fatal(err)
	}
	p, ok := res.(*api.PetProfile)
	if !ok {
		t.Fatalf("got %T, want *api.PetProfile", res)
	}
	if len(p.Appointments) != 1 || p.Appointments[0].Reason != "vaccination" {
		t.Errorf("appointments = %v, want the cached copy", p.Appointments)
	}
	if b.calls["CachedAppointments"] != 1 {
		t.Errorf("CachedAppointments called %d times, want 1", b.calls["CachedAppointments"])
	}
}

func TestPetProfileNotFound(t *testing.T) {
	res, err := newClient(t, &fakeBackends{}).GetPetProfile(context.Background(), api.GetPetProfileParams{PetId: 404})
	if err != nil {
		t.Fatal(err)
	}
	if e, ok := res.(*api.Error); !ok || e.Message != "no such pet" {
		t.Errorf("got %#v, want 404 no such pet", res)
	}
}

func TestPetWithUnknownOwnerIsServerError(t *testing.T) {
	// Pet 3's owner doesn't exist. That's a server-side inconsistency, not a
	// missing pet, so it must not become a 404.
	srv, err := NewServer(&fakeBackends{}, Telemetry{})
	if err != nil {
		t.Fatal(err)
	}
	rec := httptest.NewRecorder()
	srv.ServeHTTP(rec, httptest.NewRequest("GET", "/pets/3", nil))
	if rec.Code != http.StatusInternalServerError {
		t.Errorf("status = %d, want 500; body: %s", rec.Code, rec.Body)
	}
}

func TestOwnerProfile(t *testing.T) {
	b := &fakeBackends{}
	res, err := newClient(t, b).GetOwnerProfile(context.Background(), api.GetOwnerProfileParams{OwnerId: 10})
	if err != nil {
		t.Fatal(err)
	}
	o, ok := res.(*api.OwnerProfile)
	if !ok {
		t.Fatalf("got %T, want *api.OwnerProfile", res)
	}
	if o.Owner.Name != "Ada" || len(o.Pets) != 2 || o.Pets[0].Name != "Rex" || o.Pets[1].Name != "Tom" {
		t.Errorf("profile = %+v", o)
	}
	if b.calls["Pet"] != 0 || b.calls["Appointments"] != 0 {
		t.Errorf("pet-profile backends called for an owner profile: %v", b.calls)
	}
}

func TestOwnerProfileNotFound(t *testing.T) {
	res, err := newClient(t, &fakeBackends{}).GetOwnerProfile(context.Background(), api.GetOwnerProfileParams{OwnerId: 404})
	if err != nil {
		t.Fatal(err)
	}
	if e, ok := res.(*api.Error); !ok || e.Message != "no such owner" {
		t.Errorf("got %#v, want 404 no such owner", res)
	}
}

func getSchedule(t *testing.T, b Backends, clinic ClinicID, date time.Time) api.GetClinicScheduleRes {
	t.Helper()
	res, err := newClient(t, b).GetClinicSchedule(context.Background(), api.GetClinicScheduleParams{ClinicId: int64(clinic), Date: date})
	if err != nil {
		t.Fatal(err)
	}
	return res
}

func TestClinicSchedule(t *testing.T) {
	b := &fakeBackends{}
	res := getSchedule(t, b, 1, day(7))
	s, ok := res.(*api.ClinicSchedule)
	if !ok {
		t.Fatalf("got %T, want *api.ClinicSchedule", res)
	}
	if len(s.Visits) != 3 {
		t.Fatalf("got %d visits, want 3", len(s.Visits))
	}
	for i, want := range []struct{ pet, reason string }{{"Rex", "vaccination"}, {"Tom", "check-up"}, {"Rex", "follow-up"}} {
		v := s.Visits[i]
		if v.Pet.Name != want.pet || v.Reason != want.reason || v.Owner.Name != "Ada" || !v.Insurance.IsSet() {
			t.Errorf("visit %d = %+v, want %s for %s, owned by Ada, insured", i, v, want.reason, want.pet)
		}
	}
	if !s.Visits[1].Time.Equal(at(7, 9, 30)) {
		t.Errorf("visit 1 at %v, want %v", s.Visits[1].Time, at(7, 9, 30))
	}

	// Three visits, but one call for the pets and one for the owners, each
	// asking for every ID once. Insurance has no batch call, so it's one
	// call per pet, not per visit.
	for name, want := range map[string]int{"Schedule": 1, "Pets": 1, "Owners": 1, "Insurance": 2} {
		if n := b.calls[name]; n != want {
			t.Errorf("%s called %d times, want %d", name, n, want)
		}
	}
	if !slices.Equal(b.petsArg, []PetID{1, 2}) || !slices.Equal(b.ownersArg, []OwnerID{10}) {
		t.Errorf("asked for pets %v and owners %v, want [1 2] and [10]", b.petsArg, b.ownersArg)
	}
	if b.calls["Pet"] != 0 || b.calls["Owner"] != 0 {
		t.Errorf("single-ID lookups called for the schedule: %v", b.calls)
	}
	// The pets and their insurance depend only on the visits, so the Pets
	// call overlaps the two insurance lookups.
	if b.peak < 3 {
		t.Errorf("at most %d backend calls overlapped, want 3", b.peak)
	}
}

func TestClinicScheduleWithInsuranceGaps(t *testing.T) {
	// The insurer fails for Tom only: only his visit loses its insurance.
	s := getSchedule(t, &fakeBackends{insuranceFails: map[PetID]bool{2: true}}, 1, day(7)).(*api.ClinicSchedule)
	for i, want := range []bool{true, false, true} {
		if got := s.Visits[i].Insurance.IsSet(); got != want {
			t.Errorf("visit %d (%s) insured = %v, want %v", i, s.Visits[i].Pet.Name, got, want)
		}
	}

	// With the insurer down, every visit is still listed, without insurance.
	s = getSchedule(t, &fakeBackends{insurerDown: true}, 1, day(7)).(*api.ClinicSchedule)
	if len(s.Visits) != 3 {
		t.Fatalf("got %d visits, want 3", len(s.Visits))
	}
	for i, v := range s.Visits {
		if v.Insurance.IsSet() {
			t.Errorf("visit %d insurance = %v, want it omitted", i, v.Insurance)
		}
	}
}

func TestClinicScheduleNotFound(t *testing.T) {
	res := getSchedule(t, &fakeBackends{}, 404, day(7))
	if e, ok := res.(*api.Error); !ok || e.Message != "no such clinic" {
		t.Errorf("got %#v, want 404 no such clinic", res)
	}
}

func TestClinicScheduleWithUnknownPetOrOwnerIsServerError(t *testing.T) {
	// On the 8th, a visit's pet has an owner that doesn't exist; on the
	// 9th, the pet itself doesn't. Either is an inconsistency between
	// services, not a missing clinic, so it must not become a 404.
	srv, err := NewServer(&fakeBackends{}, Telemetry{})
	if err != nil {
		t.Fatal(err)
	}
	for _, date := range []string{"2026-12-08", "2026-12-09"} {
		rec := httptest.NewRecorder()
		srv.ServeHTTP(rec, httptest.NewRequest("GET", "/clinics/1/schedule?date="+date, nil))
		if rec.Code != http.StatusInternalServerError {
			t.Errorf("%s: status = %d, want 500; body: %s", date, rec.Code, rec.Body)
		}
	}
}
