# 🎮 Assets Dumper

<div align="center">

<picture><img src="https://img.shields.io/badge/dynamic/yaml?url=https%3A%2F%2Fba.pokeguy.dev%2Fcom.nexon.bluearchive%2Fversion.txt&query=%24&prefix=v&style=for-the-badge&logo=nexon&label=Global&color=0099ff" alt="Nexon BlueArchive Latest Version" style="visibility:visible;max-width:100%;"></picture><picture><img src="https://img.shields.io/badge/dynamic/yaml?url=https%3A%2F%2Fba.pokeguy.dev%2Fcom.YostarJP.BlueArchive%2Fversion.txt&query=%24&prefix=v&style=for-the-badge&logo=googleplay&label=Yostar&color=7d3cc8" alt="Yostar BlueArchive Latest Version" style="visibility:visible;max-width:100%;"></picture>

<picture><img src="https://img.shields.io/badge/Go-00ADD8?style=for-the-badge&logo=go&logoColor=white" alt="Go" style="visibility:visible;max-width:100%;"></picture>

</div>

## 🚀 Overview

A powerful CLI tool designed to extract and download game assets from Blue Archive servers. This utility simplifies the process of accessing game resources by downloading and organizing them into a structured format for easier analysis and usage.

### ✨ Key Features

- **📊 Version Checking**: Verify game and patch versions before downloading
- **📦 Complete Asset & Catalog Dump**: Download game assets and export JSON or raw binary catalogs
- **⚡ Parallel Atomic Downloads**: Concurrent downloads with hash-based caching and atomic temp-file writes
- **🔍 Asset Filtering**: Target specific assets using `doublestar` glob patterns
- **🔐 Decryption & Raw Extraction**: Decrypt legacy tables/SQLCipher battle DBs to JSON, or stream verified binary `rawdata/` via `--catalog`
- **🌍 Multi-Region Support**: Compatible with both Global (`global`/`gl`) and Japan (`japan`/`jp`) game servers

## 📋 Prerequisites

| Tool | Minimum Version |
|:----:|:---------------:|
| Go   | ≥ 1.25          |

## ⚙️ Setup Instructions

### 1. Clone the Repository

```bash
# Clone this repository
git clone https://github.com/arisu-archive/assets-dumper.git
cd assets-dumper
```

### 2. Build or Run Directly

Building from source requires read access to the private `github.com/arisu-archive/plana-dao` and `github.com/arisu-archive/arona-dao` repositories with `GOPRIVATE` limited to those two modules. Until tagged releases are published upstream, `go.mod` pins prerelease pseudo-versions of the upstream `arisu-archive` commits with verified checksums in `go.sum`; tagged release bumps are handled separately via `.github/workflows/bump.yml`.

On a clean clone whose `go.sum` is missing archive checksums for any `arisu-archive` module (for example after updating a pin before tidying), download those modules explicitly before building:

```bash
# Configure private module resolution for the two private DAO modules
export GOPRIVATE=github.com/arisu-archive/plana-dao,github.com/arisu-archive/arona-dao

# Optional: populate any missing arisu-archive checksums in go.sum
go mod download \
  github.com/arisu-archive/memorypack-go/v2 \
  github.com/arisu-archive/plana-flatbuffers \
  github.com/arisu-archive/arona-flatbuffers \
  github.com/arisu-archive/plana-dao \
  github.com/arisu-archive/arona-dao

# Build the tool
go build -o assets-dumper

# Or run directly with Go
go run main.go [command] [flags]
```

## 🛠️ Usage Instructions

### Checking Game Version

Verify the current game version before proceeding with asset extraction:

```bash
# Check version (using go run)
go run main.go version --server global

# Or with built binary
./assets-dumper version --server japan
```

### Downloading Game Assets

Download assets from a specific game server with optional `doublestar` glob filtering (cached files matching the server hash are skipped automatically, and downloads are committed atomically via temporary files):

```bash
# Download all assets from global server
go run main.go download --server global --output ./output

# Download only specific assets using a glob pattern
go run main.go download --server japan --output ./japan-assets --filter "**/*.png" --max-concurrency 20
```

#### Downloading Ground & Motion Assets (`TableCatalog` + Rawdata Archives)

To fetch the archives required for catalog-driven `rawdata/` extraction (including `TableCatalog.bytes`):

```bash
# Japan: TableCatalog.bytes, RootMotion, PropRootMotion, and all nested TablePatchPack_*.zip archives
./assets-dumper dl -s japan -o ./jp-assets \
  -f 'TableBundles/{TableCatalog.bytes,RootMotion.zip,PropRootMotion.zip,TablePatchPack_*.zip}'

# Global: TableCatalog.bytes plus Preload and GameData TableBundles archives
./assets-dumper dl -s global -o ./gl-assets \
  -f '{Catalog/TableBundles/TableCatalog.bytes,{Preload,GameData}/TableBundles/*.zip}'
```

**Download Parameters:**
| Flag | Description |
|------|-------------|
| `-s, --server <server>` | Server to download from (`global`/`gl` or `japan`/`jp`) |
| `-o, --output <path>` | Path to download assets to |
| `-f, --filter <glob>` | `doublestar` glob pattern to filter assets (default: `"**"`; invalid patterns return an error) |
| `-c, --max-concurrency <N>` | Maximum number of concurrent downloads (default: `10`) |
| `--version <ver>` | Specific game version to download (must be paired with `--patch`) |
| `--patch <ver>` | Specific patch version to download (must be paired with `--version`) |
| `-v, --verbose` | Enable verbose logging |

### Retrieving Catalogs

Dump the parsed table, media, and bundle catalogs for a server:

```bash
# Export catalogs for Global or Japan
./assets-dumper catalog --server global --output ./catalogs
./assets-dumper c -s jp -o ./catalogs --version 1.76.488433
```

`TableBundles.json` and `MediaResources.json` are written as JSON. `BundleDownloadInfo` is written as `BundleDownloadInfo.json` when served as JSON, or written verbatim as `BundleDownloadInfo.bytes` (after size and MD5 verification) when the Global manifest declares binary `catalog_Android.bytes`.

**Catalog Parameters:**
| Flag | Description |
|------|-------------|
| `-s, --server <server>` | Server to retrieve catalogs from (`global`/`gl` or `japan`/`jp`) |
| `-o, --output <path>` | Directory to write catalog files to |
| `--version, --ver <ver>` | Optional game version override |

### Extracting Encrypted Assets & Battle Databases

Without `--catalog`, `extract` (`x`) runs in legacy mode: it extracts encrypted `.zip` archives (`Battle.zip`, `Excel.zip`, `Module.zip`, `ConquestMap.zip`, `HexaMap.zip`), `ExcelDB.db`, and standalone SQLCipher battle databases (`LogicEffectDataDBSchema.db`, `LevelSkillDataDBSchema.db`, `SkillVisualEffectDataDBSchema.db`) into deterministic JSON files (preserving the existing `Battle.zip` layout where `Battle/obstacledata.json` remains raw binary and JSON consumers should read `Battle/obstacledata_memorypack.json`):

```bash
# Recommended: pass the base64-encoded SQLCipher key via stdin (avoids exposing keys on argv)
printf '%s\n' "$SQLCIPHER_KEY_B64" | ./assets-dumper extract --server japan --input ./TableBundles --output ./extracted --key-stdin

# Backward-compatible flag form (mutually exclusive with --key-stdin)
./assets-dumper x -s global -i ./Preload/TableBundles/LogicEffectDataDBSchema.db -o ./extracted -k "$SQLCIPHER_KEY_B64"
```

In legacy mode without `--catalog`:
- Directory inputs skip nested `TablePatchPack_*.zip` archives with a warning prompting you to rerun with `--catalog`.
- Passing a nested `TablePatchPack_*.zip` file directly as `-i` fails with an error instructing you to supply `--catalog`.

### Extracting Raw Ground & Motion Binaries (`--catalog`)

Pass `--catalog` pointing to the server-matching `TableCatalog.bytes` to enable streaming raw binary extraction. This mode reads archive names and `Includes` paths (plus Japan outer/inner archive sizes and CRC32 checksums, and any nonzero Global archive CRCs) from `TableCatalog.bytes`, derives ZipCrypto passwords from the catalog's exact-case archive names (even when outer `TablePatchPack` entries are lowercased), and writes a uniform cross-region `rawdata/` tree. Because Global 4-field `TableBundle` records omit archive size and currently store `Crc: 0`, fresh Global `dl` runs verify HTTP status and known response `Content-Length`, repeat `dl` runs compare cached files against manifest MD5, and Global `x` verifies per-member ZIP sizes and CRC32 plus any nonzero archive CRC—keep `TableCatalog.bytes` and the `.zip` archives from the same download:

```bash
# Japan: extract nested TablePatchPack_*.zip, RootMotion.zip, and PropRootMotion.zip
./assets-dumper x -s japan -i ./jp-assets/TableBundles -o ./jp-raw \
  --catalog ./jp-assets/TableBundles/TableCatalog.bytes

# Global: extract standalone Preload/GameData TableBundles into the same rawdata/ layout
./assets-dumper x -s global -i ./gl-assets -o ./gl-raw \
  --catalog ./gl-assets/Catalog/TableBundles/TableCatalog.bytes

# Single-file extraction also works with --catalog
./assets-dumper x -s global -i ./gl-assets/GameData/TableBundles/hod.zip -o ./gl-raw \
  --catalog ./gl-assets/Catalog/TableBundles/TableCatalog.bytes
```

**Output `rawdata/` Layout:**

```text
output/
└── rawdata/
    ├── ground/
    │   ├── grid/           # GroundGridFlat FlatBuffers (.bytes, unencrypted)
    │   ├── nodelayer/      # GroundNodeLayerFlat FlatBuffers (*_nodelayer.bytes, unencrypted)
    │   └── stage/
    │       └── bytes/      # MemoryPack StageSaveData (.bytes) and raw Unity YAML lighting files (.wlt)
    ├── rootmotion/         # RootMotionFlat FlatBuffers (.bytes, unencrypted)
    └── proprootmotion/     # PropRootMotionFlat FlatBuffers (.bytes, unencrypted)
```

> [!NOTE]
> - Companion files under `rawdata/ground/stage/bytes/` such as `.wlt` lighting assets are preserved verbatim with their original filenames and extensions.
> - `rawdata/ground/module` (`Module.zip`) is intentionally excluded from `--catalog` raw extraction and remains handled by legacy extraction without `--catalog`.
> - `--catalog` is mutually exclusive with `-k, --key` and `--key-stdin`.

**Extract Parameters:**
| Flag | Description |
|------|-------------|
| `-s, --server <server>` | Server schema set (`global`/`gl` or `japan`/`jp`) |
| `-i, --input <path>` | Input file or directory containing encrypted assets |
| `-o, --output <path>` | Output directory for extracted files |
| `-k, --key <base64>` | Base64-encoded SQLCipher key (mutually exclusive with `--key-stdin` and `--catalog`) |
| `--key-stdin` | Read a single base64-encoded SQLCipher key line from stdin (mutually exclusive with `--key` and `--catalog`) |
| `--catalog <path>` | Path to `TableCatalog.bytes` for streaming `rawdata/` binary extraction (mutually exclusive with `--key` and `--key-stdin`) |

### Archive Integrity & Safety Checks

Both legacy and `--catalog` extraction enforce strict archive and filesystem integrity checks:

- **Full ZIP verification**: Every encrypted and plain ZIP entry is verified for uncompressed byte length and CRC32 checksum; encrypted DEFLATE entries and plain entries without data descriptors also verify that no trailing compressed bytes remain after DEFLATE EOF (plain entries with data descriptors rely on `archive/zip` data-descriptor CRC32 verification). In `--catalog` mode, unexpected or missing archive entries fail immediately; outer and inner archive sizes and CRC32 checksums are enforced against `TableCatalog.bytes` for Japan (and for any nonzero Global `Crc` entries). For Global archives with omitted size/`Crc: 0`, fresh `dl` runs verify HTTP status and known response length, repeat `dl` runs compare cached files against manifest MD5, and `x` verifies per-member ZIP sizes and CRC32 (use `TableCatalog.bytes` and ZIPs from the same download).
- **Fail closed on corruption**: Corrupt or truncated encrypted ZIP archives fail with a non-zero exit code instead of silently writing partial JSON or dropping tables.
- **Confined atomic writes**: Extracted outputs are restricted to the target output directory via `os.Root` (blocking path traversal and symlink escapes), checked for case-insensitive destination collisions (across all matched targets in `--catalog` mode, and per archive in legacy mode), and written to temporary files before atomic rename so failed runs do not leave half-written files behind.

> **Note on private DAO modules:** Building `assets-dumper` from source requires read access to the private `github.com/arisu-archive/plana-dao` and `github.com/arisu-archive/arona-dao` repositories with `GOPRIVATE=github.com/arisu-archive/plana-dao,github.com/arisu-archive/arona-dao`.

## 🔍 How It Works

1. **Version Check**: First checks the current game version on the selected server
2. **Resource Discovery**: Identifies all available assets on the server
3. **Filtering**: Applies the specified glob pattern to select desired assets
4. **Parallel Download**: Downloads selected assets using concurrent workers
5. **Storage**: Saves all downloaded assets to the specified output directory, preserving path structure

## 📈 Roadmap

- [x] Check game versions (Global/Japan)
- [x] Download assets with filtering
- [x] Parallel downloading
- [x] Resource caching for faster re-downloads
- [x] Automatic version tracking
- [ ] Improved asset decryption

## 🤝 Contributing

Contributions are welcome! Here's how you can help:

1. Fork the repository
2. Create your feature branch (`git checkout -b feature/amazing-feature`)
3. Commit your changes (`git commit -m 'Add some amazing feature'`)
4. Push to the branch (`git push origin feature/amazing-feature`)
5. Open a Pull Request

## 📜 License

This project is licensed under the MIT License - see the [LICENSE](LICENSE) file for details.

## ⚠️ Disclaimer

This tool is intended for legitimate research and analysis purposes only. Always ensure you comply with the terms of service of any game you analyze and all relevant laws and regulations.

## 📬 Contact & Support

- Create an [Issue](https://github.com/arisu-archive/assets-dumper/issues) for bug reports or feature requests
- Star ⭐ the repo if you find it useful
- Follow for updates on new features and improvements

---

<div align="center">
<strong>Built with ❤️ for the Blue Archive community</strong>
</div>
