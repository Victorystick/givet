package givet

import (
	"errors"
	"fmt"
	"reflect"
)

var (
	// ErrNoProvider is wrapped by errors for a needed type that has neither
	// a provider nor a seed.
	ErrNoProvider = errors.New("givet: no provider or seed")
	// ErrCycle is matched by *CycleError.
	ErrCycle = errors.New("givet: dependency cycle")
	// ErrNotBound is returned by Get on a Lazy or Try that wasn't created
	// by Run, NewLazy or NewTry, such as a zero value.
	ErrNotBound = errors.New("givet: Lazy or Try not created by Run")
)

// DepError reports that a dependency of type Type could not be produced.
// Unwrap returns its cause, so errors.Is and errors.As see through chains.
type DepError struct {
	Type reflect.Type
	Err  error
}

func (e *DepError) Error() string { return fmt.Sprintf("dependency %v: %v", e.Type, e.Err) }
func (e *DepError) Unwrap() error { return e.Err }

// OutputError reports that the output writing to Target (the pointer passed
// to Into or Out) failed.
type OutputError struct {
	Label  string // from Label; empty if the output wasn't labeled
	Target any
	Err    error
}

func (e *OutputError) Error() string {
	if e.Label != "" {
		return fmt.Sprintf("output %q (%T): %v", e.Label, e.Target, e.Err)
	}
	return fmt.Sprintf("output %T: %v", e.Target, e.Err)
}
func (e *OutputError) Unwrap() error { return e.Err }

// CycleError reports a dependency cycle. Path starts and ends with the same
// type. Lazy edges count, since forcing one inside a cycle would deadlock.
type CycleError struct {
	Path []reflect.Type
}

func (e *CycleError) Error() string   { return "givet: dependency cycle: " + typeList(e.Path) }
func (e *CycleError) Is(t error) bool { return t == ErrCycle }

// PanicError is a recovered panic from a provider or output function.
//
// Its message holds only the panic's value, so it's safe to log as one line
// or to send to a client. The goroutine's stack trace is in Stack; log it
// where you handle the error:
//
//	var pe *givet.PanicError
//	if errors.As(err, &pe) {
//		slog.Error("node panicked", "panic", pe.Value, "stack", string(pe.Stack))
//	}
type PanicError struct {
	Value any    // the value passed to panic
	Stack []byte // the stack trace where it was recovered, from debug.Stack
}

func (e *PanicError) Error() string { return fmt.Sprintf("givet: panic: %v", e.Value) }
