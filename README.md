# givet

[![Go Reference](https://pkg.go.dev/badge/github.com/victorystick/givet.svg)](https://pkg.go.dev/github.com/victorystick/givet)
[![Go Report Card](https://goreportcard.com/badge/github.com/victorystick/givet)](https://goreportcard.com/report/github.com/victorystick/givet)

*Givet* is Swedish for "given" or "of course": your dependencies are simply given.

An exploration of a per-request, typed dependency-injection graph for Go.

A registry of **providers**, built once at startup, describes how to produce
values. Each value is identified only by its Go type. Every request then calls
`Run` with **seeds** (values the request supplies) and **outputs** (where to
write the results). Each needed node is evaluated at most once per run, in its
own goroutine, and starts as soon as its inputs are ready.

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
  without blocking. `NewTry(v, err)` builds one for unit tests.
- **Scheduling.** `Run` follows the non-lazy edges back from the outputs and
  starts every needed node right away. Each node waits on its own inputs, so
  independent work overlaps automatically. To overlap an extra piece of I/O,
  make it its own node.
- **Failure is partial.** If a non-lazy input fails, the node isn't called and
  fails with a `*DepError` that wraps the cause, so `errors.Is` and `errors.As`
  work through chains. `Run` returns `errors.Join` of a `*OutputError` per
  failed output; outputs that succeeded keep their values. Panics are recovered
  into `*PanicError`.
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
- **Context.** Nodes receive the run's context, not the context of whoever
  first needed them. After the outputs finish, `Run` cancels that context and
  waits for any node still running, so nothing outlives `Run` as long as nodes
  respect `ctx`. Output targets must not be read until `Run` returns.

## Timeouts and deadlines

givet has no timeout options of its own. Every node receives a
`context.Context`, and the standard library already covers this.

- **Whole request:** give `Run` a context with a deadline, such as
  `r.Context()` from an HTTP server with timeouts configured, or one from
  `context.WithTimeout`. Every node gets it, and `Run` returns once the
  outputs have failed with `context.DeadlineExceeded`.
- **One node:** wrap the provider's own work in `context.WithTimeout`. A
  small generic helper does it once for every provider:

  ```go
  func withTimeout[In, R any](d time.Duration, f func(context.Context, In) (R, error)) func(context.Context, In) (R, error) {
      return func(ctx context.Context, in In) (R, error) {
          ctx, cancel := context.WithTimeout(ctx, d)
          defer cancel()
          return f(ctx, in)
      }
  }

  givet.Provide(reg, withTimeout(50*time.Millisecond, fetchRecommendations))
  ```

- **Degrade instead of failing:** have dependents take a slow, optional node
  as `Try[T]` (or `Lazy[T]`), and handle the error. `errors.Is(err,
  context.DeadlineExceeded)` works through givet's `*DepError` wrapping.

Things to keep in mind:

- A node's timeout covers only its own work. Its clock starts when it's
  called, after its inputs have finished. Time spent waiting on inputs is
  bounded by those inputs' own timeouts and by the request's deadline.
- A timed-out node fails for the rest of the run. Each node runs at most once
  per run, so every dependent sees the same error.
- `Lazy.Get` takes no context. It waits until its node finishes or the run
  ends, so to bound that wait, give the node itself a timeout.
- A timeout only works if the provider respects `ctx`: it must pass it to
  its I/O calls and return when it's done.

`Example_timeouts` in [`example_timeout_test.go`](example_timeout_test.go)
shows all of these together.

## Performance

`BenchmarkRun` (about 20 trivial nodes, 10 outputs) takes about 24 µs and 155
allocations per run on a 2-core Xeon, which is roughly 1 µs per node. Most of
that is a goroutine and a channel per node, not reflection. That is negligible
next to real I/O.

## Prior art

- **Dagger Producers** (Java): asynchronous DI for one graph per request.
  This is the closest match.
- **uber-go/fx and dig**: reflection-based DI with `fx.In` parameter structs,
  but aimed at the application's lifetime and with an untyped
  `Provide(...interface{})`.
- **google/wire**: compile-time DI via code generation.
- **Haxl** (Haskell) and **DataLoader** (JS): deduplicate and batch data
  fetches per request.

## Open questions

- **Reflection vs. per-type setters.** Filling inputs with `reflect.Value.Set`
  requires exported field names. A per-type setter written by `Provide[R]`
  (`*(*R)(ptr) = v.(R)` at the field's offset via `unsafe`) would allow
  unexported fields and avoid reflection per call. It isn't done yet; benchmark
  it first.
- **Goroutine per node.** Cheap nodes could run inline on the goroutine of
  whoever completed their last input.
- **No batching.** Keys are types only, so DataLoader-style batching (by ID) is
  out of scope.
- **Lazy cycles.** These are rejected outright. A lazy edge that's provably
  never forced inside the cycle would be safe, but isn't distinguishable
  statically.

## License

[MIT](LICENSE)
