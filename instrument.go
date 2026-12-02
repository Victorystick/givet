package givet

import (
	"context"
	"reflect"
	"runtime/pprof"
	"time"
)

// An Instrument adds tracing, metrics, profiling labels or logging to the
// nodes of a run. Pass instruments to a run with Instrumented.
//
// StartNode is called on the goroutine that runs the node, once its inputs
// are ready, just before its provider is called. The returned context is the
// one the provider receives, so an Instrument can put a tracing span or
// profiling labels into it. The returned function, if not nil, is called
// with the node's Result once the provider has returned.
//
// Every node gets exactly one StartNode and one call of the function it
// returns. That includes a node whose provider is never called because a
// plain input failed or the run was cancelled: Result.Skipped tells it
// apart. An Instrument can't change a node's result.
//
// Seeds and Into outputs aren't nodes with work of their own, so they
// aren't instrumented. Out outputs are.
//
// StartNode and the function it returns are called concurrently for
// different nodes, and must not panic. One goroutine may run several nodes
// in turn, the goroutine that called Run among them, so an Instrument that
// changes goroutine state, such as profile labels, must restore it in the
// function it returns.
type Instrument interface {
	StartNode(ctx context.Context, n Node) (context.Context, func(Result))
}

// InstrumentFunc is a function that implements Instrument.
type InstrumentFunc func(ctx context.Context, n Node) (context.Context, func(Result))

// StartNode calls f.
func (f InstrumentFunc) StartNode(ctx context.Context, n Node) (context.Context, func(Result)) {
	return f(ctx, n)
}

// Node describes the node an Instrument is called for. Its fields come
// from the registry and the Go types involved, never from request data, so
// Name is safe to use as a metric attribute.
type Node struct {
	// Name is the type the node produces, such as "petclinic.Pet", or
	// "Out[T]" for an Out output.
	Name string
	// Type is the type the node produces.
	Type reflect.Type
	// Output is true for an Out output of this run, false for a provider.
	Output bool
	// Lazy is true if the node was started by Lazy.Get rather than
	// because a node or an output needed it right away.
	Lazy bool
}

// Result is what an Instrument learns about a node once it has finished.
type Result struct {
	// Err is the error the node failed with, or nil.
	Err error
	// Skipped is true if the provider wasn't called: a plain input failed
	// (Err is a *DepError) or the run had been cancelled by the time the
	// node's inputs were ready.
	Skipped bool
	// Waited is how long the node waited for its inputs, from when it was
	// started until StartNode was called.
	Waited time.Duration
	// Ran is how long the provider took, from StartNode until it returned.
	// It's zero for a skipped node.
	Ran time.Duration
}

// Instrumented is a RunOption that applies the given instruments to every
// node of the run. They are started in order, each receiving the context
// returned by the one before, and ended in reverse order.
func Instrumented(ins ...Instrument) RunOption {
	return optFunc(func(c *config) {
		c.instruments = append(c.instruments, ins...)
	})
}

// ProfileLabels returns an Instrument that sets the pprof label
// "givet.node" to the node's Name while its provider runs, so CPU and
// other goroutine profiles can be filtered or grouped by node, as in
// go tool pprof -tagfocus givet.node=petclinic.Pet. Goroutines a provider
// starts inherit the label.
//
// When the provider returns, the goroutine gets back the labels of the
// context passed to Run. Set the caller's labels with pprof.Do, which puts
// them in that context too, and the goroutine that called Run keeps them.
//
// Put it after a tracing Instrument to have the tracing span in the
// context it labels.
func ProfileLabels() Instrument {
	return InstrumentFunc(func(ctx context.Context, n Node) (context.Context, func(Result)) {
		orig := ctx
		ctx = pprof.WithLabels(ctx, pprof.Labels("givet.node", n.Name))
		pprof.SetGoroutineLabels(ctx)
		return ctx, func(Result) { pprof.SetGoroutineLabels(orig) }
	})
}
