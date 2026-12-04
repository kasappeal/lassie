# Contributing to Lassie

## Development setup

Lassie uses Go; the required version is in `go.mod`. No other toolchain dependencies:

```bash
go test ./...
```

Keep changes small and limited to the current task. Run the relevant tests and explain important design decisions as part of the review.

## Architecture

- `cmd/lassie` is the executable and composition root.
- `internal/domain` contains core entities and lifecycle rules. It must not depend on adapters or external libraries.
- `internal/app` contains use cases, scheduling, and ports.
- `internal/adapters` contains inbound and outbound infrastructure implementations.
- Dependencies point inward: adapters depend on the application/domain, not the reverse.
- Organize adapters by capability. Persistence lives in `adapters/persistence/sqlite`, global configuration in `adapters/config`, and workflows in `adapters/workflow`.
- Translate external formats into domain types at adapter boundaries. YAML file types belong in their YAML adapters, not in the domain.
- REST handlers and webserver code belong in `internal/adapters/httpapi`; business behavior belongs in `internal/app`.

## Go conventions

- Run `gofmt` on changed Go files.
- Prefer the standard library and keep third-party dependencies minimal and justified.
- Organize files for readability: supporting types, the main type, methods belonging to that type, then package-level functions. Group related declarations differently when that is clearer.
- Declaration order does not affect Go compilation. Public entry points may appear before internal helpers so package capabilities are easy to discover.
- Methods are associated with a receiver type, not stored inside a struct. Receiver types and their methods must be in the same package, but may be in different files.
- Use value receivers for methods that only read a small value. Use pointer receivers when the method mutates the value or when consistency requires it.
- Name files after their main concept, using snake_case when needed. For example, `TaskRun` lives in `task_run.go`.
- Wrap errors with context using `%w` when callers may need to inspect the underlying error.

## Tests and verification

- Keep unit tests beside the code in `_test.go` files. Go excludes them from normal application builds.
- Use table-driven tests for multiple cases of the same behavior.
- Use `t.TempDir()` for temporary files and `testdata` for checked-in fixtures when needed.
- Split tests by external dependencies: unit tests are the default and must run without external tools; tests that need real external software (git, and later Herdr) carry the `//go:build integration` tag and run with `go test -tags integration ./...`.
- Mock external tools through a small interface seam owned by the adapter, with hand-written fakes; avoid external mocking libraries.
- Mark shared test helpers with `t.Helper()`.
- Run these checks for completed tasks:

```bash
go test ./...
go vet ./...
```

`go vet` performs useful checks but is not a complete linter. A separate linting setup may be added deliberately.
