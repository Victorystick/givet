package givet

import "reflect"

// Lazy[T] is an input field for a dependency that is fetched only when Get
// is called. Use it for dependencies needed on some branches only, or to let
// a node start its own work before waiting on an input.
//
// Lazy edges count as edges for cycle detection.
//
// A Lazy belongs to its run. Call Get from the node it was passed to, or
// from goroutines the node waits for; once Run's outputs are done, Get no
// longer starts anything and returns the context's error.
type Lazy[T any] struct {
	r *run
}

// Get starts fetching T if no one has yet and blocks until it is ready or
// the run is cancelled. A failed Get does not fail the calling node unless
// the node returns the error, so Get is also how a node tolerates a failed
// dependency.
func (l Lazy[T]) Get() (T, error) {
	var zero T
	if l.r == nil {
		return zero, ErrNotBound
	}
	t := reflect.TypeFor[T]()
	e := l.r.start(t, true)
	select {
	case <-e.done:
	case <-l.r.ctx.Done():
		return zero, l.r.ctx.Err()
	}
	if e.err != nil {
		return zero, &DepError{Type: t, Err: e.err}
	}
	if e.val == nil {
		return zero, nil
	}
	return e.val.(T), nil
}

// lazyField is implemented by every Lazy[T]; buildSpec uses it to recognize
// lazy fields and to construct bound values.
type lazyField interface {
	lazyElem() reflect.Type
	bind(*run) reflect.Value
}

var lazyIface = reflect.TypeFor[lazyField]()

func (Lazy[T]) lazyElem() reflect.Type    { return reflect.TypeFor[T]() }
func (Lazy[T]) bind(r *run) reflect.Value { return reflect.ValueOf(Lazy[T]{r: r}) }
