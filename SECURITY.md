# Security

## Reporting a vulnerability

Report vulnerabilities privately, with **Report a vulnerability** on the
repository's [Security tab](https://github.com/victorystick/givet/security),
rather than in a public issue. Include the version or commit and a way to
reproduce the problem if you can.

givet is maintained on a best-effort basis by one person, so there is no
guaranteed response time. Fixed vulnerabilities are announced in a GitHub
security advisory.

## Supported versions

Until v1.0, only the latest release gets fixes. A fix ships as a new
release; it isn't backported.

## Dependencies

- **givet** itself depends only on the Go standard library.
- **otelgivet** depends on OpenTelemetry. When a vulnerability is found in a
  dependency, the minimum version it requires is raised to one with the fix,
  even if that requires a newer Go. Your own `go.mod` can always select a
  newer version than givet requires.
- **Examples** (`examples/`) are for illustration and aren't meant to run in
  production. Their dependencies are kept up to date, but they get no
  security support of their own.

Vulnerabilities in the Go standard library are fixed by building with an
updated Go toolchain. givet's `go` line is the oldest Go it supports, not
the version to build with.
