package givet

import (
	"context"
	"errors"
	"runtime/pprof"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"
)

type (
	insA      int
	insB      int
	insBroken int
	insAfter  int // depends on insBroken, so it's skipped
	insLazy   int
	insPanics int
)

type ctxKey string

// eventLog is shared between recorders, to check the order they're called in.
type eventLog struct {
	mu     sync.Mutex
	events []string
}

// recorder is an Instrument that records each node's start and result,
// and tags the context so the provider can see it ran.
type recorder struct {
	name string
	log  *eventLog // also guards nodes and results

	nodes   map[string]Node
	results map[string]Result
}

func newRecorder(name string, log *eventLog) *recorder {
	return &recorder{name: name, log: log, nodes: map[string]Node{}, results: map[string]Result{}}
}

func (r *recorder) StartNode(ctx context.Context, n Node) (context.Context, func(Result)) {
	r.log.mu.Lock()
	defer r.log.mu.Unlock()
	r.nodes[n.Name] = n
	r.log.events = append(r.log.events, r.name+" start "+n.Name)
	return context.WithValue(ctx, ctxKey(r.name), n.Name), func(res Result) {
		r.log.mu.Lock()
		defer r.log.mu.Unlock()
		r.results[n.Name] = res
		r.log.events = append(r.log.events, r.name+" end "+n.Name)
	}
}

func TestInstrument(t *testing.T) {
	var mu sync.Mutex // guards seen
	seen := map[string]string{}
	saw := func(ctx context.Context, node string) {
		mu.Lock()
		defer mu.Unlock()
		a, _ := ctx.Value(ctxKey("a")).(string)
		b, _ := ctx.Value(ctxKey("b")).(string)
		seen[node] = a + "," + b
	}

	reg := NewRegistry()
	Provide(reg, func(ctx context.Context, _ none) (insA, error) {
		saw(ctx, "A")
		time.Sleep(20 * time.Millisecond)
		return 1, nil
	})
	Provide(reg, func(ctx context.Context, in struct {
		A insA
		L Lazy[insLazy]
	}) (insB, error) {
		saw(ctx, "B")
		l, err := in.L.Get()
		return insB(int(in.A) + int(l)), err
	})
	Provide(reg, func(ctx context.Context, _ none) (insLazy, error) { return 2, nil })
	Provide(reg, func(ctx context.Context, _ none) (insBroken, error) { return 0, errors.New("boom") })
	Provide(reg, func(ctx context.Context, in struct{ X insBroken }) (insAfter, error) {
		t.Error("insAfter called despite a failed input")
		return 0, nil
	})

	log := &eventLog{}
	a, b := newRecorder("a", log), newRecorder("b", log)
	nop := InstrumentFunc(func(ctx context.Context, n Node) (context.Context, func(Result)) {
		return ctx, nil // a nil end function is allowed
	})

	var bv insB
	var out string
	var after insAfter
	err := Run(context.Background(), reg,
		Instrumented(a, nop),
		Instrumented(b), // appends to the instruments above
		Into(&bv),
		Into(&after),
		Out(&out, func(ctx context.Context, in struct{ B insB }) (string, error) {
			saw(ctx, "Out")
			return "ok", nil
		}),
	)
	if err == nil || !strings.Contains(err.Error(), "boom") {
		t.Fatalf("err = %v, want the insBroken failure", err)
	}
	if bv != 3 || out != "ok" {
		t.Errorf("bv, out = %v, %q", bv, out)
	}

	// The provider receives the context from the last instrument, which
	// was built on the first one's.
	for _, node := range []string{"A", "B", "Out"} {
		want := map[string]string{"A": "givet.insA", "B": "givet.insB", "Out": "Out[string]"}[node]
		if got := seen[node]; got != want+","+want {
			t.Errorf("%s saw context values %q, want both instruments' %q", node, got, want)
		}
	}

	// Every node except the Into outputs is instrumented, by both.
	var names []string
	for name := range a.nodes {
		names = append(names, name)
	}
	sort.Strings(names)
	want := "Out[string] givet.insA givet.insAfter givet.insB givet.insBroken givet.insLazy"
	if got := strings.Join(names, " "); got != want {
		t.Errorf("instrumented nodes = %s\nwant %s", got, want)
	}
	if len(b.nodes) != len(a.nodes) {
		t.Errorf("second instrument saw %d nodes, first %d", len(b.nodes), len(a.nodes))
	}

	if n := a.nodes["givet.insLazy"]; !n.Lazy || n.Output {
		t.Errorf("insLazy node = %+v, want Lazy", n)
	}
	if n := a.nodes["givet.insB"]; n.Lazy || n.Output || n.Type.String() != "givet.insB" {
		t.Errorf("insB node = %+v", n)
	}
	if n := a.nodes["Out[string]"]; !n.Output {
		t.Errorf("Out node = %+v, want Output", n)
	}

	if r := a.results["givet.insB"]; r.Err != nil || r.Skipped || r.Waited < 15*time.Millisecond {
		t.Errorf("insB result = %+v, want success after waiting ~20ms for insA", r)
	}
	if r := a.results["givet.insA"]; r.Err != nil || r.Ran < 15*time.Millisecond {
		t.Errorf("insA result = %+v, want success after running ~20ms", r)
	}
	var de *DepError
	if r := a.results["givet.insAfter"]; !r.Skipped || r.Ran != 0 || !errors.As(r.Err, &de) {
		t.Errorf("insAfter result = %+v, want skipped with a *DepError", r)
	}
	if r := a.results["givet.insBroken"]; r.Skipped || r.Err == nil {
		t.Errorf("insBroken result = %+v, want a failure that isn't skipped", r)
	}

	// Per node, instruments start in order and end in reverse.
	for _, name := range names {
		var order []string
		for _, l := range log.events {
			if strings.HasSuffix(l, " "+name) {
				order = append(order, strings.TrimSuffix(l, " "+name))
			}
		}
		if got := strings.Join(order, ", "); got != "a start, b start, b end, a end" {
			t.Errorf("%s: order = %s", name, got)
		}
	}
}

func TestInstrumentSeesPanic(t *testing.T) {
	reg := NewRegistry()
	Provide(reg, func(ctx context.Context, _ none) (insPanics, error) { panic("oops") })

	var got Result
	ins := InstrumentFunc(func(ctx context.Context, n Node) (context.Context, func(Result)) {
		return ctx, func(r Result) { got = r }
	})
	var v insPanics
	Run(context.Background(), reg, Instrumented(ins), Into(&v))
	var pe *PanicError
	if !errors.As(got.Err, &pe) || got.Skipped {
		t.Errorf("result = %+v, want a *PanicError", got)
	}
}

func TestProfileLabels(t *testing.T) {
	reg := NewRegistry()
	var label string
	var ok bool
	Provide(reg, func(ctx context.Context, _ none) (insA, error) {
		label, ok = pprof.Label(ctx, "givet.node")
		return 0, nil
	})
	var v insA
	mustRun(t, reg, Instrumented(ProfileLabels()), Into(&v))
	if !ok || label != "givet.insA" {
		t.Errorf("givet.node label = %q, %v; want givet.insA", label, ok)
	}
}

type (
	lblOuter int
	lblInner int
)

// goroutineLabels returns the pprof labels of the calling goroutine, as
// the goroutine profile prints them.
//
//go:noinline
func goroutineLabels() string {
	var b strings.Builder
	pprof.Lookup("goroutine").WriteTo(&b, 1)
	for _, rec := range strings.Split(b.String(), "\n\n") {
		if strings.Contains(rec, "givet.goroutineLabels") {
			for _, line := range strings.Split(rec, "\n") {
				if l, ok := strings.CutPrefix(line, "# labels: "); ok {
					return l
				}
			}
			return ""
		}
	}
	return ""
}

// A node that fetches a Lazy keeps its own profile label for the rest of
// its work. Get runs ready nodes on new goroutines rather than its own;
// this guards against that changing.
func TestProfileLabelsAfterLazyGet(t *testing.T) {
	reg := NewRegistry()
	Provide(reg, func(context.Context, none) (lblInner, error) { return 1, nil })
	var before, after string
	Provide(reg, func(_ context.Context, in struct{ I Lazy[lblInner] }) (lblOuter, error) {
		before = goroutineLabels()
		in.I.Get()
		after = goroutineLabels()
		return 0, nil
	})
	var v lblOuter
	mustRun(t, reg, Instrumented(ProfileLabels()), Into(&v))
	if !strings.Contains(before, "givet.lblOuter") {
		t.Fatalf("labels before Get = %s, want givet.lblOuter", before)
	}
	if after != before {
		t.Errorf("labels after Get = %s, want %s", after, before)
	}
}

// The goroutine that calls Run keeps labels set with pprof.Do, though it
// runs labeled nodes itself.
func TestProfileLabelsOfRunCaller(t *testing.T) {
	reg := NewRegistry()
	Provide(reg, func(context.Context, none) (lblInner, error) { return 1, nil })
	Provide(reg, func(_ context.Context, in struct{ I lblInner }) (lblOuter, error) { return 0, nil })
	pprof.Do(context.Background(), pprof.Labels("caller", "handler"), func(ctx context.Context) {
		before := goroutineLabels()
		var v lblOuter
		if err := Run(ctx, reg, Instrumented(ProfileLabels()), Into(&v)); err != nil {
			t.Fatal(err)
		}
		if after := goroutineLabels(); after != before {
			t.Errorf("labels after Run = %s, want %s", after, before)
		}
	})
}
