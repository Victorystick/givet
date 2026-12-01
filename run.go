package givet

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"runtime/debug"
	"sort"
	"sync"
	"sync/atomic"
	"time"
)

// RunOption configures a Run: seeds and outputs.
type RunOption interface{ apply(*config) }

type config struct {
	seeds       []seed
	outputs     []output
	instruments []Instrument
	labelErrs   []error // misused Labels, reported by checkConfig
}

type seed struct {
	typ      reflect.Type
	val      any
	override bool // from Override: replaces a provider
}

type output struct {
	spec   *spec
	label  string  // from Label; empty if the output isn't labeled
	target any     // the pointer passed in, for errors
	addr   uintptr // target memory range, for overlap checks
	size   uintptr
	write  func(v any) // stores v into the target
}

type optFunc func(*config)

func (f optFunc) apply(c *config) { f(c) }

// Seed supplies a per-request value of type T (a session, headers, ...),
// available to nodes like any provided type. Providers may only depend on
// types declared with DeclareSeed, but any type can be seeded for the Out
// nodes of a single run. Seeding a type that also has a provider is an
// error; use Override for that. To seed an interface type, instantiate
// explicitly: Seed[io.Reader](r).
func Seed[T any](v T) RunOption {
	return optFunc(func(c *config) {
		c.seeds = append(c.seeds, seed{typ: reflect.TypeFor[T](), val: v})
	})
}

// Override supplies v as the value of T for one run, in place of T's
// provider, which doesn't run. Nor do T's own dependencies, unless
// something else needs them, so the run needs no seeds for them.
//
// Use it to carry a value from one run into the next, such as a read
// after a write that reuses what the write loaded:
//
//	err := givet.Run(ctx, reg, givet.Seed(id), givet.Into(&owner), givet.Into(&added))
//	...
//	err = givet.Run(ctx, reg, givet.Seed(id), givet.Override(owner), givet.Into(&list))
//
// What isn't overridden runs again, and so sees the write. Use it also to
// replace one provider in a test. T must have a provider; for a type
// without one, use Seed. Like a seed, an overridden value isn't a node of
// the run, so Instruments don't see it.
func Override[T any](v T) RunOption {
	return optFunc(func(c *config) {
		c.seeds = append(c.seeds, seed{typ: reflect.TypeFor[T](), val: v, override: true})
	})
}

// Into is an output that writes the value of type T into *dst.
func Into[T any](dst *T) RunOption {
	t := reflect.TypeFor[T]()
	sp := &spec{
		name:     "Into[" + t.String() + "]",
		typ:      t,
		plumbing: true,
		deps:     []dep{{typ: t}},
		call: func(_ context.Context, _ *run, args []*entry) (any, error) {
			return args[0].val, nil
		},
	}
	return newOutput(dst, sp)
}

// Out is an output that computes a value from its inputs, exactly like a
// provider, and writes it into *dst. Out nodes are not keyed and cannot be
// depended on.
func Out[In, R any](dst *R, f func(context.Context, In) (R, error)) RunOption {
	sp := buildSpec(f)
	sp.name = fmt.Sprintf("Out[%v]", reflect.TypeFor[R]())
	sp.output = true
	return newOutput(dst, sp)
}

// Label names the outputs that o adds to a run, usually one Into or Out.
// The label of a failed output is OutputError.Label, so a caller with a
// name for each output, such as the field a client asked for, can tell
// which one failed:
//
//	for _, name := range requested {
//		opts = append(opts, givet.Label(name, outputFor(name)))
//	}
//	err := givet.Run(ctx, reg, opts...)
//	// each *OutputError in err has the name as its Label
//
// Labels also appear in error messages. They aren't given to Instruments,
// since a label may be request data.
//
// The labels of a run must be unique and not empty, and a Label must wrap
// at least one output; Run reports a violation as a configuration error.
// Seeds and Instruments in o pass through unlabeled. When Labels are
// nested, the outermost one applies.
func Label(label string, o RunOption) RunOption {
	return optFunc(func(c *config) {
		n := len(c.outputs)
		o.apply(c)
		switch {
		case label == "":
			c.labelErrs = append(c.labelErrs, errors.New("givet: empty output label"))
		case len(c.outputs) == n:
			c.labelErrs = append(c.labelErrs, fmt.Errorf("givet: label %q labels no output", label))
		}
		for i := n; i < len(c.outputs); i++ {
			c.outputs[i].label = label
		}
	})
}

// describe names o for error messages: its label, if any, and its
// target's type.
func (o output) describe() string {
	if o.label != "" {
		return fmt.Sprintf("%q (%T)", o.label, o.target)
	}
	return fmt.Sprintf("%T", o.target)
}

func newOutput[T any](dst *T, sp *spec) RunOption {
	if dst == nil {
		panic("givet: nil output target")
	}
	return optFunc(func(c *config) {
		c.outputs = append(c.outputs, output{
			spec:   sp,
			target: dst,
			addr:   reflect.ValueOf(dst).Pointer(),
			size:   reflect.TypeFor[T]().Size(),
			write: func(v any) {
				if v == nil {
					var zero T
					*dst = zero
				} else {
					*dst = v.(T)
				}
			},
		})
	})
}

// ---------- Per-run state ----------

type entry struct {
	done chan struct{} // closed once val and err are set
	val  any
	err  error
}

type run struct {
	reg *Registry
	ctx context.Context
	ins []Instrument

	mu      sync.Mutex
	entries map[reflect.Type]*entry
	closed  bool // set once the outputs are done; no new nodes start after

	// fetched is set only on the stand-in run of a NewLazy, and records
	// whether Get was called.
	fetched *atomic.Bool
	nodes   sync.WaitGroup
}

// Run evaluates the outputs given in opts, with the given seeds, and returns
// once all outputs have finished. Output targets must not be read before Run
// returns.
//
// The returned error is errors.Join of an *OutputError per failed output;
// outputs that succeeded keep their values. Configuration errors (those
// from Validate, needed seeds that weren't supplied, conflicting seeds or
// overrides, overlapping targets, misused labels) are returned before
// anything runs.
//
// When the outputs are done, Run cancels the context passed to the nodes
// and waits for any node still running, so no goroutines outlive it as long
// as nodes respect their context.
func Run(ctx context.Context, reg *Registry, opts ...RunOption) error {
	if err := reg.Validate(); err != nil {
		return err
	}
	var c config
	for _, o := range opts {
		o.apply(&c)
	}
	if err := checkConfig(reg, &c); err != nil {
		return err
	}

	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	r := &run{reg: reg, ctx: ctx, ins: c.instruments, entries: map[reflect.Type]*entry{}}
	for _, s := range c.seeds {
		e := &entry{done: make(chan struct{}), val: s.val}
		close(e.done)
		r.entries[s.typ] = e
	}

	errs := make([]error, len(c.outputs))
	var outs sync.WaitGroup
	for i, o := range c.outputs {
		args := r.startDeps(o.spec)
		outs.Add(1)
		go func() {
			defer outs.Done()
			v, err := r.exec(o.spec, args, false)
			if err != nil {
				errs[i] = &OutputError{Label: o.label, Target: o.target, Err: err}
				return
			}
			o.write(v)
		}()
	}
	outs.Wait()
	cancel()
	// From here on, start doesn't start new nodes: a Lazy kept past its
	// node (or past Run) gets the context's error. Setting closed under mu
	// orders every nodes.Add before the Wait below.
	r.mu.Lock()
	r.closed = true
	r.mu.Unlock()
	r.nodes.Wait()
	return errors.Join(errs...)
}

// start returns the entry for t, starting its provider (and, first, its
// non-lazy dependencies) if this is the first request for t in the run.
// Once the run is closed, a new request fails with the context's error.
// lazy reports whether the request comes from Lazy.Get.
func (r *run) start(t reflect.Type, lazy bool) *entry {
	r.mu.Lock()
	if e, ok := r.entries[t]; ok {
		r.mu.Unlock()
		return e
	}
	e := &entry{done: make(chan struct{})}
	r.entries[t] = e
	if r.closed {
		r.mu.Unlock()
		e.err = r.ctx.Err()
		close(e.done)
		return e
	}
	r.nodes.Add(1) // under mu, so it can't race with Run's nodes.Wait
	r.mu.Unlock()

	sp := r.reg.providers[t]
	if sp == nil { // only reachable via a misused Lazy; checkConfig catches the rest
		e.err = fmt.Errorf("%w for %v", ErrNoProvider, t)
		close(e.done)
		r.nodes.Done()
		return e
	}
	args := r.startDeps(sp)
	go func() {
		defer r.nodes.Done()
		defer close(e.done)
		e.val, e.err = r.exec(sp, args, lazy)
	}()
	return e
}

// startDeps starts every non-lazy dependency of sp. Recursion terminates
// because Validate has rejected cycles.
func (r *run) startDeps(sp *spec) []*entry {
	args := make([]*entry, len(sp.deps))
	for i, d := range sp.deps {
		if d.kind != lazyDep {
			args[i] = r.start(d.typ, false)
		}
	}
	return args
}

// exec waits for sp's non-lazy dependencies, then calls it. If a plain
// dependency failed, sp is not called and fails with a *DepError; a failed
// Try dependency is passed to sp instead. lazy reports whether sp was
// started by Lazy.Get, for instruments.
func (r *run) exec(sp *spec, args []*entry, lazy bool) (any, error) {
	if len(r.ins) == 0 || sp.plumbing {
		if err := r.wait(sp, args); err != nil {
			return nil, err
		}
		return r.call(r.ctx, sp, args)
	}

	started := time.Now()
	waitErr := r.wait(sp, args)
	called := time.Now()

	n := Node{Name: sp.name, Type: sp.typ, Output: sp.output, Lazy: lazy}
	ctx := r.ctx
	ends := make([]func(Result), len(r.ins))
	for i, in := range r.ins {
		ctx, ends[i] = in.StartNode(ctx, n)
	}

	res := Result{Waited: called.Sub(started)}
	var v any
	if waitErr != nil {
		res.Err, res.Skipped = waitErr, true
	} else {
		v, res.Err = r.call(ctx, sp, args)
		res.Ran = time.Since(called)
	}
	for i := len(ends) - 1; i >= 0; i-- {
		if ends[i] != nil {
			ends[i](res)
		}
	}
	return v, res.Err
}

// wait blocks until sp's non-lazy dependencies have finished, and returns
// a *DepError for the first plain one that failed.
func (r *run) wait(sp *spec, args []*entry) error {
	for i, d := range sp.deps {
		if d.kind == lazyDep {
			continue
		}
		a := args[i]
		select {
		case <-a.done:
		case <-r.ctx.Done():
			return r.ctx.Err()
		}
		if a.err != nil && d.kind == plainDep {
			return &DepError{Type: d.typ, Err: a.err}
		}
	}
	return nil
}

// call calls sp with ctx, recovering a panic into a *PanicError.
func (r *run) call(ctx context.Context, sp *spec, args []*entry) (v any, err error) {
	defer func() {
		if p := recover(); p != nil {
			v, err = nil, &PanicError{Value: p, Stack: debug.Stack()}
		}
	}()
	return sp.call(ctx, r, args)
}

// ---------- Configuration checks ----------

func checkConfig(reg *Registry, c *config) error {
	errs := append([]error{}, c.labelErrs...)

	labeled := map[string]bool{}
	for _, o := range c.outputs {
		if o.label == "" {
			continue
		}
		if labeled[o.label] {
			errs = append(errs, fmt.Errorf("givet: label %q is on more than one output", o.label))
		}
		labeled[o.label] = true
	}

	seeded := map[reflect.Type]bool{}
	for _, s := range c.seeds {
		provided := reg.providers[s.typ] != nil
		switch {
		case seeded[s.typ]:
			errs = append(errs, fmt.Errorf("givet: %v seeded or overridden twice", s.typ))
		case s.override && !provided:
			errs = append(errs, fmt.Errorf("givet: Override[%v] for a type without a provider; use Seed", s.typ))
		case !s.override && provided:
			errs = append(errs, fmt.Errorf("givet: %v is both seeded and provided; use Override to replace its provider", s.typ))
		}
		seeded[s.typ] = true
	}

	// Every type reachable from the outputs, through lazy edges too, needs
	// a provider or a seed. Validate has checked the providers' own
	// dependencies, so only declared seeds and the Out nodes' dependencies
	// can be missing here.
	visited := map[reflect.Type]bool{}
	var visit func(sp *spec, name string)
	visit = func(sp *spec, name string) {
		for _, d := range sp.deps {
			if visited[d.typ] {
				continue
			}
			visited[d.typ] = true
			if seeded[d.typ] {
				continue
			}
			p := reg.providers[d.typ]
			switch {
			case p != nil:
				visit(p, p.name)
			case reg.seeds[d.typ]:
				errs = append(errs, fmt.Errorf("%w: declared seed %v was not seeded (needed by %s)", ErrNoProvider, d.typ, name))
			default:
				errs = append(errs, fmt.Errorf("%w for %v (needed by %s)", ErrNoProvider, d.typ, name))
			}
		}
	}
	for _, o := range c.outputs {
		name := o.spec.name
		if o.label != "" {
			name += fmt.Sprintf(" %q", o.label)
		}
		visit(o.spec, name)
	}

	// Output targets must not overlap: they are written concurrently.
	outs := make([]output, 0, len(c.outputs))
	for _, o := range c.outputs {
		if o.size > 0 {
			outs = append(outs, o)
		}
	}
	sort.Slice(outs, func(i, j int) bool { return outs[i].addr < outs[j].addr })
	for i := 1; i < len(outs); i++ {
		prev, cur := outs[i-1], outs[i]
		if cur.addr < prev.addr+prev.size {
			errs = append(errs, fmt.Errorf("givet: output targets %s and %s overlap", prev.describe(), cur.describe()))
		}
	}
	return errors.Join(errs...)
}
