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
	typ reflect.Type
	val any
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
// error. To seed an interface type, instantiate explicitly:
// Seed[io.Reader](r).
func Seed[T any](v T) RunOption {
	return optFunc(func(c *config) {
		c.seeds = append(c.seeds, seed{typ: reflect.TypeFor[T](), val: v})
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

// entry is one node of a run: a provider's result, a seed, or an output.
// A node doesn't get a goroutine until it is ready. pending counts its
// non-lazy inputs that haven't finished; the goroutine that finishes the
// last of them runs the node, or starts a goroutine for it if it already
// has another node to run.
type entry struct {
	// Set before the node is ready, and read-only after.
	sp      *spec    // nil for a seed or a failed start
	args    []*entry // non-lazy inputs; nil at lazy positions
	lazy    bool     // started by Lazy.Get, for instruments
	out     int      // 1 + the index of the output, or 0
	waited  bool     // some input wasn't finished when the node started
	created time.Time
	pending atomic.Int32

	mu       sync.Mutex
	finished bool
	waiters  []*entry      // nodes to notify when this one finishes
	wbuf     [2]*entry     // initial storage for waiters, which are usually few
	done     chan struct{} // made by a blocked Lazy.Get; closed on finish
	val      any
	err      error
}

// finishedEntry returns an entry that is already finished.
func finishedEntry(v any, err error) *entry {
	return &entry{finished: true, val: v, err: err}
}

type run struct {
	reg *Registry
	ctx context.Context
	ins []Instrument

	mu      sync.Mutex
	entries map[reflect.Type]*entry
	closed  bool // set once the outputs are done; no new nodes start after

	outputs  []output
	errs     []error
	outsLeft atomic.Int32
	outsDone chan struct{} // closed when the last output finishes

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
// from Validate, needed seeds that weren't supplied, conflicting seeds,
// overlapping targets, misused labels) are returned before anything runs.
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
	r := &run{
		reg:      reg,
		ctx:      ctx,
		ins:      c.instruments,
		entries:  make(map[reflect.Type]*entry, len(c.seeds)),
		outputs:  c.outputs,
		errs:     make([]error, len(c.outputs)),
		outsDone: make(chan struct{}),
	}
	for _, s := range c.seeds {
		r.entries[s.typ] = finishedEntry(s.val, nil)
	}

	r.outsLeft.Store(int32(len(c.outputs)))
	var ready []*entry
	for i, o := range c.outputs {
		r.prepare(&entry{sp: o.spec, out: i + 1}, &ready)
	}
	// Run's own goroutine takes one ready node, so a run whose nodes form
	// a single chain starts no goroutines at all.
	if len(ready) > 0 {
		for _, e := range ready[1:] {
			go r.drain(e)
		}
		r.drain(ready[0])
	}
	if len(c.outputs) > 0 {
		<-r.outsDone
	}
	cancel()
	// From here on, start doesn't start new nodes: a Lazy kept past its
	// node (or past Run) gets the context's error. Setting closed under mu
	// orders every nodes.Add before the Wait below.
	r.mu.Lock()
	r.closed = true
	r.mu.Unlock()
	r.nodes.Wait()
	return errors.Join(r.errs...)
}

// start returns the entry for t, preparing its provider (and, first, its
// non-lazy dependencies) if this is the first request for t in the run.
// Nodes that are ready at once are appended to ready, for the caller to
// run. Once the run is closed, a new request fails with the context's
// error. lazy reports whether the request comes from Lazy.Get.
func (r *run) start(t reflect.Type, lazy bool, ready *[]*entry) *entry {
	r.mu.Lock()
	if e, ok := r.entries[t]; ok {
		r.mu.Unlock()
		return e
	}
	sp := r.reg.providers[t]
	var e *entry
	fresh := false
	switch {
	case r.closed:
		e = finishedEntry(nil, r.ctx.Err())
	case sp == nil: // only reachable via a misused Lazy; checkConfig catches the rest
		e = finishedEntry(nil, fmt.Errorf("%w for %v", ErrNoProvider, t))
	default:
		e = &entry{sp: sp, lazy: lazy}
		fresh = true
		r.nodes.Add(1) // under mu, so it can't race with Run's nodes.Wait
	}
	r.entries[t] = e
	r.mu.Unlock()
	if fresh {
		r.prepare(e, ready)
	}
	return e
}

// prepare starts e's non-lazy dependencies and registers e with each one
// that hasn't finished. If none is pending, e is appended to ready.
// Recursion terminates because Validate has rejected cycles.
func (r *run) prepare(e *entry, ready *[]*entry) {
	if len(r.ins) > 0 {
		e.created = time.Now()
	}
	e.args = make([]*entry, len(e.sp.deps))
	e.pending.Store(1) // held until every dependency is registered
	for i, d := range e.sp.deps {
		if d.kind == lazyDep {
			continue
		}
		a := r.start(d.typ, false, ready)
		e.args[i] = a
		a.mu.Lock()
		if !a.finished {
			e.waited = true
			e.pending.Add(1)
			if a.waiters == nil {
				a.waiters = a.wbuf[:0]
			}
			a.waiters = append(a.waiters, e)
		}
		a.mu.Unlock()
	}
	if e.pending.Add(-1) == 0 {
		*ready = append(*ready, e)
	}
}

// drain runs e, then, for as long as there is one, a node that e's
// completion made ready.
func (r *run) drain(e *entry) {
	for e != nil {
		e = r.step(e)
	}
}

// step runs e and notifies its waiters. It starts a goroutine for each
// waiter that became ready except one, which it returns for the caller to
// run next.
func (r *run) step(e *entry) *entry {
	v, err := r.exec(e)
	if e.out > 0 {
		o := r.outputs[e.out-1]
		if err != nil {
			r.errs[e.out-1] = &OutputError{Label: o.label, Target: o.target, Err: err}
		} else {
			o.write(v)
		}
		if r.outsLeft.Add(-1) == 0 {
			close(r.outsDone)
		}
		return nil
	}

	e.mu.Lock()
	e.val, e.err, e.finished = v, err, true
	waiters := e.waiters
	e.waiters = nil
	if e.done != nil {
		close(e.done)
	}
	e.mu.Unlock()

	var next *entry
	for _, w := range waiters {
		if w.pending.Add(-1) == 0 {
			if next == nil {
				next = w
			} else {
				go r.drain(w)
			}
		}
	}
	r.nodes.Done()
	return next
}

// exec calls e's spec once its non-lazy dependencies have finished. If a
// plain dependency failed, the spec is not called and fails with a
// *DepError; a failed Try dependency is passed to it instead.
func (r *run) exec(e *entry) (any, error) {
	sp := e.sp
	if len(r.ins) == 0 || sp.plumbing {
		if err := r.depErr(e); err != nil {
			return nil, err
		}
		return r.call(r.ctx, sp, e.args)
	}

	called := time.Now()
	waitErr := r.depErr(e)

	n := Node{Name: sp.name, Type: sp.typ, Output: sp.output, Lazy: e.lazy}
	ctx := r.ctx
	ends := make([]func(Result), len(r.ins))
	for i, in := range r.ins {
		ctx, ends[i] = in.StartNode(ctx, n)
	}

	res := Result{Waited: called.Sub(e.created)}
	var v any
	if waitErr != nil {
		res.Err, res.Skipped = waitErr, true
	} else {
		v, res.Err = r.call(ctx, sp, e.args)
		res.Ran = time.Since(called)
	}
	for i := len(ends) - 1; i >= 0; i-- {
		if ends[i] != nil {
			ends[i](res)
		}
	}
	return v, res.Err
}

// depErr returns a *DepError for the first plain dependency of e that
// failed. A node that had to wait for its inputs and finds the run
// cancelled fails with the context's error instead of being called.
func (r *run) depErr(e *entry) error {
	for i, d := range e.sp.deps {
		if d.kind == plainDep && e.args[i].err != nil {
			return &DepError{Type: d.typ, Err: e.args[i].err}
		}
	}
	if e.waited {
		return r.ctx.Err()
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
		switch {
		case seeded[s.typ]:
			errs = append(errs, fmt.Errorf("givet: %v seeded twice", s.typ))
		case reg.providers[s.typ] != nil:
			errs = append(errs, fmt.Errorf("givet: %v is both seeded and provided", s.typ))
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
