<div align="center">

# Assets Dumper

**Inspect, download, extract, and safely repack Blue Archive game assets across Global and Japan servers — as a CLI or Go SDK.**

<p>
  <a href="https://github.com/arisu-archive/assets-dumper/actions/workflows/ci.yml"><img src="https://github.com/arisu-archive/assets-dumper/actions/workflows/ci.yml/badge.svg" alt="Tests"></a>
  <img src="https://img.shields.io/badge/Go-%E2%89%A51.25-00ADD8?style=flat-square&logo=go&logoColor=white" alt="Go 1.25+">
  <img src="https://img.shields.io/badge/dynamic/yaml?url=https%3A%2F%2Fba.pokeguy.dev%2Fcom.nexon.bluearchive%2Fversion.txt&query=%24&prefix=v&style=flat-square&logo=nexon&label=Global&color=0099ff" alt="Nexon Blue Archive Latest Version">
  <img src="https://img.shields.io/badge/dynamic/yaml?url=https%3A%2F%2Fba.pokeguy.dev%2Fcom.YostarJP.BlueArchive%2Fversion.txt&query=%24&prefix=v&style=flat-square&logo=googleplay&label=Yostar&color=7d3cc8" alt="Yostar Blue Archive Latest Version">
</p>

<p>
  <a href="#quick-start">Quick Start</a> ·
  <a href="#cli-reference">CLI Reference</a> ·
  <a href="#modder-round-trip-pack">Packing &amp; Modding</a> ·
  <a href="#go-sdk">Go SDK</a> ·
  <a href="#architecture">Architecture</a> ·
  <a href="#development--testing">Development</a>
</p>

</div>

---

## Highlights

- **Immutable Release Resolution** — Resolves a build + patch version once into a concurrency-safe snapshot, with fail-closed active-patch drift protection on Global (Japan pinned `--patch` addresses the immutable CDN root directly).
- **Verified Atomic Downloads** — Streams MD5 (Global) / CRC32 (Japan) verification and skips verified cached files whenever the manifest declares a non-empty checksum, automatically retries transient failures (429, 5xx, short reads, hash mismatches) up to 3 times, and commits inside an `os.Root`-confined directory.
- **Metadata-Only Listing (`list`)** — Inspects remote asset paths, sizes, and hashes in deterministic sorted order or `--json` without downloading file bodies.
- **Legacy & Catalog-Driven Extraction (`extract`)** — Decrypts encrypted table ZIPs, `ExcelDB.db` (streaming per-table JSON), and SQLCipher battle databases, or extracts verified binary `rawdata/` trees via `--catalog`.
- **Base-Preserving Repacking (`pack`)** — Applies edited JSON tables back onto an original `--base` encrypted ZIP or `ExcelDB.db` with keyless wire-level round-trip safety checks and post-write reopen verification.
- **Script-Safe Output** — All logs (`-v, --verbose`) and progress bars write exclusively to `stderr` (and progress bars auto-mute when `stderr` is not a TTY), keeping `stdout` strictly machine-readable.

---

## Quick Start

### Prerequisites

- **Go >= 1.25** with a working C compiler (`CGO_ENABLED=1` is required for `go-sqlcipher/v4`; `go.mod` pins `toolchain go1.27.5` for local and CI tools)
- **[Task](https://taskfile.dev/)** (optional for `go build`; required for `task` and `make` development commands)
- Configure `GOPRIVATE` for `github.com/arisu-archive/plana-dao` and `github.com/arisu-archive/arona-dao`

### Build from Source

Configure `GOPRIVATE` for the two DAO modules before building or running:

```bash
export GOPRIVATE=github.com/arisu-archive/plana-dao,github.com/arisu-archive/arona-dao

# Optional on a clean clone after updating module pins before tidying
go mod download \
  github.com/arisu-archive/memorypack-go/v2 \
  github.com/arisu-archive/plana-flatbuffers \
  github.com/arisu-archive/arona-flatbuffers \
  github.com/arisu-archive/plana-dao \
  github.com/arisu-archive/arona-dao

CGO_ENABLED=1 go build -o assets-dumper .
```

### First Commands

```bash
# Check the CLI version (separate from the game version subcommand)
./assets-dumper --version

# Check latest game build and patch version (stdout is strictly "<version>-<patch>")
./assets-dumper version --server global

# List matching assets as JSON without downloading
./assets-dumper ls -s jp -f 'TableBundles/*.zip' --json

# Download matching assets concurrently with hash verification and retry
./assets-dumper dl -s global -o ./assets -f '{Catalog/TableBundles/TableCatalog.bytes,Preload/TableBundles/Excel.zip}'
```

---

## CLI Reference

Root and persistent flags:

| Flag | Scope | Description |
|------|-------|-------------|
| `-v, --verbose` | Persistent (all commands) | Enable debug logging to `stderr` (never writes to `stdout`) |
| `--version` | Root only (`assets-dumper --version`) | Print the `assets-dumper` CLI version (subcommands use `--version <ver>` for game build selection) |

Supported server values for `-s, --server`: `global`, `gl`, `g`, `japan`, `jp`, `j`.

### `version` (`v`, `ver`)

Prints the latest build and patch version as `<build>-<patch>` on `stdout`.

```bash
./assets-dumper version --server global
./assets-dumper v -s jp --without-patch
```

| Flag | Description |
|------|-------------|
| `-s, --server <server>` | Target server region (required) |
| `--without-patch` | Print `<build>-` without querying patch metadata |

### `list` (`ls`)

Lists remote asset metadata sorted by path without downloading any file contents.

```bash
# Plain sorted paths (one per line)
./assets-dumper ls -s jp -f 'TableBundles/*.zip'

# Machine-readable JSON array ([] when empty) — suitable for diffing releases
./assets-dumper list -s global --json > release-a.json
```

| Flag | Description |
|------|-------------|
| `-s, --server <server>` | Target server region (required) |
| `-f, --filter <glob>` | `doublestar` glob filter (default: `**`) |
| `--version <ver>` | Optional game build version |
| `--patch <ver>` | Optional patch version |
| `--json` | Output sorted JSON array (`path`, `size`, `hash`, and `hash_algorithm` when declared by the manifest) |

### `download` (`d`, `dl`)

Downloads matching assets concurrently, skips existing local files whose size and checksum already match when the manifest declares a non-empty hash, verifies streaming MD5/CRC32 digests when present (and declared sizes), retries transient errors up to 3 times, and commits each file atomically inside the output directory.

```bash
# Download all assets from Global
./assets-dumper download --server global --output ./assets

# Download a pinned release with custom concurrency
./assets-dumper dl -s jp -o ./jp-assets -f '**/*.zip' -c 16 --version VERSION --patch PATCH

# Download archives needed for catalog-driven rawdata extraction (Japan)
./assets-dumper dl -s japan -o ./jp-assets \
  -f 'TableBundles/{TableCatalog.bytes,RootMotion.zip,PropRootMotion.zip,TablePatchPack_*.zip}'

# Download archives needed for catalog-driven rawdata extraction (Global)
./assets-dumper dl -s global -o ./gl-assets \
  -f '{Catalog/TableBundles/TableCatalog.bytes,{Preload,GameData}/TableBundles/*.zip}'
```

> [!TIP]
> Replace `VERSION` and `PATCH` with the values returned by `assets-dumper version`. Both progress bars and `-v` logs write to `stderr`; progress bars auto-mute when `stderr` is not a TTY, while `-v` logs continue writing to `stderr`.

| Flag | Description |
|------|-------------|
| `-s, --server <server>` | Target server region (required) |
| `-o, --output <path>` | Output directory (required) |
| `-f, --filter <glob>` | `doublestar` glob filter (default: `**`) |
| `-c, --max-concurrency <N>` | Maximum concurrent downloads (default: `10`; must be `> 0`) |
| `--version <ver>` | Pinned game build version (must be paired with `--patch`) |
| `--patch <ver>` | Pinned patch version (must be paired with `--version`) |

### `catalog` (`c`)

Downloads and atomically writes `TableBundles.json`, `MediaResources.json`, and `BundleDownloadInfo.json` (or raw `BundleDownloadInfo.bytes` when Global serves binary `catalog_Android.bytes`).

```bash
./assets-dumper catalog --server global --output ./catalogs
./assets-dumper c -s jp -o ./catalogs --version VERSION
```

| Flag | Description |
|------|-------------|
| `-s, --server <server>` | Target server region (required) |
| `-o, --output <path>` | Output directory (required) |
| `--version, --ver <ver>` | Optional game build version override |

### `extract` (`x`)

Supports two mutually exclusive modes:

1. **Legacy mode (without `--catalog`)**: extracts encrypted table `.zip` archives (`Battle.zip`, `Excel.zip`, `Module.zip`, `ConquestMap.zip`, `HexaMap.zip`), `ExcelDB.db` (streamed per table), and standalone SQLCipher battle databases (`LogicEffectDataDBSchema.db`, `LevelSkillDataDBSchema.db`, `SkillVisualEffectDataDBSchema.db`) to JSON.
2. **Catalog rawdata mode (`--catalog`)**: streams verified binary ground and motion assets into a uniform cross-region `rawdata/` layout.

```bash
# Recommended: pass your base64-encoded SQLCipher key via stdin
printf '%s\n' "$SQLCIPHER_KEY_B64" | ./assets-dumper extract -s japan -i ./TableBundles -o ./extracted --key-stdin

# Extract rawdata/ binaries using TableCatalog.bytes (Japan)
./assets-dumper x -s japan -i ./jp-assets/TableBundles -o ./jp-raw \
  --catalog ./jp-assets/TableBundles/TableCatalog.bytes

# Extract rawdata/ binaries using TableCatalog.bytes (Global)
./assets-dumper x -s global -i ./gl-assets -o ./gl-raw \
  --catalog ./gl-assets/Catalog/TableBundles/TableCatalog.bytes
```

| Flag | Description |
|------|-------------|
| `-s, --server <server>` | Server schema set (required) |
| `-i, --input <path>` | Input file or directory (required) |
| `-o, --output <path>` | Output directory (required) |
| `-k, --key <base64>` | Base64-encoded SQLCipher key (mutually exclusive with `--key-stdin` and `--catalog`) |
| `--key-stdin` | Read a single base64-encoded SQLCipher key line from `stdin` (mutually exclusive with `-k` and `--catalog`) |
| `--catalog <path>` | Path to `TableCatalog.bytes` for streaming `rawdata/` extraction (mutually exclusive with `-k` and `--key-stdin`) |

<details>
<summary>Catalog rawdata/ output layout and archive integrity guarantees</summary>

```text
output/
└── rawdata/
    ├── ground/
    │   ├── grid/           # GroundGridFlat FlatBuffers (.bytes)
    │   ├── nodelayer/      # GroundNodeLayerFlat FlatBuffers (*_nodelayer.bytes)
    │   └── stage/
    │       └── bytes/      # MemoryPack StageSaveData (.bytes) and raw Unity YAML (.wlt)
    ├── rootmotion/         # RootMotionFlat FlatBuffers (.bytes)
    └── proprootmotion/     # PropRootMotionFlat FlatBuffers (.bytes)
```

- `rawdata/ground/module` (`Module.zip`) stays in legacy extraction mode without `--catalog`.
- Directory legacy runs skip nested `TablePatchPack_*.zip` archives with a warning; passing one directly without `--catalog` fails with an error instructing you to pass `--catalog`.
- Every ZIP entry is verified for uncompressed byte length and CRC32 (plus no trailing DEFLATE bytes on encrypted entries and plain entries without data descriptors).
- All writes are confined to the output directory with `os.Root`, checked for case-insensitive path collisions, and committed atomically via temporary files.

</details>

---

## Modder Round-Trip (`pack`)

`pack` (`p`) applies edited JSON tables back onto a staged copy of an original `--base` encrypted ZIP (such as `Excel.zip`) or `ExcelDB.db`, preserving every unmodified archive entry, raw schema-less binary entry, SQLite schema, index, and primary-key column byte-for-byte.

```bash
# 1. Extract an encrypted table archive
./assets-dumper x -s jp -i ./base/Excel.zip -o ./work

# 2. Edit one or more JSON files under ./work/Excel/

# 3. Pack back into a new output directory using the exact same archive filename
./assets-dumper pack -s jp -b ./base/Excel.zip -i ./work/Excel -o ./out/Excel.zip --json

# Packing an encrypted ExcelDB.db (pass your base64 SQLCipher key via stdin)
printf '%s\n' "$SQLCIPHER_KEY_B64" | ./assets-dumper p -s global \
  -b ./base/ExcelDB.db -i ./edited-tables -o ./out/ExcelDB.db --key-stdin --json
```

| Flag | Description |
|------|-------------|
| `-s, --server <server>` | Server schema set (required) |
| `-b, --base <path>` | Original base `.zip` or `ExcelDB.db` file (required) |
| `-i, --input <path>` | Edited JSON file or directory (required) |
| `-o, --output <path>` | Output file path (required; for encrypted `.zip`, basename must match `--base`) |
| `-k, --key <base64>` | Base64-encoded SQLCipher key for encrypted `ExcelDB.db` (mutually exclusive with `--key-stdin`) |
| `--key-stdin` | Read a single base64-encoded SQLCipher key line from `stdin` (mutually exclusive with `-k`) |
| `--json` | Emit `output_path`, `modified`, `unchanged`, `size`, `crc32`, `crc32_hex`, and `md5` as JSON |

### Safety Guarantees & Scope

- **Wire-level round-trip preflight**: Before re-encoding any modified table, `pack` checks that the unmodified base table round-trips cleanly through the FlatBuffers codec without numeric/field drift (blocking tables affected by upstream negative-float or missing-slot codec issues and reporting the exact table and field path instead of silently corrupting values).
- **Post-write reopen verification**: Staged ZIPs and SQLite databases are reopened and verified before atomic rename. Any validation or packing error prior to commit leaves `--base` and `--output` untouched (note that in-place `--output` paths replace the file upon successful commit, and post-commit `stdout` write errors occur after `--output` is already committed).
- **Archive basename rule**: Because ZipCrypto passwords are derived from the exact archive basename (for example `Excel.zip`), `--output` for `.zip` bases must keep the same filename (for example `./out/Excel.zip`; writing to a separate directory is recommended to preserve the original `--base`, though in-place replacement is permitted).
- **Explicit non-goals**: `ExcelDB.db` packing updates existing rows' non-primary-key values only (adding, deleting, reordering rows, or modifying key columns is rejected). Battle SQLCipher databases are read-only, `rawdata/` is already binary, and `pack` does not rewrite remote catalogs (use its digest output for updater metadata).

---

## Go SDK

The public Go SDK lives under `pkg/` with zero mutable client state and no global registries:

| Package | Responsibility |
|---------|----------------|
| `pkg/resourceapi` | Immutable interfaces (`Client`, `Release`, `ResourceSource`, optional `DeltaSource`, `Delta`) and value types (`Server`, `Target`, `Resource`, `Catalog`, `Archive`, `HTTPStatusError`) |
| `pkg/resources` | `NewClient(server, opts...)`, `ParseTableCatalog(server, data)`, and sentinel errors |
| `pkg/downloader` | Pure concurrent downloader (`New`, `Download`, `WithSkipCached`, `WithMaxRetries`, `WithRetryBackoff`, `WithOnFile`, `WithOnProgress`) with no terminal UI dependency |
| `pkg/extractor` | Explicit extraction facade (`New`, `WithKey`, `WithCatalog`, `Extract`) and typed sentinel errors |
| `pkg/packer` | Base-preserving repacking (`Pack`, `Request`, `Result`, `RoundTripError`) |

### Example: Full-Release Repack & Global Differential Delta Sync

```go
package main

import (
	"context"
	"fmt"
	"log"

	"github.com/arisu-archive/assets-dumper/pkg/downloader"
	"github.com/arisu-archive/assets-dumper/pkg/packer"
	"github.com/arisu-archive/assets-dumper/pkg/resourceapi"
	"github.com/arisu-archive/assets-dumper/pkg/resources"
)

// syncAndPack downloads or verifies the full-release Excel.zip and repacks edited tables.
func syncAndPack(ctx context.Context) error {
	client, err := resources.NewClient(resourceapi.ServerGlobal)
	if err != nil {
		return err
	}

	// Resolve once into an immutable, concurrency-safe Release.
	rel, err := client.Resolve(ctx, resourceapi.Target{})
	if err != nil {
		return err
	}

	// Query the full Release manifest so Excel.zip is guaranteed to be present and verified.
	items, err := rel.ListResources(ctx, "Preload/TableBundles/Excel.zip")
	if err != nil {
		return err
	}
	if len(items) == 0 {
		return fmt.Errorf("Preload/TableBundles/Excel.zip not found in release %s-%s", rel.Version(), rel.PatchVersion())
	}

	dl, err := downloader.New(
		rel,
		8,
		downloader.WithSkipCached(true),
		downloader.WithOnFile(func(ev downloader.FileEvent) {
			log.Printf("%s: %s (%d bytes)", ev.Resource.Path, ev.Status, ev.Bytes)
		}),
	)
	if err != nil {
		return err
	}
	if err := dl.Download(ctx, items, "./assets"); err != nil {
		return err
	}

	res, err := packer.Pack(ctx, packer.Request{
		Server:     resourceapi.ServerGlobal,
		BasePath:   "./assets/Preload/TableBundles/Excel.zip",
		InputPath:  "./edited/Excel",
		OutputPath: "./out/Excel.zip",
	})
	if err != nil {
		return err
	}
	fmt.Printf("packed %s (modified=%v crc32=%s md5=%s)\n", res.OutputPath, res.Modified, res.CRC32Hex, res.MD5)
	return nil
}

// syncGlobalDelta downloads only the differential bdiff files between installedPatch and rel.
func syncGlobalDelta(ctx context.Context, rel resourceapi.Release, installedPatch, outDir string) error {
	ds, ok := rel.(resourceapi.DeltaSource)
	if !ok {
		return fmt.Errorf("%s releases do not publish differential deltas", rel.Server())
	}
	delta, err := ds.Delta(installedPatch)
	if err != nil {
		return err
	}
	deltaItems, err := delta.ListResources(ctx, "**")
	if err != nil {
		return err
	}
	dl, err := downloader.New(delta, 8, downloader.WithSkipCached(true))
	if err != nil {
		return err
	}
	return dl.Download(ctx, deltaItems, outDir)
}
```

---

## Architecture

Dependencies flow strictly downward from the CLI and public SDK into focused `internal/` packages (see [`ARCHITECTURE.md`](ARCHITECTURE.md) for package boundaries, logging, and CI details):

```text
CLI (main.go -> internal/cli)             Go SDK (pkg/*)
  version / catalog / list / download ──► pkg/resourceapi + pkg/resources + pkg/downloader
  extract (legacy & --catalog)        ──► pkg/extractor
  pack (--base ZIP / ExcelDB.db)      ──► pkg/packer
                                                 │
                                                 ▼
internal/:
  logging     ──► Context-carried per-invocation *slog.Logger (no global slog mutation)
  provider    ──► Stateless Global & Japan clients, immutable Releases, Global DeltaSource
  atomicfile  ──► Single os.Root-confined atomic temp-file writer & collision tracker
  archive     ──► Bidirectional ZipCrypto reader/writer + streaming Size/CRC32 verification
  table       ──► Dual-region FlatData/Excel schema lookup, XOR codec, wire-level round-trip check
  exceldb     ──► Streaming SQLite/SQLCipher ExcelDB extractor and safe in-place row packer
  battle      ──► Deterministic SQLCipher battle DAO extractor
  rawdata     ──► Streaming TableCatalog-driven rawdata/ binary extractor
```

---

## Development & Testing

Install [Go](https://go.dev/) and [Task](https://taskfile.dev/). All other repository tools (`golangci-lint`, `lefthook`, `govulncheck`, `actionlint`, `gitleaks`, `editorconfig-checker`, `pinact`) are pinned once in `Taskfile.yml` and run via `go run ...@version` using `go.mod`'s `toolchain go1.27.5`.

```bash
export GOPRIVATE=github.com/arisu-archive/plana-dao,github.com/arisu-archive/arona-dao

task doctor              # Print active Go, Task, and a subset of tool versions (pinact may report unknown; see Taskfile.yml for all 7 pinned versions)
task hooks:install       # Install Lefthook hooks (pre-commit, commit-msg, pre-push, post-merge, post-checkout)
task fmt                 # Format Go files (gci + gofumpt + goimports)
task quality             # Run build, vet, vet:cross, fmt:check, lint, mod:check, hooks, editorconfig, actions, secrets
task test:cover          # Run full test suite with CGO, -race, -shuffle=on, and cross-package coverage
task ci                  # Run task quality followed by task test:race
task vulncheck           # Run govulncheck against reachable packages
```

To use a pre-installed tool binary instead of `go run`, override its variable (for example, `task lint GOLANGCI_LINT=golangci-lint`).

Familiar `Makefile` wrappers remain available and delegate to `Taskfile.yml` without modifying global `go env`:

```bash
make tidy   # Format code and tidy go.mod / go.sum
make test   # Run full test suite with -race, -shuffle=on, and cross-package coverage
make audit  # Run task quality and task vulncheck
make build  # Build ./tmp/bin/asset-dumper with CGO enabled
```

> [!NOTE]
> Automated upstream FlatBuffers and DAO bumps are managed via `.github/workflows/bump.yml`.
> Release pull requests are prepared manually via `.github/workflows/release-please.yml` (`workflow_dispatch` only, `skip-github-release: true`, no automatic tags or GitHub Releases).

## Documentation

- [`ARCHITECTURE.md`](ARCHITECTURE.md) — Package boundaries, dependency flow, logging model, and tooling/CI architecture
- [`CONTRIBUTING.md`](CONTRIBUTING.md) — Setup, Taskfile commands, Lefthook hooks, Go 1.25 compatibility, and release process
- [`CHANGELOG.md`](CHANGELOG.md) — Unreleased status and changelog baseline
- [`SECURITY.md`](SECURITY.md) — Vulnerability disclosure process and current limitations
- [`docs/README.md`](docs/README.md) — Documentation index

## Disclaimer

This tool is intended for legitimate research and analysis purposes only. Always ensure you comply with the terms of service of any game you analyze and all applicable laws and regulations.
