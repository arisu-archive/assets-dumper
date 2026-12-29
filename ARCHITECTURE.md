# Architecture

`assets-dumper` is a single-module Go CLI and SDK (`github.com/arisu-archive/assets-dumper`) for resolving, downloading, extracting, and repacking Blue Archive game assets across Global (`arona`) and Japan (`plana`) servers. Dependencies flow downward from `main.go` and `internal/cli` through the public SDK (`pkg/*`) into focused `internal/*` engines; nothing in `pkg/*` or `internal/*` mutates global logger or client state.

```text
Entrypoint          Public Go SDK (pkg/*)                Internal Engines (internal/*)
──────────          ─────────────────────                ─────────────────────────────
main.go ──► internal/cli
              │
              ├─► pkg/resourceapi  (pure types & immutable interfaces; stdlib only)
              ├─► pkg/resources ────────────────────────► internal/provider
              ├─► pkg/downloader ───────────────────────► internal/atomicfile, internal/logging
              ├─► pkg/extractor ────────────────────────► internal/{archive,atomicfile,battle,exceldb,logging,rawdata,table}
              └─► pkg/packer ───────────────────────────► internal/{archive,atomicfile,battle,exceldb,table}
```

## Public SDK boundaries stay immutable and free of global state

Consumers import packages under `pkg/` directly without pulling in Cobra, terminal progress bars, or process-global singletons.

| Package | Public contract | Internal dependencies |
|---|---|---|
| `pkg/resourceapi` | Immutable interfaces (`Client`, `Release`, `ResourceSource`, `DeltaSource`, `Delta`) and value types (`Server`, `Target`, `Resource`, `Catalog`, `Archive`, `HTTPStatusError`) | None (Go standard library only) |
| `pkg/resources` | `NewClient(server, opts...)`, `ParseTableCatalog(server, data)`, and sentinel errors | `internal/provider`, `pkg/resourceapi` |
| `pkg/downloader` | Pure concurrent downloader (`New`, `Download`, retry/cache/callback options) with no terminal UI dependency | `internal/atomicfile`, `internal/logging`, `pkg/resourceapi` |
| `pkg/extractor` | Extraction facade (`New`, `WithKey`, `WithCatalog`, `Extract`) for legacy ZIPs (derives ZipCrypto password from the input archive basename), `ExcelDB.db`, battle DBs, and catalog-driven `rawdata/` | `internal/{archive,atomicfile,battle,exceldb,logging,rawdata,table}`, `pkg/resourceapi` |
| `pkg/packer` | Base-preserving repacker (`Pack`, `Request`, `Result`, `RoundTripError`) for encrypted ZIPs (derives ZipCrypto password from the base archive basename) and `ExcelDB.db` | `internal/{archive,atomicfile,battle,exceldb,table}`, `pkg/resourceapi` |

## Internal engines isolate protocol, storage, and codec concerns

Internal packages separate protocol access, atomic filesystem writes, ZIP verification, schema lookup, and format-specific extractors/packers while keeping caller-specific inputs (such as ZIP password selection) with the caller.

| Package | Responsibility | Native / upstream notes |
|---|---|---|
| `internal/cli` | Cobra command tree (`version`, `catalog`, `list`, `download`, `extract`, `pack`), `mpb` stderr progress bars, and `Execute` / `ExecuteContext` entrypoints | Injects per-call dependencies via `cli.Config`; root `main.go` passes `Version` (`0.0.1`) |
| `internal/logging` | Context-carried `*slog.Logger` (`WithLogger`, `FromContext`) for in-repo packages | Internal-only (`internal/`); falls back to `slog.Default()` when `ctx` carries no logger |
| `internal/provider` | Stateless Global and Japan HTTP clients, immutable `Release` snapshots, and Global `DeltaSource` | Fail-closed active-patch drift checks on Global; MemoryPack catalog decoding |
| `internal/atomicfile` | `os.Root`-confined temporary file writer and case-insensitive path collision tracker | Prevents path escapes and partial writes across Windows, macOS, and Linux |
| `internal/archive` | Bidirectional ZipCrypto reader/writer and streaming uncompressed size + CRC32 verification (including no trailing DEFLATE bytes) | `OpenVerifiedEntry` and `WriteEncryptedEntry` accept caller-supplied passwords; `pkg/extractor` and `pkg/packer` pass a password derived from the archive filename, while `internal/rawdata` uses the catalog archive name |
| `internal/table` | Dual-region FlatBuffers/Excel schema lookup (`arona-flatbuffers`, `plana-flatbuffers`), XOR codec, and wire-level round-trip preflight checks | Blocks re-encoding when an unmodified base table drifts on round-trip |
| `internal/exceldb` | Streaming SQLite/SQLCipher `ExcelDB.db` extractor and base-preserving in-place row packer | Requires `CGO_ENABLED=1` for `go-sqlcipher/v4`; rejects row adds, deletes, reorders, and PK edits |
| `internal/battle` | Deterministic SQLCipher battle DAO extractor (`arona-dao`, `plana-dao`) | Requires `CGO_ENABLED=1` for `go-sqlcipher/v4`; read-only |
| `internal/rawdata` | Streaming `TableCatalog.bytes`-driven binary `rawdata/` extractor | Derives ZipCrypto passwords from catalog archive names and writes uniform cross-region `rawdata/` trees via `internal/atomicfile` |

## Per-invocation logging keeps stdout machine-readable and concurrent calls isolated

`internal/cli` creates a dedicated stderr `*slog.Logger` per invocation during flag setup (`PersistentPreRunE`) and attaches it to `cmd.Context()` via `internal/logging.WithLogger`. It never calls `slog.SetDefault`.

- **In-repo CLI (`internal/cli`)**: concurrent calls to `cli.ExecuteContext` or independent `cli.NewRootCommand` trees attach their own logger via `internal/logging.WithLogger` and write only to their configured `Err` stream without cross-talk.
- **External Go SDK callers (`pkg/*`)**: external modules cannot import `internal/logging` (Go enforces `internal/` visibility), so SDK calls automatically use the caller's current `slog.Default()`.
- `stdout` is reserved strictly for command outputs (for example `<build>-<patch>`, paths, or `--json`); logs and progress bars write exclusively to `stderr`.

## Tooling, CI, and automation share one pinned Taskfile

`Taskfile.yml` is the single source of truth for repository tool versions (`golangci-lint`, `lefthook`, `govulncheck`, `actionlint`, `gitleaks`, `editorconfig-checker`, `pinact`) invoked via cache-first `go run ...@version` under `go.mod`'s `toolchain go1.27.5`.

```text
Developer / Lefthook / Makefile / GitHub Actions ──► Taskfile.yml ──► build, fmt, lint, vet, test

CI (.github/workflows/ci.yml):
  Run Tests (ubuntu-latest: task quality + task test:cover + Codecov) ──┐
  checks-macos (macos-latest: task ci) ─────────────────────────────────┼──► Code Quality (gate)
  checks-windows (windows-latest: task ci) ─────────────────────────────┤
  vulncheck (ubuntu-latest: task vulncheck) ────────────────────────────┘
```

- **Go version split**: `go.mod` preserves `go 1.25.0` so downstream workflows pinned to Go 1.26 (`GOTOOLCHAIN=local`) can still install the root package, while `toolchain go1.27.5` drives local and CI tooling.
- **Native CGO vs cross-platform vet**: `task vet:cross` explicitly runs `GOOS=windows CGO_ENABLED=0 go vet ./...` to catch platform-specific compilation issues on non-Windows hosts, while native `Run Tests`, `checks-macos`, and `checks-windows` jobs exercise real `CGO_ENABLED=1` SQLCipher builds with `-race -shuffle=on`.
- **Workflow permission boundaries**:
  - `.github/workflows/ci.yml` uses a read-only GitHub App token scoped only to `plana-dao` and `arona-dao` during `go mod download` (never passed to test execution), preserves the `Run Tests` and `Code Quality` check names, and uploads cross-package coverage (`-coverpkg=./...`) once from Linux.
  - `.github/workflows/bump.yml` handles `repository_dispatch` (`bump-flatbuffers`) and manual `workflow_dispatch` bumps for upstream FlatBuffers and DAO modules, minting a write-scoped PR token only when `go.mod` or `go.sum` actually changed.
  - `.github/workflows/release-please.yml` is manual-only (`workflow_dispatch`), targets `master`, uses `secrets.GITHUB_TOKEN`, and sets `skip-github-release: true` so no Git tags or GitHub Releases are created automatically while downstream consumers install `@latest`.
