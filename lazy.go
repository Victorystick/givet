package givet

import (
	"context"
	"reflect"
	"sync/atomic"
)

// Lazy[T] is an input field for a dependency that is fetched only when Get
// is called. Use it for dependencies needed on some branches only, or to let
// a node start its own work before waiting on an input.
//
// Lazy edges count as edges for cycle detection.
//
// A Lazy belongs to its run. Call Get from the node it was passed to, or
// from goroutines the node waits for; once Run's outputs are done, Get no
// longer starts anything and returns the context's error.
//
// To call a provider with a Lazy input directly, as in a unit test, make
// the Lazy with NewLazy.
type Lazy[T any] struct {
	// r is the run the Lazy belongs to, or for NewLazy, a stand-in run
	// holding just the value. A single pointer keeps Lazy free to store in
	// an interface, so binding one in a run doesn't allocate.
	r *run
}

// NewLazy returns a Lazy whose Get returns v and err, for calling a
// provider directly, for example in a unit test. It also returns a
// function that reports whether Get has been called on the Lazy or a copy
// of it, so a test can check that a provider fetches the input only when
// it should:
//
//	flags, fetched := givet.NewLazy(Flags{"beta": true}, nil)
//	page, err := renderPage(ctx, pageIn{User: anonymous, Flags: flags})
//	if fetched() {
//		t.Error("fetched flags for an anonymous user")
//	}
func NewLazy[T any](v T, err error) (Lazy[T], func() (fetched bool)) {
	e := finishedEntry(v, err)
	r := &run{
		ctx:     context.Background(),
		entries: map[reflect.Type]*entry{reflect.TypeFor[T](): e},
		fetched: new(atomic.Bool),
	}
	return Lazy[T]{r: r}, r.fetched.Load
}

// Get starts fetching T if no one has yet and blocks until it is ready or
// the run is cancelled. A failed Get does not fail the calling node unless
// the node returns the error, so Get is also how a node tolerates a failed
// dependency.
//
// For a Lazy made by NewLazy, Get returns its value and error as given.
func (l Lazy[T]) Get() (T, error) {
	var zero T
	if l.r == nil {
		return zero, ErrNotBound
	}
	t := reflect.TypeFor[T]()
	if l.r.fetched != nil { // made by NewLazy
		l.r.fetched.Store(true)
		e := l.r.entries[t]
		if e.err != nil {
			return zero, e.err
		}
		v, _ := e.val.(T) // a nil interface value is T's zero value
		return v, nil
	}
	r := l.r
	var ready []*entry
	e := r.start(t, true, &ready)
	for _, w := range ready {
		if w != e {
			go r.drain(w)
		}
	}
	// If T is ready at once, run it here rather than block, but hand what
	// it unblocks to new goroutines, so Get returns as soon as T is done.
	if len(ready) > 0 && ready[len(ready)-1] == e {
		if next := r.step(e); next != nil {
			go r.drain(next)
		}
	}
	e.mu.Lock()
	var done chan struct{}
	if !e.finished {
		if e.done == nil {
			e.done = make(chan struct{})
		}
		done = e.done
	}
	e.mu.Unlock()
	if done != nil {
		select {
		case <-done:
		case <-r.ctx.Done():
			return zero, r.ctx.Err()
		}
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
