// Package petclinic serves an ogen-generated API whose handlers are thin
// wrappers around a givet graph.
package petclinic

//go:generate go tool ogen --target api --package api --clean openapi.yaml
//go:generate go run ./internal/genpolicies
//go:generate go test -run ^TestREADMEGraph$ -update .
