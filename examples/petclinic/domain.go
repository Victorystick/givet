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
	Insurance(context.Context, PetID) (Insurance, error)
	Staff(context.Context, StaffID) (Staff, error)
	OverdueInvoices(context.Context, OwnerID) ([]Invoice, error)
}
