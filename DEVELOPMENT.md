# Development

Local build, test, and manual verification workflow for `ace` (`cmd/context-engine`).

## Build and local install

Build and install `ace` directly to `~/.local/bin/ace` (the default destination used by `install.sh`):

```sh
mkdir -p ~/.local/bin
go build -o ~/.local/bin/ace ./cmd/context-engine
```

If you already built `./ace` in the repository root, copy it into place:

```sh
mkdir -p ~/.local/bin
cp ./ace ~/.local/bin/ace
```

Alternatively, build into `./bin/ace` or `./ace` (`/bin/` and `/ace` are both gitignored in `.gitignore`):

```sh
go build -o ./bin/ace ./cmd/context-engine
```

To build the regex-only path without cgo/tree-sitter:

```sh
go build -tags notreesitter -o ~/.local/bin/ace ./cmd/context-engine
```

Ensure `~/.local/bin` is on your `PATH`.

## Manual testing

Once `~/.local/bin/ace` is in place, run commands from any worktree (or pass `--root <path>`):

```sh
ace status
ace find cli
ace search "runStatus"
ace define Run
ace callers Run
ace map
```

### Restarting the daemon after a rebuild

`ace` spawns a resident background daemon per worktree (`<root>/.context-engine/daemon.pid`). When you replace the `ace` binary with a new build, stop any running daemon first so the next query spawns the updated binary:

```sh
kill $(cat .context-engine/daemon.pid) 2>/dev/null || pkill -f "ace daemon"
```

## Automated tests

Run the default suite (cgo/tree-sitter path):

```sh
go test ./...
```

Run the regex-only suite without tree-sitter:

```sh
go test -tags notreesitter ./...
```
