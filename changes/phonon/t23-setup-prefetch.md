# Task: setup and prefetch

- **id:** t23
- **slice:** embed-runtime
- **status:** done

## Acceptance criteria

- [x] `phonon setup` probes RAM and accelerators, writes `os.UserConfigDir()/phonon/config.json`, and returns exit 0 without waiting for a download.
- [x] With a terminal, the prompt offers `gemma2` (default), `qwen3`, and `none`. `qwen3` is marked recommended only when `ModelSpec.Allowed` is true. Without a terminal, `PHONON_MODEL` wins, otherwise `gemma2`.
- [x] Unless the choice is `none`, setup spawns `phonon prefetch --model <id>` with `Setsid: true` and does not wait for it. Empty URL or SHA-256 pins skip the spawn, print `prefetch skipped: artifact digests are not pinned`, and still exit 0.
- [x] `phonon prefetch` holds `<cache>/phonon/models/<id>.lock` with the live PID, writes `<id>.progress`, downloads to `.tmp`, checks SHA-256, and renames into place. A bad digest deletes the temp file and returns an error.
- [x] A daemon that sees a lock whose PID is alive reports `Downloading <model> (<pct>%).` on the status message and does not start a download. `find` and `search` stay available.
- [x] `install.sh` runs `"$dest" setup` after the binary is installed and before `install-agents.sh`.
- [x] `status --json` adds `filesEmbedded`, `chunksEmbedded`, `embedMs`, `accelerator`, and `model`, each omitted when zero or empty.

## Interfaces this task owns

- `Setup` — probe, choose, write config, spawn prefetch.
- `Prefetch` — lock, progress, digest, atomic rename.

## Files

- Create: `internal/embed/setup.go`, `internal/embed/setup_test.go`, `internal/embed/artifacts.go`
- Modify: `internal/cli/cli.go`, `internal/cli/cli_test.go`, `internal/query/query.go`, `internal/daemon/daemon.go`, `internal/daemon/daemon_test.go`, `install.sh`

## Contract

```go
type Config struct {
    Model       string `json:"model"`
    Dims        int    `json:"dims"`
    Accelerator string `json:"accelerator"`
}

type Hardware struct {
    RAMGB     int
    Accel     bool
    AccelName string
}

func Probe() Hardware
func LoadConfig() (Config, error)
func SaveConfig(Config) error
func Choose(h Hardware, model string, tty io.Reader) (string, error)
func SpawnPrefetch(exe, model string) error

type Artifact struct {
    Name   string
    URL    string
    SHA256 string
}

func Prefetch(ctx context.Context, model, cacheDir string, artifacts []Artifact, client *http.Client) error
func DownloadStatus(cacheDir, model string) (active bool, pct int)
```

`config.json` shape is `{"model":"gemma2","dims":256,"accelerator":"auto"}`. `PHONON_MODEL` overrides the file for one process. `Choose` reads one line from `tty` (`1`, `2`, `3`, or a profile id). An empty line is `gemma2`.

`artifacts.go` holds the pinned runtime library, `model.onnx`, `model.onnx_data`, and `tokenizer.json` rows for `gemma2` and `qwen3`. An empty `SHA256` is a programming error and `Prefetch` fails before any request. Tests pass their own `[]Artifact` and an `httptest` server. Production CLI passes the table from `artifacts.go`.

The lock is an exclusive `flock` held until prefetch finishes. `DownloadStatus` treats it as active only while that flock is held. A leftover file whose process has exited does not block a new prefetch. Progress is an integer 0–100 in `<id>.progress`.

Daemon status uses the existing `message` string. While the lock is active, append `Downloading <model> (<pct>%).` The daemon does not call `Prefetch`. Optional JSON fields live on `query.Status` with `omitempty`. This slice leaves `filesEmbedded`, `chunksEmbedded`, and `embedMs` at zero. `accelerator` and `model` come from the config when a backend was not disabled.

`install.sh` invokes `"$dest" setup`. A failed setup prints the error and still leaves the installed binary in place. The script does not wait for prefetch.

## Test plan

`go test -tags notreesitter ./internal/embed ./internal/cli ./internal/daemon`

Cover:

- `Choose` on a 16 GB accelerator offers qwen3 as recommended, and on an 8 GB machine marks it not recommended.
- `Prefetch` against `httptest` writes the lock and progress, rejects a wrong digest, and renames on a matching digest.
- Two `DownloadStatus` calls while the lock PID is alive do not start a second client request.
- `phonon setup --model none` writes `config.json` and does not spawn a process. Inject the spawn function in the test.

## Decisions

| id | action | args | predecessor | guard | bypass |
| --- | --- | --- | --- | --- | --- |

## Notes

Real model URLs belong in `artifacts.go` when the pins are known. Tests never use those URLs. Until those pins exist, `phonon setup` does not spawn prefetch. The weights file name is `model.onnx_data`. The prefetch lock is an exclusive flock held for the download. `PHONON_CONFIG_DIR` and `PHONON_CACHE_DIR` replace the user directories for one process. Detached prefetch failures append to `<cache>/models/<id>.log`. `setup -h` and `prefetch -h` print help. I/O failures use `io_error`; a bad model choice stays `invalid_query`.
