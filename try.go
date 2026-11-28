package givet

import "reflect"

// Try[T] is an input field for a dependency that starts right away, like a
// plain field, but whose failure doesn't fail the node. The node is called
// once T has finished, whether it succeeded or failed, so Get never blocks.
//
// Use it for a dependency the node can do without, such as an optional
// part of a response. Lazy also tolerates failure, but starts only when Get
// is called, so it doesn't overlap with the node's other inputs.
type Try[T any] struct {
	val   T
	err   error
	bound bool
}

// Get returns T's value, or the error it failed with wrapped in a
// *DepError. A Try not created by Run or NewTry returns ErrNotBound.
func (t Try[T]) Get() (T, error) {
	if !t.bound {
		var zero T
		return zero, ErrNotBound
	}
	return t.val, t.err
}

// NewTry returns a Try holding v and err, for calling a provider directly,
// for example in a unit test.
func NewTry[T any](v T, err error) Try[T] {
	return Try[T]{val: v, err: err, bound: true}
}

// tryField is implemented by every Try[T]; buildSpec uses it to recognize
// Try fields and to fill them from a finished entry.
type tryField interface {
	tryElem() reflect.Type
	fill(*entry) reflect.Value
}

var tryIface = reflect.TypeFor[tryField]()

func (Try[T]) tryElem() reflect.Type { return reflect.TypeFor[T]() }

func (Try[T]) fill(e *entry) reflect.Value {
	t := Try[T]{bound: true}
	switch {
	case e.err != nil:
		t.err = &DepError{Type: reflect.TypeFor[T](), Err: e.err}
	case e.val != nil:
		t.val = e.val.(T)
	}
	return reflect.ValueOf(t)
}
