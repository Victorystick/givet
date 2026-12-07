package petclinic

import (
	"context"
	"errors"
	"time"
)

// Graph keys are domain types, not the generated API types. Each names one
// concept in a request, so two values of the same shape get two types.
type (
	PetID    int64
	OwnerID  int64
	StaffID  int64
	ClinicID int64

	Pet struct {
		ID      PetID
		Name    string
		Species string
		Owner   OwnerID
		Clinic  ClinicID // where the pet is registered
	}

	// Owner is the owner a request asked for by ID.
	Owner struct {
		ID   OwnerID
		Name string
	}

	// PetOwner is the owner of the pet a request asked for. It has the same
	// shape as Owner but is found differently (through the pet), so it's a
	// separate node.
	PetOwner Owner

	// OwnedPets are the requested owner's pets.
	OwnedPets []Pet

	// Appointments are the requested pet's upcoming appointments, from
	// the scheduling service if it answers, or else from its cache.
	Appointments []Appointment

	// LiveAppointments are the appointments according to the scheduling
	// service.
	LiveAppointments []Appointment

	// CachedAppointments are the appointments as of the last sync from the
	// scheduling service: possibly stale, but available when it's down.
	CachedAppointments []Appointment

	Appointment struct {
		Date   time.Time
		Reason string
	}

	Insurance struct {
		Provider string
		Policy   string
	}

	// Staff is the clinic employee using the UI.
	Staff struct {
		ID     StaffID
		Name   string
		Role   Role
		Clinic ClinicID // where they work
	}

	// OverdueInvoices are the unpaid, past-due invoices of the requested
	// pet's owner.
	OverdueInvoices []Invoice

	Invoice struct {
		AmountCents int64
		Due         time.Time
	}

	// ScheduleDate is the day whose schedule a request asked for.
	ScheduleDate time.Time

	// Visits are the visits booked at the requested clinic on the
	// requested day, in order.
	Visits []Visit

	Visit struct {
		Time   time.Time
		Reason string
		Pet    PetID
	}

	// The types below each hold one set of values for all the visits: one
	// node per data source, not one per visit. Each is a type of its own,
	// rather than a reuse of Pet or Owner, because those already name the
	// requested pet and owner, and a type has one value per run.

	// VisitPets are the pets of the Visits, by ID.
	VisitPets map[PetID]Pet

	// VisitOwners are the owners of the VisitPets, by ID.
	VisitOwners map[OwnerID]Owner

	// VisitInsurance is the insurance of the VisitPets that the insurer
	// could answer for, by pet ID. Pets it couldn't are left out.
	VisitInsurance map[PetID]Insurance
)

// Role is a staff member's job, which decides what they may see and do.
type Role string

const (
	Vet       Role = "vet"
	Nurse     Role = "nurse"
	Reception Role = "reception"
)

// ErrNotFound is returned by Backends for unknown IDs.
var ErrNotFound = errors.New("not found")

// Backends are the services that the API aggregates.
type Backends interface {
	Pet(context.Context, PetID) (Pet, error)
	PetsOf(context.Context, OwnerID) ([]Pet, error)
	Owner(context.Context, OwnerID) (Owner, error)
	Appointments(context.Context, PetID) ([]Appointment, error)
	CachedAppointments(context.Context, PetID) ([]Appointment, error)
	Staff(context.Context, StaffID) (Staff, error)
	OverdueInvoices(context.Context, OwnerID) ([]Invoice, error)

	// Schedule returns the visits booked at a clinic on a day, in order,
	// or ErrNotFound for an unknown clinic.
	Schedule(context.Context, ClinicID, time.Time) ([]Visit, error)

	// Pets and Owners look up many IDs in one call. IDs they don't know
	// are left out of the result rather than failing the call.
	Pets(context.Context, []PetID) (map[PetID]Pet, error)
	Owners(context.Context, []OwnerID) (map[OwnerID]Owner, error)

	// Insurance has no batch form, unlike Pets and Owners. That's on
	// purpose, to show in VisitInsurance how to fetch for many IDs from a
	// service that only offers single lookups, as many real services do.
	// It isn't a recommendation: where you own the service, a batch call
	// is better.
	Insurance(context.Context, PetID) (Insurance, error)
}
