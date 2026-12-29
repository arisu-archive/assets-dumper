# Contributing

## Prerequisites and setup

1. Install **Go >= 1.25** with a working C compiler (`CGO_ENABLED=1` is required for `go-sqlcipher/v4`).
   - `go.mod` declares `go 1.25.0` for downstream compatibility and `toolchain go1.27.5` for development and CI tooling.
2. Install [Task](https://taskfile.dev/) (`v3.55.0` is used in CI).
3. Configure `GOPRIVATE` for the DAO modules:

   ```sh
   export GOPRIVATE=github.com/arisu-archive/plana-dao,github.com/arisu-archive/arona-dao
   ```

4. Inspect active Go, Task, and a subset of tool versions (`golangci-lint`, `lefthook`, `actionlint`, `editorconfig-checker`, and `pinact`, which may report `unknown` under `go run`; `govulncheck` and `gitleaks` are not checked by `task doctor` — see `Taskfile.yml` for all 7 pinned tool versions):

   ```sh
   task doctor
   ```

5. Install Lefthook Git hooks:

   ```sh
   task hooks:install
   ```

All repository tools (`golangci-lint`, `lefthook`, `govulncheck`, `actionlint`, `gitleaks`, `editorconfig-checker`, `pinact`) are pinned once in `Taskfile.yml` and invoked through `go run ...@version` using a cache-first `GOPROXY`. To use a pre-installed binary instead of `go run`, override its variable on the command line:

```sh
task lint GOLANGCI_LINT=golangci-lint
```

## Common tasks

| Command | Purpose |
|---|---|
| `task fmt` / `task fmt:check` | Format Go files (`gci` + `gofumpt` + `goimports`) or verify formatting without editing |
| `task tidy` / `task mod:check` | Reconcile `go.mod`/`go.sum`, or run `go mod verify` + `go mod tidy -diff` |
| `task lint` | Verify `.golangci.yml` and run linters on default and `integration` builds |
| `task vet` / `task vet:cross` | Run `go vet` on default + `integration` builds, and cross-vet `GOOS=windows CGO_ENABLED=0` |
| `task test:race` / `task test:cover` | Run unit tests with CGO, `-race`, and `-shuffle=on` (plus `-coverpkg=./...` for coverage) |
| `task test:integration` | Run `-tags=integration` tests with CGO and `-race` |
| `task quality` | Run all non-test verification checks (build, vet, fmt, lint, mod, hooks, editorconfig, actions, secrets) |
| `task ci` (or `task check`) | Run `task quality` followed by `task test:race` |
| `task vulncheck` | Run `govulncheck -test ./...` against reachable packages |
| `task build:bin` | Build `./tmp/bin/asset-dumper` with `CGO_ENABLED=1` |

Familiar `Makefile` targets (`make tidy`, `make test`, `make audit`, `make build`, `make run`, `make production/build`) remain available as thin wrappers over `Taskfile.yml`. `make prepare` only creates `./tmp/bin` and does not modify global `go env`.

## Before opening a pull request

1. **Preserve Go 1.25 compatibility**: Keep `go 1.25.0` in `go.mod` and avoid Go 1.26/1.27-only language syntax or standard library additions unless downstream consumers are updated in coordination.
2. **Preserve CLI and SDK boundaries**: Keep the root `main.go` entrypoint, `stdout`/`stderr` separation, and immutable `pkg/*` SDK APIs intact. Do not mutate global `slog.Default()`; within in-repo CLI code pass per-invocation loggers through `internal/logging.WithLogger` so external `pkg/*` callers continue using their own `slog.Default()`.
3. **Keep tool versions and workflow pins aligned**: Pin tool versions only in `Taskfile.yml`, keep `Taskfile.yml` commands working across Linux, macOS, and Windows, and pin every GitHub Action to a full commit SHA with a matching version comment (`task actions:pin:check`).
4. **Preserve required CI check names**: Downstream automation relies on `Run Tests` and `Code Quality` in `.github/workflows/ci.yml`.
5. **Run local verification**: Run `task ci` (and `task vulncheck` when online) before opening a pull request.
6. **Follow Conventional Commits**: Use messages such as `feat(cli): ...`, `fix(packer): ...`, `docs: ...`, or `ci: ...`.

## Git hooks

`task hooks:install` enables Lefthook across five lifecycle stages:

- `pre-commit` (parallel): conflict/whitespace check, >1 MiB staged file guard, `gitleaks` staged secret scan, `.editorconfig` check, staged Go formatting, `go vet`, all linters (`task lint`), `go.mod` check, `.golangci.yml` / `lefthook.yml` validation, and `actionlint` / `pinact` workflow checks.
- `commit-msg`: Conventional Commits format validation (for example, `feat: add command` or `fix(ci): pin workflow`).
- `pre-push` (parallel): full local CI gate (`build`, `fmt:check`, `vet`, `vet:cross`, `lint`, `mod:check`, `hooks:check`, `editorconfig:check`, `actions:lint`, `actions:pin:check`, `secrets:check`, `test:race`).
- `post-merge` / `post-checkout`: runs `go mod download` whenever `go.mod` or `go.sum` changes. A new worktree skips it, and Go downloads modules on demand.

`git commit` is refused while `task lint` finds something. The check runs when a Go file, `go.mod`, `go.sum`, or `.golangci.yml` is staged. It reads the whole working tree, so unfinished work that you did not stage can also stop a commit. Put that work aside with `git stash push --keep-index --include-untracked`, commit, then run `git stash pop`. Merge commits and rebases skip `pre-commit`, and `pre-push` checks them.

## Dependency bumps and releases

- Upstream FlatBuffers and DAO bumps are automated via `.github/workflows/bump.yml` (`repository_dispatch` `bump-flatbuffers` and manual `workflow_dispatch`).
- Release pull requests are prepared manually via `.github/workflows/release-please.yml` (`workflow_dispatch` only, targeting `master`, using `secrets.GITHUB_TOKEN`, with `skip-github-release: true`). `release-please-config.json` sets `"version-file": "main.go"` so Release Please targets `main.go` alongside `.release-please-manifest.json` and `CHANGELOG.md`; because `version-file` updates are not guaranteed on every bump (for example, `main.go` can lag behind `.release-please-manifest.json` on later patch bumps), verify the built binary before every merge. Do not enable automatic tag or GitHub Release publishing until downstream workflows no longer rely on unpinned `@latest` module resolution.

### Manual release PR workflow and first-release checklist

- **Keep the PR open while publishing is deferred**: Re-running `.github/workflows/release-please.yml` updates the existing open release PR in place. Do not merge the release PR until publishing a Git tag is explicitly authorized.
- **Verify CLI `--version` matches `.release-please-manifest.json` before every merge**: Check out the release PR branch, run `make build && ./tmp/bin/asset-dumper --version`, and compare the printed version with the `"."` entry in `.release-please-manifest.json`. If they differ, update `const Version` in `main.go` in that release PR, rebuild with `make build`, and confirm `./tmp/bin/asset-dumper --version` matches `.release-please-manifest.json` before merging.
- **Check CI on token-created PRs**: Because `.github/workflows/release-please.yml` uses the repository's built-in `secrets.GITHUB_TOKEN`, PRs it opens or updates may not automatically trigger GitHub Actions checks. Maintainers must check whether CI needs to be approved or triggered on the PR before merging.
- **First release PR `CHANGELOG.md` cleanup**: Because the repository currently has no Git tags, review the first generated release PR's `CHANGELOG.md` diff before merging and clean up:
  1. Any invalid compare link referencing a non-existent `v0.0.1` tag (for example `compare/v0.0.1...v0.1.0`).
  2. Any duplicate heading (`# Changelog` followed by an extra `## Changelog` inserted by Release Please).
- **Managing `autorelease: pending` after merge**: Because `skip-github-release: true` skips creating tags and GitHub Releases, Release Please leaves the `autorelease: pending` label on a merged release PR:
  - While `autorelease: pending` remains on the merged PR, later manual runs report `prs_created=false` even if a matching tag exists.
  - Do **not** remove `autorelease: pending` until publishing is authorized and the matching Git tag (for example `v0.1.0`) has been created and verified. Removing `autorelease: pending` without the matching tag causes Release Please to re-scan earlier commits and duplicate previous changes into an inflated version bump (for example `0.2.0` instead of `0.1.1`).
  - Once the matching tag is verified and `autorelease: pending` is removed, subsequent runs include only commits after that tag.

See [`ARCHITECTURE.md`](ARCHITECTURE.md) for package boundaries and [`SECURITY.md`](SECURITY.md) for vulnerability reporting.
