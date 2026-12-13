# Development

Local build, test, and verification workflow for `phonon` (`cmd/phonon`).

## Build and local install

Requires **Go 1.26.12+** (as specified in `go.mod`; `GOTOOLCHAIN=auto` fetches the pinned toolchain automatically if an older Go 1.26 toolchain is installed).

Build and install the default binary (with CGo tree-sitter and `purego` ONNX Runtime support) into `~/.local/bin/phonon`:

```sh
mkdir -p ~/.local/bin
go build -o ~/.local/bin/phonon ./cmd/phonon
```

Build variants:

```sh
# Regex-only symbols (no CGo / no tree-sitter grammar download)
go build -tags notreesitter -o ~/.local/bin/phonon ./cmd/phonon

# Lexical + AST only (omit ONNX Runtime / embeddings)
go build -tags noembed -o ~/.local/bin/phonon ./cmd/phonon

# Minimal standalone binary (neither tree-sitter nor embeddings)
go build -tags "noembed notreesitter" -o ~/.local/bin/phonon ./cmd/phonon
```

If you build into `./bin/phonon` or `./phonon` (`/bin/` and `/phonon` are gitignored), copy it into `~/.local/bin/phonon` and ensure `~/.local/bin` is on your `PATH`.

### Restarting the daemon after a rebuild

`phonon` spawns a resident background daemon per worktree (`<root>/.phonon/daemon.pid`). When replacing the `phonon` binary, stop any running daemon first so the next command starts the updated build:

```sh
kill $(cat .phonon/daemon.pid) 2>/dev/null || pkill -f "phonon daemon"
```

## Manual testing

Run commands from any worktree (or pass `--root <path>`):

```sh
phonon setup --model gemma2 --yes   # configure model and start background prefetch
phonon prefetch --model gemma2      # or wait synchronously for runtime + model download
phonon status
phonon find cli
phonon search "runStatus"
phonon search "verify token" --semantic
phonon define Run
phonon callers Run
phonon map Run
phonon pack Run --tokens 1200 --prune
phonon tokens Run --format ids
phonon tokens Run --format vec --dtype fp16 --json
```

Useful environment overrides for isolated local runs:

- `PHONON_MODEL=gemma2|qwen3|none` — override configured embedding model for the process
- `PHONON_CONFIG_DIR` — override config root (defaults to `os.UserConfigDir()`)
- `PHONON_CACHE_DIR` — override runtime, model, and grammar cache root (defaults to `os.UserCacheDir()`)

## Automated tests

All unit tests run offline (using fake CGo/shared libraries and local `httptest` servers — tests must not hit the network):

```sh
# Default suite (CGo tree-sitter + embeddings)
go test -count=1 -race ./...

# Regex-only suite (useful when CGo tree-sitter static archives aren't compatible with local linker)
go vet -tags notreesitter ./...
go test -count=1 -race -tags notreesitter ./...

# Embeddings disabled suite
go vet -tags "noembed notreesitter" ./...
go test -count=1 -tags "noembed notreesitter" ./...

# Installer self-tests (offline)
bash install.sh --test
bash install-agents.sh --test
```

## Hardware regression harness

[scripts/regress.sh](scripts/regress.sh) runs an end-to-end worktree regression (prefetch, setup, indexing, `vectors.bin`, all CLI queries, `tokens` tensor/ID checks, MCP JSON-RPC, file watcher reuse, clean `SIGTERM` shutdown, and JSON telemetry report):

```sh
# CPU / default host test
bash scripts/regress.sh --model gemma2 --report /tmp/regress.json

# Lexical/AST-only smoke test (offline)
bash scripts/regress.sh --model none

# Require a specific ONNX execution provider and fail on CPU fallback
bash scripts/regress.sh --model gemma2 --require-provider CUDA --report /tmp/regress-cuda.json
```

Flags: `--bin PATH`, `--model gemma2|qwen3|none`, `--cache-dir PATH`, `--report PATH`, `--allow-fallback`, `--require-provider NAME`.

## CI, security & releases

GitHub Actions workflows live in [.github/workflows](.github/workflows):

- [ci.yml](.github/workflows/ci.yml) — unit tests (`notreesitter`, `noembed notreesitter`, CGo `test-treesitter`), `installer` self-test, and CLI/MCP smoke test on `ubuntu-latest` and `macos-latest`.
- [security.yml](.github/workflows/security.yml) — `govulncheck` and CodeQL Go analysis.
- [regression.yml](.github/workflows/regression.yml) — nightly (`04:00 UTC`) and manual (`workflow_dispatch`) regression runs across Docker cgroup RAM/CPU tiers (`ubuntu-latest`), `macos-latest`, and optional self-hosted GPU (`CUDA`, `MIGraphX`) and Intel/Apple Silicon runners.
- [release.yml](.github/workflows/release.yml) — builds native CGo release tarballs (`linux/amd64` on Ubuntu 24.04, `linux/arm64`, `darwin/arm64`, `darwin/amd64`) + `checksums.txt`, scans commits since the previous tag, and publishes categorized changelog notes to the GitHub Release. Pushing a `v*` tag triggers the workflow directly from the tagged commit (creating the release if needed); `release: published` and `workflow_dispatch` activate once `release.yml` is merged into the default branch (`main`). Similarly, the `curl | bash` install URL in [README.md](README.md) reads `install.sh` from `main`, so it continues running the previous source-only installer until `dev` merges into `main`.

Branch workflow: `main` is production, `dev` is active development, and feature/slice PRs target `dev`.
