## Dev Instructions

When making changes always do the following

* Make sure there are tests addressing the changes
* Make sure that any necessary updates to the README or other documentation have been made
* Make sure all tests and linting pass

"All tests" means `make test`, which runs the unit suite **and** the integration
suite. Most of this project's tests live behind the `integration` build tag, so
`make test-unit` on its own proves very little — it reports success while leaving
the majority of the suite unexecuted. `make test` needs docker, because the
integration tests run against a throwaway PostgreSQL container on port 5433
(created and removed for you).

"Linting" means `make lint`, which runs `go vet ./...` and fails if anything is
not gofmt-clean. `make fmt` fixes formatting.

Useful while working:

| Command | What it does |
| --- | --- |
| `make test` | Unit + integration. This is the gate. |
| `make test-unit` | Unit only. Fast inner loop, not sufficient on its own. |
| `make test-integration` | Integration only, against the throwaway test DB. |
| `make coverage` | Statement coverage across both suites, plus how to see the per-function and uncovered-lines views. |
| `make lint` | `go vet` + gofmt check. |
