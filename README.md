# 🎮 Assets Dumper

<div align="center">

<picture><img src="https://img.shields.io/badge/dynamic/yaml?url=https%3A%2F%2Fba.pokeguy.dev%2Fcom.nexon.bluearchive%2Fversion.txt&query=%24&prefix=v&style=for-the-badge&logo=nexon&label=Global&color=0099ff" alt="Nexon BlueArchive Latest Version" style="visibility:visible;max-width:100%;"></picture><picture><img src="https://img.shields.io/badge/dynamic/yaml?url=https%3A%2F%2Fba.pokeguy.dev%2Fcom.YostarJP.BlueArchive%2Fversion.txt&query=%24&prefix=v&style=for-the-badge&logo=googleplay&label=Yostar&color=7d3cc8" alt="Yostar BlueArchive Latest Version" style="visibility:visible;max-width:100%;"></picture>

<picture><img src="https://img.shields.io/badge/Go-00ADD8?style=for-the-badge&logo=go&logoColor=white" alt="Go" style="visibility:visible;max-width:100%;"></picture>

</div>

## 🚀 Overview

A powerful CLI tool designed to extract and download game assets from Blue Archive servers. This utility simplifies the process of accessing game resources by downloading and organizing them into a structured format for easier analysis and usage.

### ✨ Key Features

- **📊 Version Checking**: Verify game versions before extraction
- **📦 Complete Asset Dump**: Extract all assets from game files
- **⚡ Parallel Downloads**: Accelerate extraction with concurrent processing
- **🔍 Asset Filtering**: Target specific assets using glob patterns
- **🔐 Decryption Support**: Handle encrypted game assets automatically
- **🌍 Multi-Region Support**: Compatible with both Global and Japan game servers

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

Extract assets from a specific game server with optional filtering:

```bash
# Download all assets from global server
go run main.go download --server global --output ./output

# Download only specific assets using glob pattern
go run main.go download --server japan --output ./japan-assets --filter "**/*.png" --max-concurrency 20
```

**Parameters:**
| Flag | Description |
|------|-------------|
| `-s, --server <server>` | Server to download from (global/japan) |
| `-o, --output <path>` | Path to download assets to |
| `-f, --filter <glob>` | Glob pattern to filter assets (default: "**") |
| `-c, --max-concurrency <N>` | Maximum number of concurrent downloads (default: 10) |
| `-v, --verbose` | Enable verbose logging |

### Extracting Encrypted Assets & Battle Databases

Extract encrypted `.zip` archives, `ExcelDB.db`, and standalone SQLCipher battle databases (`LogicEffectDataDBSchema.db`, `LevelSkillDataDBSchema.db`, `SkillVisualEffectDataDBSchema.db`) into deterministic JSON files:

```bash
# Recommended: pass the base64-encoded SQLCipher key via stdin (avoids exposing keys on argv)
printf '%s\n' "$SQLCIPHER_KEY_B64" | ./assets-dumper extract --server japan --input ./TableBundles --output ./extracted --key-stdin

# Backward-compatible flag form (mutually exclusive with --key-stdin)
./assets-dumper x -s global -i ./Preload/TableBundles/LogicEffectDataDBSchema.db -o ./extracted -k "$SQLCIPHER_KEY_B64"
```

**Extract Parameters:**
| Flag | Description |
|------|-------------|
| `-s, --server <server>` | Server schema set (`global` or `japan`) |
| `-i, --input <path>` | Input file or directory containing encrypted assets |
| `-o, --output <path>` | Output directory for extracted JSON files |
| `-k, --key <base64>` | Base64-encoded SQLCipher key (mutually exclusive with `--key-stdin`) |
| `--key-stdin` | Read a single base64-encoded SQLCipher key line from stdin |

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
