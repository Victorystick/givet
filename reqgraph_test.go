package givet

import (
	"context"
	"errors"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

type (
	User    struct{ Name string }
	Session string
	Perms   []string
	Flags   map[string]bool
	slowA   int
	slowB   int
	broken  int
	cycA    int
	cycB    int
)

type none = struct{}

func mustRun(t *testing.T, reg *Registry, opts ...RunOption) {
	t.Helper()
	if err := Run(context.Background(), reg, opts...); err != nil {
		t.Fatal(err)
	}
}

func TestDedup(t *testing.T) {
	var calls atomic.Int32
	reg := NewRegistry()
	Provide(reg, func(ctx context.Context, _ none) (User, error) {
		calls.Add(1)
		time.Sleep(10 * time.Millisecond)
		return User{"ada"}, nil
	})
	Provide(reg, func(ctx context.Context, in struct{ U User }) (Perms, error) {
		return Perms{in.U.Name + ":admin"}, nil
	})

	var u User
	var p Perms
	var name string
	mustRun(t, reg,
		Into(&u),
		Into(&p),
		Out(&name, func(ctx context.Context, in struct{ U User }) (string, error) { return in.U.Name, nil }),
	)
	if n := calls.Load(); n != 1 {
		t.Errorf("User provided %d times, want 1", n)
	}
	if u.Name != "ada" || len(p) != 1 || p[0] != "ada:admin" || name != "ada" {
		t.Errorf("got %v %v %q", u, p, name)
	}
}

func TestIndependentNodesRunInParallel(t *testing.T) {
	reg := NewRegistry()
	Provide(reg, func(ctx context.Context, _ none) (slowA, error) { time.Sleep(50 * time.Millisecond); return 1, nil })
	Provide(reg, func(ctx context.Context, _ none) (slowB, error) { time.Sleep(50 * time.Millisecond); return 2, nil })

	var sum int
	start := time.Now()
	mustRun(t, reg, Out(&sum, func(ctx context.Context, in struct {
		A slowA
		B slowB
	}) (int, error) {
		return int(in.A) + int(in.B), nil
	}))
	if d := time.Since(start); d > 90*time.Millisecond {
		t.Errorf("took %v; A and B should have overlapped", d)
	}
	if sum != 3 {
		t.Errorf("sum = %d", sum)
	}
}

func TestFailurePropagatesOnlyToDependents(t *testing.T) {
	boom := errors.New("boom")
	var permsCalled atomic.Bool
	reg := NewRegistry()
	Provide(reg, func(ctx context.Context, _ none) (User, error) { return User{}, boom })
	Provide(reg, func(ctx context.Context, in struct{ U User }) (Perms, error) {
		permsCalled.Store(true)
		return nil, nil
	})
	Provide(reg, func(ctx context.Context, _ none) (Flags, error) { return Flags{"beta": true}, nil })

	var p Perms
	var f Flags
	err := Run(context.Background(), reg, Into(&p), Into(&f))

	if !errors.Is(err, boom) {
		t.Fatalf("err = %v, want it to wrap boom", err)
	}
	var oe *OutputError
	if !errors.As(err, &oe) || oe.Target != &p {
		t.Errorf("OutputError target = %v, want &p", oe)
	}
	var de *DepError
	if !errors.As(err, &de) {
		t.Errorf("no DepError in %v", err)
	}
	if permsCalled.Load() {
		t.Error("Perms provider was called despite its input failing")
	}
	if !f["beta"] {
		t.Error("independent output Flags should have succeeded")
	}
}

func TestLazyNotFetchedUnlessUsed(t *testing.T) {
	var fetched atomic.Bool
	reg := NewRegistry()
	Provide(reg, func(ctx context.Context, _ none) (Flags, error) {
		fetched.Store(true)
		return Flags{}, nil
	})

	var s string
	mustRun(t, reg, Out(&s, func(ctx context.Context, in struct{ F Lazy[Flags] }) (string, error) {
		return "skipped", nil
	}))
	if fetched.Load() {
		t.Error("lazy dependency was fetched without Get")
	}

	mustRun(t, reg, Out(&s, func(ctx context.Context, in struct{ F Lazy[Flags] }) (string, error) {
		_, err := in.F.Get()
		return "used", err
	}))
	if !fetched.Load() {
		t.Error("lazy dependency was not fetched after Get")
	}
}

func TestLazyErrorDoesNotFailNode(t *testing.T) {
	reg := NewRegistry()
	Provide(reg, func(ctx context.Context, _ none) (broken, error) { return 0, errors.New("down") })

	var s string
	mustRun(t, reg, Out(&s, func(ctx context.Context, in struct{ B Lazy[broken] }) (string, error) {
		if _, err := in.B.Get(); err != nil {
			return "fallback", nil
		}
		return "primary", nil
	}))
	if s != "fallback" {
		t.Errorf("s = %q", s)
	}
}

func TestPanicIsRecovered(t *testing.T) {
	reg := NewRegistry()
	Provide(reg, func(ctx context.Context, _ none) (User, error) { panic("oops") })

	var u User
	err := Run(context.Background(), reg, Into(&u))
	var pe *PanicError
	if !errors.As(err, &pe) || pe.Value != "oops" {
		t.Fatalf("err = %v, want PanicError(oops)", err)
	}
	// The message is one line; the stack is kept separately.
	if msg := pe.Error(); msg != "givet: panic: oops" {
		t.Errorf("Error() = %q, want one line without the stack", msg)
	}
	if !strings.Contains(string(pe.Stack), "TestPanicIsRecovered") {
		t.Errorf("Stack doesn't show where the panic came from:\n%s", pe.Stack)
	}
}

func TestCycles(t *testing.T) {
	t.Run("direct", func(t *testing.T) {
		reg := NewRegistry()
		Provide(reg, func(ctx context.Context, in struct{ B cycB }) (cycA, error) { return 0, nil })
		Provide(reg, func(ctx context.Context, in struct{ A cycA }) (cycB, error) { return 0, nil })
		err := reg.Validate()
		if !errors.Is(err, ErrCycle) {
			t.Fatalf("err = %v, want ErrCycle", err)
		}
		if !strings.Contains(err.Error(), "cycA -> givet.cycB -> givet.cycA") {
			t.Errorf("cycle path not reported: %v", err)
		}
	})
	t.Run("through lazy", func(t *testing.T) {
		reg := NewRegistry()
		Provide(reg, func(ctx context.Context, in struct{ B Lazy[cycB] }) (cycA, error) { return 0, nil })
		Provide(reg, func(ctx context.Context, in struct{ A cycA }) (cycB, error) { return 0, nil })
		var a cycA
		if err := Run(context.Background(), reg, Into(&a)); !errors.Is(err, ErrCycle) {
			t.Fatalf("err = %v, want ErrCycle", err)
		}
	})
}

func TestMissingProvider(t *testing.T) {
	t.Run("caught by Validate", func(t *testing.T) {
		reg := NewRegistry()
		Provide(reg, func(ctx context.Context, in struct{ S Session }) (User, error) { return User{}, nil })
		Provide(reg, func(ctx context.Context, in struct{ F Lazy[Flags] }) (Perms, error) { return nil, nil })
		err := reg.Validate()
		if !errors.Is(err, ErrNoProvider) {
			t.Fatalf("err = %v, want ErrNoProvider", err)
		}
		for _, want := range []string{"Session (needed by givet.User)", "Flags (needed by givet.Perms)"} {
			if !strings.Contains(err.Error(), want) {
				t.Errorf("err = %v, want it to mention %q", err, want)
			}
		}
	})
	t.Run("undeclared type can't be seeded for a provider", func(t *testing.T) {
		reg := NewRegistry()
		Provide(reg, func(ctx context.Context, in struct{ S Session }) (User, error) { return User{}, nil })
		var u User
		if err := Run(context.Background(), reg, Seed(Session("1")), Into(&u)); !errors.Is(err, ErrNoProvider) {
			t.Errorf("err = %v, want ErrNoProvider", err)
		}
	})
	t.Run("Out node", func(t *testing.T) {
		reg := NewRegistry()
		var s string
		err := Run(context.Background(), reg, Out(&s, func(ctx context.Context, in struct{ S Session }) (string, error) { return "", nil }))
		if !errors.Is(err, ErrNoProvider) || !strings.Contains(err.Error(), "Session") {
			t.Errorf("err = %v, want missing Session", err)
		}
	})
}

func TestDeclaredSeeds(t *testing.T) {
	newReg := func() *Registry {
		reg := NewRegistry()
		DeclareSeed[Session](reg)
		Provide(reg, func(ctx context.Context, in struct{ S Session }) (User, error) {
			return User{Name: "user-" + string(in.S)}, nil
		})
		Provide(reg, func(ctx context.Context, _ none) (Flags, error) { return Flags{"beta": true}, nil })
		return reg
	}

	if err := newReg().Validate(); err != nil {
		t.Fatalf("Validate: %v", err)
	}

	t.Run("seeded", func(t *testing.T) {
		var u User
		mustRun(t, newReg(), Seed(Session("42")), Into(&u))
		if u.Name != "user-42" {
			t.Errorf("u = %v", u)
		}
	})
	t.Run("needed but not seeded", func(t *testing.T) {
		var u User
		err := Run(context.Background(), newReg(), Into(&u))
		if !errors.Is(err, ErrNoProvider) || !strings.Contains(err.Error(), "declared seed givet.Session was not seeded") {
			t.Errorf("err = %v, want unseeded Session", err)
		}
	})
	t.Run("needed lazily but not seeded", func(t *testing.T) {
		var s string
		err := Run(context.Background(), newReg(), Out(&s, func(ctx context.Context, in struct{ S Lazy[Session] }) (string, error) { return "", nil }))
		if !errors.Is(err, ErrNoProvider) {
			t.Errorf("err = %v, want unseeded Session", err)
		}
	})
	t.Run("not needed", func(t *testing.T) {
		// Running part of the graph doesn't require every declared seed.
		var f Flags
		mustRun(t, newReg(), Into(&f))
		if !f["beta"] {
			t.Errorf("f = %v", f)
		}
	})
	t.Run("ad hoc seed for an Out node", func(t *testing.T) {
		var s string
		mustRun(t, newReg(), Seed(Perms{"x"}), Out(&s, func(ctx context.Context, in struct{ P Perms }) (string, error) {
			return in.P[0], nil
		}))
		if s != "x" {
			t.Errorf("s = %q", s)
		}
	})
}

func TestDeclareSeedPanics(t *testing.T) {
	mustPanic := func(t *testing.T, f func()) {
		t.Helper()
		defer func() {
			if recover() == nil {
				t.Error("did not panic")
			}
		}()
		f()
	}
	t.Run("twice", func(t *testing.T) {
		reg := NewRegistry()
		DeclareSeed[Session](reg)
		mustPanic(t, func() { DeclareSeed[Session](reg) })
	})
	t.Run("provided", func(t *testing.T) {
		reg := NewRegistry()
		Provide(reg, func(ctx context.Context, _ none) (Session, error) { return "", nil })
		mustPanic(t, func() { DeclareSeed[Session](reg) })
	})
	t.Run("then provided", func(t *testing.T) {
		reg := NewRegistry()
		DeclareSeed[Session](reg)
		mustPanic(t, func() { Provide(reg, func(ctx context.Context, _ none) (Session, error) { return "", nil }) })
	})
	t.Run("after freeze", func(t *testing.T) {
		reg := NewRegistry()
		if err := reg.Validate(); err != nil {
			t.Fatal(err)
		}
		mustPanic(t, func() { DeclareSeed[Session](reg) })
	})
}

func TestDuplicateProviderPanics(t *testing.T) {
	reg := NewRegistry()
	Provide(reg, func(ctx context.Context, _ none) (User, error) { return User{}, nil })
	defer func() {
		if recover() == nil {
			t.Error("duplicate Provide did not panic")
		}
	}()
	Provide(reg, func(ctx context.Context, _ none) (User, error) { return User{}, nil })
}

func TestUnexportedFieldPanics(t *testing.T) {
	defer func() {
		if recover() == nil {
			t.Error("unexported input field did not panic")
		}
	}()
	Provide(NewRegistry(), func(ctx context.Context, in struct{ u User }) (Perms, error) { return nil, nil })
}

func TestSeeds(t *testing.T) {
	reg := NewRegistry()
	DeclareSeed[Session](reg)
	Provide(reg, func(ctx context.Context, in struct{ S Session }) (User, error) {
		return User{Name: "user-" + string(in.S)}, nil
	})

	var u User
	mustRun(t, reg, Seed(Session("42")), Into(&u))
	if u.Name != "user-42" {
		t.Errorf("u = %v", u)
	}

	if err := Run(context.Background(), reg, Seed(User{}), Into(&u)); err == nil {
		t.Error("seeding a provided type should fail")
	}
	if err := Run(context.Background(), reg, Seed(Session("1")), Seed(Session("2")), Into(&u)); err == nil {
		t.Error("seeding a type twice should fail")
	}
}

func TestOverlappingTargetsRejected(t *testing.T) {
	reg := NewRegistry()
	Provide(reg, func(ctx context.Context, _ none) (User, error) { return User{}, nil })
	Provide(reg, func(ctx context.Context, _ none) (Session, error) { return "", nil })

	var resp struct {
		U User
		S Session
	}
	// Distinct fields: fine.
	mustRun(t, reg, Into(&resp.U), Into(&resp.S))

	// Same target twice.
	if err := Run(context.Background(), reg, Into(&resp.U), Into(&resp.U)); err == nil {
		t.Error("same target twice should fail")
	}
	// A struct and its own first field share an address.
	type wrap struct{ U User }
	var w wrap
	whole := Out(&w, func(ctx context.Context, in struct{ U User }) (wrap, error) { return wrap(in), nil })
	if err := Run(context.Background(), reg, whole, Into(&w.U)); err == nil {
		t.Error("overlapping struct and field targets should fail")
	}
}

func TestCancellationStopsWaitingNodes(t *testing.T) {
	reg := NewRegistry()
	Provide(reg, func(ctx context.Context, _ none) (User, error) {
		<-ctx.Done()
		return User{}, ctx.Err()
	})

	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer cancel()
	var p Perms
	start := time.Now()
	err := Run(ctx, reg, Out(&p, func(ctx context.Context, in struct{ U User }) (Perms, error) { return nil, nil }))
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("err = %v, want DeadlineExceeded", err)
	}
	if d := time.Since(start); d > 200*time.Millisecond {
		t.Errorf("Run took %v after cancellation", d)
	}
}

func TestProvideAfterFreezePanics(t *testing.T) {
	reg := NewRegistry()
	if err := reg.Validate(); err != nil {
		t.Fatal(err)
	}
	defer func() {
		if recover() == nil {
			t.Error("Provide after Validate did not panic")
		}
	}()
	Provide(reg, func(ctx context.Context, _ none) (User, error) { return User{}, nil })
}

// ---------- Benchmarks ----------

type (
	b0  int
	b1  int
	b2  int
	b3  int
	b4  int
	b5  int
	b6  int
	b7  int
	b8  int
	b9  int
	b10 int
)

// A graph of ~20 trivial nodes: ten leaves, then a layer combining pairs
// and a top node, with ten outputs.
func benchRegistry() *Registry {
	reg := NewRegistry()
	Provide(reg, func(context.Context, none) (b0, error) { return 1, nil })
	Provide(reg, func(context.Context, none) (b1, error) { return 1, nil })
	Provide(reg, func(context.Context, none) (b2, error) { return 1, nil })
	Provide(reg, func(context.Context, none) (b3, error) { return 1, nil })
	Provide(reg, func(context.Context, none) (b4, error) { return 1, nil })
	Provide(reg, func(ctx context.Context, in struct {
		A b0
		B b1
	}) (b5, error) {
		return b5(in.A) + b5(in.B), nil
	})
	Provide(reg, func(ctx context.Context, in struct {
		A b2
		B b3
	}) (b6, error) {
		return b6(in.A) + b6(in.B), nil
	})
	Provide(reg, func(ctx context.Context, in struct {
		A b4
		B b5
	}) (b7, error) {
		return b7(in.A) + b7(in.B), nil
	})
	Provide(reg, func(ctx context.Context, in struct {
		A b6
		B b7
	}) (b8, error) {
		return b8(in.A) + b8(in.B), nil
	})
	Provide(reg, func(ctx context.Context, in struct {
		A b8
		B Lazy[b0]
	}) (b9, error) {
		return b9(in.A), nil
	})
	Provide(reg, func(ctx context.Context, in struct{ A b9 }) (b10, error) { return b10(in.A), nil })
	return reg
}

func BenchmarkRun(b *testing.B) {
	reg := benchRegistry()
	ctx := context.Background()
	b.ReportAllocs()
	for b.Loop() {
		var o struct {
			A b0
			B b1
			C b2
			D b3
			E b4
			F b5
			G b6
			H b7
			I b8
			J b10
		}
		err := Run(ctx, reg, Seed(Session("s")),
			Into(&o.A), Into(&o.B), Into(&o.C), Into(&o.D), Into(&o.E),
			Into(&o.F), Into(&o.G), Into(&o.H), Into(&o.I), Into(&o.J))
		if err != nil {
			b.Fatal(err)
		}
	}
}

// A Lazy kept past the end of its run must not start its provider.
func TestLazyAfterRunDoesNotStart(t *testing.T) {
	type late int
	var calls atomic.Int32
	reg := NewRegistry()
	Provide(reg, func(ctx context.Context, _ none) (late, error) {
		calls.Add(1)
		return 1, nil
	})
	var kept Lazy[late]
	var n int
	mustRun(t, reg, Out(&n, func(ctx context.Context, in struct{ L Lazy[late] }) (int, error) {
		kept = in.L // escapes the node
		return 0, nil
	}))

	if _, err := kept.Get(); !errors.Is(err, context.Canceled) {
		t.Errorf("Get after Run: err = %v, want context.Canceled", err)
	}
	time.Sleep(20 * time.Millisecond) // give a stray goroutine time to call it
	if c := calls.Load(); c != 0 {
		t.Errorf("provider called %d times after Run returned, want 0", c)
	}
}

func TestLazyOutsideRun(t *testing.T) {
	if _, err := (Lazy[Flags]{}).Get(); !errors.Is(err, ErrNotBound) {
		t.Errorf("zero Lazy: err = %v, want ErrNotBound", err)
	}

	l, fetched := NewLazy(Flags{"beta": true}, nil)
	if fetched() {
		t.Error("fetched before Get")
	}
	copied := l // a provider receives its input struct by value
	if v, err := copied.Get(); !v["beta"] || err != nil {
		t.Errorf("NewLazy value: got %v, %v", v, err)
	}
	if !fetched() {
		t.Error("Get on a copy wasn't recorded")
	}

	boom := errors.New("boom")
	l, _ = NewLazy(Flags(nil), boom)
	if _, err := l.Get(); err != boom {
		t.Errorf("NewLazy error: got %v, want boom", err)
	}
}

// A provider called directly with NewLazy and NewTry inputs, the way a unit
// test calls one.
func TestProviderCalledDirectly(t *testing.T) {
	type in struct {
		U     User
		Flags Lazy[Flags]
		Perms Try[Perms]
	}
	greet := func(_ context.Context, in in) (string, error) {
		s := "hi " + in.U.Name
		if perms, err := in.Perms.Get(); err == nil && len(perms) > 0 {
			s += " (" + perms[0] + ")"
		}
		if in.U.Name == "anon" {
			return s, nil // anonymous users get no flags
		}
		f, err := in.Flags.Get()
		if err != nil {
			return "", err
		}
		if f["beta"] {
			s += " [beta]"
		}
		return s, nil
	}

	flags, fetched := NewLazy(Flags{"beta": true}, nil)
	got, err := greet(context.Background(), in{U: User{"ada"}, Flags: flags, Perms: NewTry(Perms{"admin"}, nil)})
	if got != "hi ada (admin) [beta]" || err != nil || !fetched() {
		t.Errorf("ada: %q, %v, fetched %v", got, err, fetched())
	}

	flags, fetched = NewLazy(Flags{"beta": true}, nil)
	got, _ = greet(context.Background(), in{U: User{"anon"}, Flags: flags, Perms: NewTry(Perms(nil), errors.New("down"))})
	if got != "hi anon" || fetched() {
		t.Errorf("anon: %q, fetched %v; want no perms and no flags fetched", got, fetched())
	}
}

type (
	chainA int
	chainB int
	chainC int
	chainD int
)

// A chain A → B → C → D with one output, the case where a run needs no
// goroutine besides the caller's.
func BenchmarkRunChain(b *testing.B) {
	reg := NewRegistry()
	Provide(reg, func(context.Context, none) (chainA, error) { return 1, nil })
	Provide(reg, func(_ context.Context, in struct{ A chainA }) (chainB, error) { return chainB(in.A) + 1, nil })
	Provide(reg, func(_ context.Context, in struct{ B chainB }) (chainC, error) { return chainC(in.B) + 1, nil })
	Provide(reg, func(_ context.Context, in struct{ C chainC }) (chainD, error) { return chainD(in.C) + 1, nil })
	ctx := context.Background()
	b.ReportAllocs()
	for b.Loop() {
		var d chainD
		if err := Run(ctx, reg, Into(&d)); err != nil {
			b.Fatal(err)
		}
	}
}

// A node fails as soon as a plain input does, and once that has failed every
// output, the inputs still running are cancelled.
func TestPlainFailureFailsFast(t *testing.T) {
	type (
		Bad  int
		Slow int
		Sum  int
		Top  int
	)
	boom := errors.New("boom")
	started := make(chan struct{})
	var slowErr error
	reg := NewRegistry()
	Provide(reg, func(ctx context.Context, _ struct{}) (Slow, error) {
		close(started)
		select {
		case <-ctx.Done():
			slowErr = ctx.Err()
			return 0, slowErr
		case <-time.After(10 * time.Second):
			return 1, nil
		}
	})
	Provide(reg, func(ctx context.Context, _ struct{}) (Bad, error) {
		<-started
		return 0, boom
	})
	Provide(reg, func(ctx context.Context, in struct {
		S Slow
		B Bad
	}) (Sum, error) {
		t.Error("Sum was called despite a failed input")
		return 0, nil
	})
	Provide(reg, func(ctx context.Context, in struct {
		Sum Sum
		S   Slow
	}) (Top, error) {
		t.Error("Top was called despite a failed input")
		return 0, nil
	})

	var top Top
	err := Run(context.Background(), reg, Into(&top))
	if !errors.Is(err, boom) {
		t.Errorf("err = %v, want %v", err, boom)
	}
	if !errors.Is(slowErr, context.Canceled) {
		t.Errorf("Slow ended with %v, want context.Canceled", slowErr)
	}
}

// One output failing fast doesn't cancel an input that another output needs.
func TestFailFastKeepsOtherOutputs(t *testing.T) {
	type (
		Bad  int
		Slow int
		Sum  int
	)
	boom := errors.New("boom")
	sumFailed := make(chan struct{})
	reg := NewRegistry()
	Provide(reg, func(ctx context.Context, _ struct{}) (Bad, error) { return 0, boom })
	Provide(reg, func(ctx context.Context, _ struct{}) (Slow, error) {
		select {
		case <-sumFailed:
			return 7, ctx.Err()
		case <-time.After(10 * time.Second):
			return 0, errors.New("Sum waited for Slow")
		}
	})
	Provide(reg, func(ctx context.Context, in struct {
		B Bad
		S Slow
	}) (Sum, error) {
		return 0, nil
	})

	var (
		slow Slow
		seen bool
	)
	err := Run(context.Background(), reg,
		Into(&slow),
		Out(&seen, func(ctx context.Context, in struct{ S Try[Sum] }) (bool, error) {
			close(sumFailed)
			_, err := in.S.Get()
			return errors.Is(err, boom), nil
		}),
	)
	if err != nil || slow != 7 || !seen {
		t.Errorf("err = %v, slow = %d, seen = %v; want nil, 7, true", err, slow, seen)
	}
}
