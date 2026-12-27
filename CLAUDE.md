# CLAUDE.md

Instructions for coding agents in **heating-control**: a phone page, REST API and MCP tools for the radiator thermostats (Go, SQLite, MQTT, Helm chart in `charts/`).

- Package map: README, **Code layout**. Keep it current.
- The REST contract is `internal/api/openapi.yaml`: change it first, then `go generate ./...`. CI fails on stale generated code.
- The MCP contract is `api/mcp-tools.json`: regenerate with `go test ./internal/mcpserver -run TestToolsMatchSnapshot -update` and review the diff.
- Controller rules decide whether a room heats. Change them only with tests, and read the comment on thermostat behaviour in `internal/controller/controller.go` first.
- This repository is public: no internal hostnames, IP addresses, keys or other details of one deployment in code or docs.

## Verify before handing over

`go build ./...`, `go vet ./...`, `go test -race ./...` and `golangci-lint run`. Run the service locally once. Report what was verified and what was not.

## Go conventions

Read this code as production Go, even though it is a home project. Don't argue against these rules with Go proverbs; explain a trade-off only when it is concrete. Where existing code differs, new code follows the rules and the difference is flagged.

- **Domain first.** One domain package holds the types, the rules and the use cases, declares the ports it needs and knows nothing about HTTP, files, SQL or external APIs. Adapters implement the ports, transports depend only on domain interfaces, `main` is thin (an `app` struct holds the parts, commands are its methods).
- **Each layer owns its types** and maps them explicitly (wire types, rows, file formats). Never `json.Marshal` domain types into a column.
- **Interfaces** are defined by the consumer and kept small; a new capability gets a new or composed interface. Exported interface, unexported implementation.
- **Values** with a rule or a secret (IDs, codes, hashes, URIs) are opaque structs with unexported fields, created by `ParseX`, with `String()` and `IsZero()`; no exported named basic types for them. **Entities and services** are exported interfaces with unexported implementations, created by `NewX` (or `RestoreX` for adapters reading storage).
- No exported mutable globals for rules. Secrets print as redacted. Inject a clock instead of calling `time.Now()` in the domain.
- **Generated code** lives in its own package and is never edited by hand. HTTP APIs are spec-first where the repo has a spec.
- **Tests per layer:** table tests for rules, handlers against fakes, storage against the real thing, one end-to-end test.

## Working rules

- Technical text (code, comments, commits, PRs, docs) is in English, even for a German UI.
- Work goes on a branch and lands through a pull request, never as commits straight to `main`. Don't merge without the owner's OK.
- Commits are [Conventional Commits](https://www.conventionalcommits.org/): they decide the release.
- A change that alters behaviour updates the README, `docs/` and `catalog-info.yaml` in the same pull request. Check the docs with `mkdocs build --strict` (`mkdocs-techdocs-core`, versions in the `docs` CI job).
