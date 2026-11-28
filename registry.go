// Package givet evaluates a graph of typed nodes once per request.
//
// Each node is identified only by its Go type. A node is registered with
// Provide, and declares its inputs as the fields of a struct:
//
//	type permsIn struct {
//		User    User
//		Session Session
//		Flags   givet.Lazy[Flags] // fetched only if Get is called
//		Avatar  givet.Try[Avatar] // fetched eagerly; a failure doesn't fail Perms
//	}
//
//	givet.Provide(reg, func(ctx context.Context, in permsIn) (Perms, error) { ... })
//
// Run evaluates the nodes needed by a set of outputs, each at most once and
// each in its own goroutine, starting every node as soon as its inputs are
// ready. Nodes with no inputs (In = struct{}) start immediately.
package givet

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"sort"
	"strings"
	"sync"
)

// Registry holds the providers. Build it once at startup; it becomes
// immutable after the first call to Validate or Run.
type Registry struct {
	mu        sync.Mutex
	providers map[reflect.Type]*spec
	seeds     map[reflect.Type]bool // declared with DeclareSeed
	frozen    bool

	validateOnce sync.Once
	validateErr  error
}

// NewRegistry returns an empty registry.
func NewRegistry() *Registry {
	return &Registry{providers: map[reflect.Type]*spec{}, seeds: map[reflect.Type]bool{}}
}

// Provide registers f as the provider of R. In must be a struct whose
// exported fields are the provider's dependencies, keyed by field type;
// use struct{} for a provider with no inputs. A field of type Lazy[T] is a
// lazy dependency, and a field of type Try[T] is a dependency whose failure
// the provider handles itself.
//
// Provide panics on programmer errors: a duplicate provider for R, an R
// declared as a seed, an In that is not a struct or has unexported fields,
// or registration after the registry has been frozen by Validate or Run.
func Provide[In, R any](reg *Registry, f func(context.Context, In) (R, error)) {
	t := reflect.TypeFor[R]()
	sp := buildSpec(f)
	sp.name = t.String()

	reg.mu.Lock()
	defer reg.mu.Unlock()
	if reg.frozen {
		panic(fmt.Sprintf("givet: Provide[%v] after the registry was frozen", t))
	}
	if _, dup := reg.providers[t]; dup {
		panic(fmt.Sprintf("givet: duplicate provider for %v", t))
	}
	if reg.seeds[t] {
		panic(fmt.Sprintf("givet: Provide[%v] for a declared seed", t))
	}
	reg.providers[t] = sp
}

// Replace registers f as the provider of R in place of R's existing
// provider. It's meant for tests: replace a slow or external node with a
// fake, typically on a Clone of the application's registry.
//
//	reg := app.Registry().Clone()
//	givet.Replace(reg, func(context.Context, struct{}) (Flags, error) {
//		return Flags{"beta": true}, nil
//	})
//
// f may have different inputs than the provider it replaces; Validate
// checks the result as usual.
//
// Replace panics if R has no provider, so that a test whose override no
// longer matches anything (say, after R was renamed) fails rather than
// silently testing the real provider. It also panics if R is a declared
// seed, which a run supplies with Seed instead, or if the registry has been
// frozen by Validate or Run.
func Replace[In, R any](reg *Registry, f func(context.Context, In) (R, error)) {
	t := reflect.TypeFor[R]()
	sp := buildSpec(f)
	sp.name = t.String()

	reg.mu.Lock()
	defer reg.mu.Unlock()
	if reg.frozen {
		panic(fmt.Sprintf("givet: Replace[%v] after the registry was frozen; Clone it first", t))
	}
	if reg.seeds[t] {
		panic(fmt.Sprintf("givet: Replace[%v] for a declared seed; supply it with Seed", t))
	}
	if reg.providers[t] == nil {
		panic(fmt.Sprintf("givet: Replace[%v] with no provider to replace", t))
	}
	reg.providers[t] = sp
}

// Clone returns a copy of reg that isn't frozen, even if reg is, so a test
// can Provide, Replace or DeclareSeed on it without affecting reg or other
// tests. The copy shares the provider functions with reg.
func (reg *Registry) Clone() *Registry {
	reg.mu.Lock()
	defer reg.mu.Unlock()
	c := NewRegistry()
	for t, sp := range reg.providers {
		c.providers[t] = sp
	}
	for t := range reg.seeds {
		c.seeds[t] = true
	}
	return c
}

// DeclareSeed declares that T is supplied per run with Seed rather than by
// a provider, such as a session or request headers. Validate then accepts
// providers that depend on T. A run needs a Seed for T only if one of its
// outputs depends on T, so a test can run part of the graph without
// supplying every declared seed.
//
// DeclareSeed panics if T is already declared or provided, or if the
// registry has been frozen by Validate or Run.
func DeclareSeed[T any](reg *Registry) {
	t := reflect.TypeFor[T]()

	reg.mu.Lock()
	defer reg.mu.Unlock()
	if reg.frozen {
		panic(fmt.Sprintf("givet: DeclareSeed[%v] after the registry was frozen", t))
	}
	if reg.seeds[t] {
		panic(fmt.Sprintf("givet: duplicate seed declaration for %v", t))
	}
	if reg.providers[t] != nil {
		panic(fmt.Sprintf("givet: DeclareSeed[%v] for a provided type", t))
	}
	reg.seeds[t] = true
}

// Validate freezes the registry and checks that every dependency of every
// provider, lazy or not, has a provider or is declared with DeclareSeed. It
// also rejects dependency cycles, counting lazy edges. It is called
// automatically by the first Run; calling it at startup surfaces problems
// before the first request.
func (reg *Registry) Validate() error {
	reg.validateOnce.Do(func() {
		reg.mu.Lock()
		reg.frozen = true
		reg.mu.Unlock()
		if err := reg.checkMissing(); err != nil {
			reg.validateErr = err
			return
		}
		reg.validateErr = reg.checkCycles()
	})
	return reg.validateErr
}

func (reg *Registry) checkMissing() error {
	var errs []error
	for _, t := range reg.sortedTypes() {
		sp := reg.providers[t]
		for _, d := range sp.deps {
			if reg.providers[d.typ] == nil && !reg.seeds[d.typ] {
				errs = append(errs, fmt.Errorf("%w for %v (needed by %s)", ErrNoProvider, d.typ, sp.name))
			}
		}
	}
	return errors.Join(errs...)
}

// sortedTypes returns the provided types in a stable order, so that
// reported errors are deterministic.
func (reg *Registry) sortedTypes() []reflect.Type {
	types := make([]reflect.Type, 0, len(reg.providers))
	for t := range reg.providers {
		types = append(types, t)
	}
	sort.Slice(types, func(i, j int) bool { return types[i].String() < types[j].String() })
	return types
}

func (reg *Registry) checkCycles() error {
	const (
		unvisited = iota
		visiting
		done
	)
	state := map[reflect.Type]int{}
	var stack []reflect.Type

	var visit func(t reflect.Type) error
	visit = func(t reflect.Type) error {
		state[t] = visiting
		stack = append(stack, t)
		for _, d := range reg.providers[t].deps {
			if reg.providers[d.typ] == nil {
				continue // a declared seed
			}
			switch state[d.typ] {
			case visiting:
				return &CycleError{Path: cyclePath(stack, d.typ)}
			case unvisited:
				if err := visit(d.typ); err != nil {
					return err
				}
			}
		}
		stack = stack[:len(stack)-1]
		state[t] = done
		return nil
	}

	for _, t := range reg.sortedTypes() {
		if state[t] == unvisited {
			if err := visit(t); err != nil {
				return err
			}
		}
	}
	return nil
}

func cyclePath(stack []reflect.Type, back reflect.Type) []reflect.Type {
	for i, t := range stack {
		if t == back {
			path := append([]reflect.Type{}, stack[i:]...)
			return append(path, back)
		}
	}
	return []reflect.Type{back}
}

// ---------- Specs: a callable node with typed dependencies ----------

type depKind int

const (
	plainDep depKind = iota // a T field: started eagerly, its failure fails the node
	lazyDep                 // a Lazy[T] field: started by Get
	tryDep                  // a Try[T] field: started eagerly, its failure is passed in
)

type dep struct {
	typ   reflect.Type // the dependency's key
	field int          // index of the field in In
	kind  depKind
	bind  func(*run) reflect.Value   // lazyDep only: builds a bound Lazy[T]
	fill  func(*entry) reflect.Value // tryDep only: builds a Try[T] from the result
}

type spec struct {
	name     string
	typ      reflect.Type // the type the node produces
	output   bool         // an Out output
	plumbing bool         // an Into output: no work of its own, not instrumented
	deps     []dep
	// call builds In from the resolved dependencies and invokes the user
	// function. args[i] is the finished entry for deps[i], nil for lazy deps.
	call func(ctx context.Context, r *run, args []*entry) (any, error)
}

func buildSpec[In, R any](f func(context.Context, In) (R, error)) *spec {
	inT := reflect.TypeFor[In]()
	if inT.Kind() != reflect.Struct {
		panic(fmt.Sprintf("givet: input type %v must be a struct (use struct{} for no inputs)", inT))
	}

	deps := make([]dep, 0, inT.NumField())
	for i := 0; i < inT.NumField(); i++ {
		sf := inT.Field(i)
		if !sf.IsExported() {
			panic(fmt.Sprintf("givet: field %v.%s must be exported (its type may be unexported)", inT, sf.Name))
		}
		d := dep{typ: sf.Type, field: i}
		switch {
		case sf.Type.Implements(lazyIface):
			proto := reflect.Zero(sf.Type).Interface().(lazyField)
			d.typ = proto.lazyElem()
			d.kind = lazyDep
			d.bind = proto.bind
		case sf.Type.Implements(tryIface):
			proto := reflect.Zero(sf.Type).Interface().(tryField)
			d.typ = proto.tryElem()
			d.kind = tryDep
			d.fill = proto.fill
		}
		deps = append(deps, d)
	}

	call := func(ctx context.Context, r *run, args []*entry) (any, error) {
		var in In
		v := reflect.ValueOf(&in).Elem()
		for i, d := range deps {
			switch d.kind {
			case plainDep:
				v.Field(d.field).Set(valueOf(args[i].val, d.typ))
			case lazyDep:
				v.Field(d.field).Set(d.bind(r))
			case tryDep:
				v.Field(d.field).Set(d.fill(args[i]))
			}
		}
		out, err := f(ctx, in)
		if err != nil {
			return nil, err
		}
		return out, nil
	}
	return &spec{typ: reflect.TypeFor[R](), deps: deps, call: call}
}

// valueOf converts a stored value to a reflect.Value assignable to t. A nil
// any (a nil interface value) becomes t's zero value.
func valueOf(v any, t reflect.Type) reflect.Value {
	if v == nil {
		return reflect.Zero(t)
	}
	return reflect.ValueOf(v)
}

func typeList(ts []reflect.Type) string {
	s := make([]string, len(ts))
	for i, t := range ts {
		s[i] = t.String()
	}
	return strings.Join(s, " -> ")
}
