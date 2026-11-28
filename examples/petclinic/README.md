# Pet clinic: givet behind an ogen server

[ogen](https://github.com/ogen-go/ogen) generates a server and client from
`openapi.yaml` into `api/`. Run `go generate` after changing the spec.

ogen gives every operation its own params type and response sum type, and
givet keys nodes by type, so the two fit together like this:

- **One registry for the whole API** (`graph.go`). Each operation's params
  type is a declared seed, and each operation's response type
  (`api.GetPetProfileRes`, an interface) is a node. A run evaluates only what
  its response needs.
- **Domain types in between.** Nodes are keyed by domain types (`Pet`,
  `PetOwner`, `Appointments`), not the generated ones. When two values have
  the same shape but mean different things, they get different types:
  `PetOwner` is found through the requested pet, `Owner` by the requested ID.
- **Thin handlers** (`server.go`). Each generated `Handler` method is one
  `Run` that seeds its params and asks for its response, plus mapping
  `ErrNotFound` to the operation's 404.

`GET /pets/{id}` fetches the pet, its appointments and its insurance in
parallel, then the owner once the pet is known. Insurance is a
`givet.Try[Insurance]` input, so a failing insurer only drops the optional
`insurance` field. See `server_test.go`, which calls the API
through the generated client.

This module needs Go 1.26, because ogen v1.25 does.
