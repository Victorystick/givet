# givet

[![Go Reference](https://pkg.go.dev/badge/github.com/victorystick/givet.svg)](https://pkg.go.dev/github.com/victorystick/givet)

*Givet* is Swedish for "given" or "of course": your dependencies are simply given.

A per-request, typed dependency-injection graph for Go. givet needs Go 1.24
or later and has no dependencies. Until v1.0, minor releases may change the
API; each release's notes list what changed.

```sh
go get github.com/victorystick/givet
```

A registry of **providers**, built once at startup, describes how to produce
values. Each value is identified only by its Go type. Every request then calls
`Run` with **seeds** (values the request supplies) and **outputs** (where to
write the results). Each needed node is evaluated at most once per run, and
starts as soon as its inputs are ready. Nodes that are ready at the same time
run concurrently.

```go
reg := givet.NewRegistry()

// Supplied by every request with givet.Seed.
givet.DeclareSeed[SessionID](reg)

givet.Provide(reg, func(ctx context.Context, in struct{ S SessionID }) (User, error) {
    return loadUser(ctx, in.S)
})

// No inputs: starts immediately, in parallel with User.
givet.Provide(reg, func(ctx context.Context, _ struct{}) (profileResp, error) {
    return fetchProfile(ctx)
})

givet.Provide(reg, func(ctx context.Context, in struct {
    U     User
    P     profileResp
    Flags givet.Lazy[Flags] // fetched only if Get is called
}) (Greeting, error) {
    ...
})

// Per request:
var resp struct {
    User     User
    Greeting Greeting
}
err := givet.Run(r.Context(), reg,
    givet.Seed(SessionID(id)),
    givet.Into(&resp.User),
    givet.Into(&resp.Greeting),
)
```

See `example_test.go` for a complete HTTP handler, and
[`examples/petclinic`](examples/petclinic) for givet behind an
[ogen](https://github.com/ogen-go/ogen)-generated OpenAPI server.

## Design

- **Types are keys.** Use distinct named types for distinct values
  (`type ActiveUsers []User`). Unexported types work and act as package-private
  nodes: only the defining package can provide or depend on them.
- **Struct inputs, not a service locator.** A provider declares its
  dependencies as the fields of its input struct, so they are visible in its
  signature. A provider is a plain function and can be tested by calling it
  with values. The alternative, a `Use[T]()` call inside the body, hides
  dependencies and makes static checks impossible.
  - `Provide[In, R]` takes a typed function, so its shape is checked at compile
    time. Reflection is used only to read `In`'s fields once at registration
    and to fill `In` per call.
  - Use `struct{}` for a node with no inputs.
- **Two wrappers.** An input field is one of:

  | Field     | Starts               | If it fails                 |
  |-----------|----------------------|-----------------------------|
  | `T`       | right away           | the node fails, uncalled    |
  | `Try[T]`  | right away           | the node gets the error     |
  | `Lazy[T]` | when `Get` is called | the node gets the error     |

  `Lazy[T]` makes a dependency conditional: it's fetched only if the node
  calls `Get`. `Try[T]` makes it optional without giving up overlap: the
  node is called once it has finished, and `Get` returns its value or error
  without blocking. `NewTry` and `NewLazy` build them for unit tests; see
  [Testing](#testing).
- **Scheduling.** `Run` follows the non-lazy edges back from the outputs and
  starts every needed node right away. Each node waits on its own inputs, so
  independent work overlaps automatically. To overlap an extra piece of I/O,
  make it its own node.
- **Failure is partial.** If a plain input fails, the node isn't called and
  fails right away, without waiting for its other inputs. Its error is a
  `*DepError` that wraps the cause, so `errors.Is` and `errors.As` work
  through chains; if several inputs fail, it reports the first to do so.
  `Run` returns `errors.Join` of a `*OutputError` per failed output; outputs
  that succeeded keep their values. Panics are recovered into a
  `*PanicError`, whose message is one line and whose `Stack` field holds the
  stack trace.
- **Labels.** `Label(name, Into(&dst))` names an output. A failed output's
  `*OutputError` carries its `Label`, so a caller with a name per output,
  such as the fields a client asked for, can tell which one failed without
  keeping a map from targets to names. Labels must be unique within a run.
  They appear in error messages but aren't given to Instruments, since a
  label may be request data.
- **Seeds.** `DeclareSeed[T]` marks T as a value every request supplies with
  `Seed` (a session, headers) instead of a provider. A run needs a seed only
  if one of its outputs depends on it, so a test can run part of the graph
  without supplying every declared seed. Any type can also be seeded ad hoc
  for the `Out` nodes of a single run.
- **Validation.** `Validate` freezes the registry, checks that every provider
  input has a provider or a declared seed, and rejects cycles, counting lazy
  edges, since forcing a lazy input inside a cycle would deadlock. Each `Run`
  first checks that the seeds it needs were supplied, for conflicting seeds,
  and for overlapping output targets, before starting anything.
- **Instruments.** `Instrumented` adds tracing, metrics or profiling labels
  to every node of a run. See [Observability](#observability).
- **Writes.** A write is a provider that returns a receipt. See
  [Writes](#writes) for ordering it within a run, and for when to run
  the graph twice instead.
- **Context.** Nodes receive the run's context, not the context of whoever
  first needed them. After the outputs finish, `Run` cancels that context and
  waits for any node still running, so nothing outlives `Run` as long as nodes
  respect `ctx`. Output targets must not be read until `Run` returns.

## Testing

givet has no testing API of its own; ordinary Go patterns cover it.

- **One provider:** call it. A provider is a plain function, so build its
  input struct from values. `givet.NewTry(v, err)` makes a `Try` input, and
  `givet.NewLazy(v, err)` makes a `Lazy` input plus a function that reports
  whether the provider called `Get`, to check that it fetches only when it
  should:

  ```go
  cached, fetched := givet.NewLazy(CachedAppointments(stale), nil)
  got, err := appointments(ctx, appointmentsIn{
      Live:   givet.NewTry(LiveAppointments(nil), errors.New("down")),
      Cached: cached,
  })
  if !fetched() {
      t.Error("didn't fall back to the cache")
  }
  ```

  To test a provider this way, give it a name rather than defining it
  inline in `Provide`.
- **A whole run against fakes:** have the function that builds the registry
  take its external dependencies (clients, stores) as interfaces, and pass
  fakes in tests:

  ```go
  type Backends interface {
      Pet(ctx context.Context, id PetID) (Pet, error)
      // ...
  }

  func NewRegistry(b Backends) *givet.Registry {
      reg := givet.NewRegistry()
      givet.Provide(reg, func(ctx context.Context, in struct{ ID PetID }) (Pet, error) {
          return b.Pet(ctx, in.ID)
      })
      // ...
      return reg
  }
  ```

  A fake can also fail on demand, to test how the graph handles a failing
  service. Building a registry is cheap, so build one per test.
- **Part of the graph:** ask `Run` for only the outputs under test. A run
  needs only the seeds those outputs depend on.

[`examples/petclinic`](examples/petclinic) does both: `providers_test.go`
calls its providers directly, and `server_test.go` tests the whole API
through the generated HTTP client.

## Writes

A write is a provider like any other. Have it return a receipt, such as
`PetAdded`, and ask for that as an output. Running each node at most once
per run suits a write, and a write that no output needs never runs. Some
of givet's defaults suit reads better, though:

- **Inputs start together.** A node's plain inputs all start at once, so a
  write that one of them performs may happen even if another fails. Whatever
  must succeed before a write belongs among the write's own plain inputs,
  and a write that only one branch needs belongs behind a `Lazy`.
- **A failure can cancel a write.** Once the outputs are done, `Run` cancels
  the context, including for a write still running beside an input that
  failed: a node fails as soon as one of its plain inputs does. A write that
  must finish once started can use `context.WithoutCancel(ctx)` with a
  timeout of its own; `Run` still waits for it.

**Ordering within a run.** A read that must see a write can take the
write's receipt as an input, only to wait for it:

```go
givet.Provide(reg, func(ctx context.Context, in struct {
    Owner Owner
    Added PetAdded // not read: orders this after the write
}) (PetsAfterAdd, error) {
    return loadPets(ctx, in.Owner.ID)
})
```

The graph then records the order. If the write fails, the read is skipped;
take `Try[PetAdded]` to read regardless. The read needs a type of its own,
`PetsAfterAdd` rather than `OwnerPets`: a type is computed at most once per
run, and the write may have loaded `OwnerPets` itself, to check a limit.

**When to run twice.** In a run, each type names one value, and the graph
has no cycles. A second run is for what doesn't fit that:

1. **The same types before and after a write**, such as a `POST` that
   returns the resource the way its `GET` does. An "after" twin for every
   type the response needs doesn't scale; running the read graph again
   after the write does:

   ```go
   err := givet.Run(ctx, reg, givet.Seed(OwnerID(id)), givet.Seed(NewPet(name)),
       givet.Into(&added))
   ...
   err = givet.Run(ctx, reg, givet.Seed(OwnerID(id)), givet.Into(&profile))
   ```

   The second run fetches everything again, including what the write
   didn't change. That costs a few fetches, and it always sees the write.
2. **Something outside the graph in between**, such as committing a
   transaction before sending notifications, or sending the response
   before follow-up work. `Run` waits for all of its nodes, so work after
   the response needs a run of its own, with a context that outlives the
   request: `context.WithoutCancel(ctx)` and a timeout.
3. **Loops.** Paging through results or polling until something is ready
   takes one run per step. Declare the cursor as a seed, and seed each run
   with the cursor the previous one returned.
4. **Outputs that depend on data.** `Lazy` covers a branch within a run,
   but if which outputs to ask for depends on an earlier result, compute
   that first and choose the next run's outputs from it.

A value passes from one run to the next as a seed, so its type must be
declared with `DeclareSeed`. A provided type can't be seeded: the next run
computes it again.

## Deadlines and timeouts

givet has no timeout options of its own. Every node receives a
`context.Context`, and the standard library already covers this.
`context.WithTimeout(ctx, d)` is just `WithDeadline(ctx, time.Now().Add(d))`,
and a child context can only shorten its parent's deadline, never extend it.
The question is what a limit is measured from.

**Prefer one deadline per request.** Your latency target is for the whole
request, so set its deadline once, where the request comes in, on the
context passed to `Run`. Every node gets it, and HTTP and gRPC clients pass
it on to the services they call. Per-node timeouts add up along a chain: if
A → B → C each have 100 ms, the chain can take 300 ms. One deadline gives the
chain 100 ms in total.

**Leave time to answer.** If `Run`'s deadline is the server's hard deadline,
every node fails at the same moment, and there's no time left to send a
partial response. Set it a little earlier, so that the nodes that missed it
fail, their dependents fall back, and the response still goes out:

```go
ctx, cancel := context.WithTimeout(r.Context(), 250*time.Millisecond) // the server allows 300
defer cancel()
err := givet.Run(ctx, reg, ...)
```

**Give up on optional work earlier, by a deadline relative to the start.**
To say "recommendations must be ready 150 ms into the request, or the page
goes without them", seed the request's start time and derive the node's
deadline from it:

```go
type RequestStart time.Time
givet.DeclareSeed[RequestStart](reg)

givet.Provide(reg, func(ctx context.Context, in struct {
    Start RequestStart
    User  User
}) (Recommendations, error) {
    ctx, cancel := context.WithDeadline(ctx, time.Time(in.Start).Add(150*time.Millisecond))
    defer cancel()
    return fetchRecommendations(ctx, in.User)
})

// Per request:
givet.Run(ctx, reg, givet.Seed(RequestStart(time.Now())), ...)
```

A plain `context.WithTimeout` inside the node would say something else: its
clock starts when the node is called, which is only after its inputs have
finished, and that can be late in the request. The deadline above holds no
matter when the node starts.

**Degrade instead of failing.** Have dependents take an optional node as
`Try[T]` (or `Lazy[T]`), and handle its error. `errors.Is(err,
context.DeadlineExceeded)` works through givet's `*DepError` wrapping.

**Timeouts still have their place:**

- **Nodes without inputs.** They start when `Run` does, so a timeout and a
  deadline relative to the start are the same thing.
- **Retries.** Each attempt gets its own timeout, within the request's
  deadline, so one stuck attempt doesn't use up the whole budget.
- **A dependency's own latency.** "This service answers in 20 ms at p99, so
  give up after 80 ms and fall back" is about the dependency, not the
  request.

Things to keep in mind:

- A node that missed its deadline fails for the rest of the run. Each node
  runs at most once per run, so every dependent sees the same error.
- `Lazy.Get` takes no context. It waits until its node finishes or the run
  ends, so to bound that wait, give the node itself a deadline.
- None of this works unless the provider respects `ctx`: it must pass it to
  its I/O calls and return when it's done.

`Example_deadlines` in [`example_deadline_test.go`](example_deadline_test.go)
shows a request deadline, a deadline relative to the start, and a `Try`
fallback together.

## Observability

An instrumented HTTP or database client already records a span per call,
and those spans land under the request's span, since every node gets the
run's context. What only givet knows is which node made each call, how
long a node waited for its inputs, and which nodes never ran because an
input failed. An **Instrument** reports that:

```go
type Instrument interface {
    StartNode(ctx context.Context, n Node) (context.Context, func(Result))
}

err := givet.Run(ctx, reg,
    givet.Instrumented(otelgivet.New(), givet.ProfileLabels()),
    givet.Seed(params),
    givet.Into(&resp),
)
```

`StartNode` is called on the goroutine that runs the node, once its inputs
are ready, and the context it returns is the one the provider gets. That's how a
node's span, and so its client spans, end up nested under it. The function
it returns gets the node's `Result`: its error, whether it was skipped, and
how long it waited and ran. Every node gets exactly one of each, skipped
nodes included. An Instrument can't change a node's result. Instruments
are applied in order, each building on the context of the one before.
`Into` outputs only copy a value, so they aren't instrumented.

Two instruments come with givet:

- **[`otelgivet`](otelgivet)**, a separate module so that givet itself has
  no dependencies, records an OpenTelemetry span per node, as a child of
  the span in `Run`'s context, and the histograms `givet.node.duration` and
  `givet.node.wait.duration` with the node's name and outcome as
  attributes. A skipped node gets a zero-length span with an error status.
  It needs Go 1.26, as current OpenTelemetry releases do. Install it with
  `go get github.com/victorystick/givet/otelgivet`. It has releases of its
  own, tagged `otelgivet/vX.Y.Z`, and depends on a released givet.
- **`givet.ProfileLabels()`** sets the pprof label `givet.node` while a
  provider runs. Every node runs on the same few givet functions, so a CPU
  profile can't otherwise tell them apart; with the label, `go tool pprof
  -tagfocus givet.node=petclinic.Pet` can. Put it after a tracing
  Instrument, so its context carries the span.

Node names are Go type names, never request data, so they're safe to use as
metric attributes. [`examples/petclinic`](examples/petclinic) wires both
into an ogen server, whose server span becomes each run's parent.

## Graphs

`reg.Graph()` returns the registry as plain data: its nodes (provided
types, declared seeds, and missing dependencies) and its edges, each
marked plain, `Try` or `Lazy`. `Subgraph(types...)` keeps only what the
given types need, for showing what one endpoint depends on. `Mermaid()`
renders a graph as a Mermaid flowchart, which GitHub and many documentation
tools display as a diagram:

```go
g := reg.Graph().Subgraph(reflect.TypeFor[api.GetPetProfileRes]())
fmt.Println(g.Mermaid())
```

Other formats, such as DOT, can be written from the `Nodes` and `Edges`
fields. [`examples/petclinic`](examples/petclinic) puts its graph in its
README, with a test that fails when the diagram is out of date.

## Performance

`BenchmarkRun` (about 20 trivial nodes, 10 outputs) takes 25–35 µs and 147
allocations per run on small cloud machines, which is roughly 1–2 µs per
node. That is negligible next to real I/O. A node doesn't get a goroutine
until it is ready, and then runs on the goroutine that finished its last
input if that one is free, so a chain costs no goroutines:
`BenchmarkRunChain` (four nodes in a row) takes about 3 µs. Run
`go test -bench . -benchmem` to measure it on your own hardware.

## Prior art

- **Dagger Producers** (Java): asynchronous DI for one graph per request.
  This is the closest match.
- **uber-go/fx and dig**: reflection-based DI with `fx.In` parameter structs,
  but aimed at the application's lifetime and with an untyped
  `Provide(...interface{})`.
- **google/wire**: compile-time DI via code generation.
- **Haxl** (Haskell) and **DataLoader** (JS): deduplicate and batch data
  fetches per request.
- **GraphQL** solves a different problem: it lets clients choose the shape of
  the response. givet is how a server computes a response whose shape it
  knows. The execution models differ, though. GraphQL resolves a tree that
  follows the response: a field's resolver runs once its parent's value is
  known, and two resolvers that need the same value fetch it twice unless
  they share a DataLoader. givet resolves a graph keyed by type: each value
  is computed once per run, and starts as soon as its own inputs are ready,
  wherever it appears in the response. Reach for GraphQL when many clients
  need different slices of the same data; reach for givet when your
  endpoints are fixed and each fans out to several services.

## Open questions

- **Methods instead of functions.** Go 1.27 allows methods with type
  parameters, so `reg.Provide(f)` could replace `givet.Provide(reg, f)`.
  givet keeps the functions to support Go versions before 1.27.
- **Reflection vs. per-type setters.** Filling inputs with `reflect.Value.Set`
  requires exported field names. A per-type setter written by `Provide[R]`
  (`*(*R)(ptr) = v.(R)` at the field's offset via `unsafe`) would allow
  unexported fields and avoid reflection per call. It isn't done yet; benchmark
  it first.
- **No batching.** Keys are types only, so DataLoader-style batching (by ID) is
  out of scope. For a list whose items need data from other services, use one
  node per data source that fetches for every item at once, as
  `GET /clinics/{id}/schedule` in [`examples/petclinic`](examples/petclinic)
  does.
- **Lazy cycles.** These are rejected outright. A lazy edge that's provably
  never forced inside the cycle would be safe, but isn't distinguishable
  statically.

## License

[MIT](LICENSE)
