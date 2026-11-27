# Development

Local build, test, and manual verification workflow for `phonon` (`cmd/phonon`).

## Build and local install

Build and install `phonon` directly to `~/.local/bin/phonon` (the default destination used by `install.sh`):

```sh
mkdir -p ~/.local/bin
go build -o ~/.local/bin/phonon ./cmd/phonon
```

If you already built `./phonon` in the repository root, copy it into place:

```sh
mkdir -p ~/.local/bin
cp ./phonon ~/.local/bin/phonon
```

Alternatively, build into `./bin/phonon` or `./phonon` (`/bin/` and `/phonon` are both gitignored in `.gitignore`):

```sh
go build -o ./bin/phonon ./cmd/phonon
```

To build the regex-only path without cgo/tree-sitter:

```sh
go build -tags notreesitter -o ~/.local/bin/phonon ./cmd/phonon
```

Ensure `~/.local/bin` is on your `PATH`.

## Manual testing

Once `~/.local/bin/phonon` is in place, run commands from any worktree (or pass `--root <path>`):

```sh
phonon status
phonon find cli
phonon search "runStatus"
phonon define Run
phonon callers Run
phonon map
```

### Restarting the daemon after a rebuild

`phonon` spawns a resident background daemon per worktree (`<root>/.phonon/daemon.pid`). When you replace the `phonon` binary with a new build, stop any running daemon first so the next query spawns the updated binary:

```sh
kill $(cat .phonon/daemon.pid) 2>/dev/null || pkill -f "phonon daemon"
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
