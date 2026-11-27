# Query API

The query API is the only surface the CLI and the MCP server use. Both front doors talk to the daemon over a Unix socket. Neither one indexes the worktree itself.

Related: [overview](../design.md), [fuzzy finder](03-fuzzy.md), [content search](04-search.md), [symbol graph](05-symbols.md).

## Process

```mermaid
flowchart LR
  CLI[CLI subcommand]
  MCP[mcp subcommand]
  Sock[Unix socket]
  Daemon[daemon]
  Query[Query API]

  CLI --> Sock
  MCP --> Sock
  Sock --> Daemon
  Daemon --> Query
```

The socket path is `<root>/.phonon/daemon.sock`, mode `0600`. A pid file (`daemon.pid`) and debug log (`daemon.log`) sit next to it. The daemon binds that path only. It does not listen on TCP.

`phonon <cmd> --root PATH` connects to the socket. When the socket is absent, the CLI spawns `phonon daemon --root PATH` in its own session and waits up to 2 seconds for the socket. `find` then waits until the file list is published. `search` waits until the phase is `symbols` or `ready`, unless `--partial` is set. `define`, `callers`, and `map` wait until the phase is `symbols` or `ready`, then return immediately. Until the phase is `ready` those three set `partial` true. The wait cap is 30 seconds. Past that the API returns `not_ready`.

## Operations

| Operation | Reads | Waits for |
|---|---|---|
| `Status` | indexer counters | nothing |
| `Find` | fuzzy finder | file list |
| `Search` | content search | `symbols` or `ready`, or `indexing` when partial |
| `Define` | symbol graph | `symbols` or `ready`. Result stays partial until `ready` |
| `Callers` | symbol graph | `symbols` or `ready`. Result stays partial until `ready` |
| `Map` | symbol graph | `symbols` or `ready`. Result stays partial until `ready` |

`Find` scopes are `path`, `symbol`, and `both`. `Callers` directions are `in` and `out`. Limits match the component specs: find default 50 cap 200, search default 200 files and 50 hits per file, callers depth default 1 cap 2, map budget default 1024 cap 8192.

An empty find query returns the first paths in order. An empty search, define, callers, or map query returns an empty success, not an error.

## Socket format

The daemon socket is length-prefixed JSON. The CLI and the MCP server are the only readers of that frame. An agent reads the [TOON](https://toonformat.dev/) rendering in [Agent output](#agent-output).

One JSON object per request, framed by a 4-byte big-endian length and then the payload. The response uses the same frame. The maximum payload is 4 MiB. A larger response is cut by the query caps before framing, so a hit list cannot exceed the cap.

Request fields:

```json
{"op":"search","query":"hmac","regex":false,"case":false,"word":false,"glob":"","limit":50,"per_file":20,"direction":"in","depth":1,"budget":1024,"scope":"path","path":"","line":0,"partial":false}
```

`op` is `status`, `find`, `search`, `define`, `callers`, or `map`. Fields the operation does not use are ignored on the socket. The CLI does not ignore unknown flags. See [Agent output](#agent-output).

Success:

```json
{"ok":true,"partial":false,"scanned":false,"truncated":false,"hits":[],"symbols":[],"edges":[],"ambiguous":[],"text":"","status":{"phase":"ready","message":"Index ready.","filesListed":0,"filesIndexed":0,"filesSymbolled":0,"grammar":"","walkMs":1,"trigramMs":2,"symbolMs":3,"saveMs":1,"indexBytes":4096}}
```

`status.message` is the line defined in the [indexer](01-indexer.md). `status` also exposes optional telemetry fields (`loadMs`, `walkMs`, `trigramMs`, `symbolMs`, `saveMs`, `indexBytes`, `errors`) omitted when zero in JSON output (`phonon status --json`). `partial` on the response is true when the operation's data is incomplete: search while trigrams are still being written, or define, callers, and map while the symbol pass is still running. A search issued at phase `symbols` has `partial: false` even though symbols are unfinished.

Failure:

```json
{"ok":false,"error":{"code":"invalid_query","message":"unterminated pattern"}}
```

| Code | When |
|---|---|
| `invalid_query` | Bad regexp, bad glob, limit below 1, depth above 2, or a path with `..` |
| `not_ready` | The wait cap expired and `partial` was false |
| `root_missing` | The root is not a directory |
| `cancelled` | The client closed the connection |
| `ambiguous` | Not used on the wire. Several `define` or `callers` matches return `ok: true` with `ambiguous` filled and `edges` empty |

`callers` accepts a name. When more than one symbol has that name, the response lists them in `ambiguous`. A follow-up request with `path` and `line` selects one symbol. `path` must be a relative slash path inside the root.

## Agent output

The CLI stdout and the MCP tool-result text follow [AXI](https://axi.md/). Both render the socket object as [TOON](https://toonformat.dev/). MCP's JSON-RPC envelope stays JSON, because that is the MCP protocol. The text inside the tool result is the same TOON the CLI prints. `--json` prints the socket success or failure object with no length frame, for scripts.

Running `phonon` with no subcommand prints live status, not help. It spawns the daemon when the socket is absent, the same way a query does.

```text
bin: ~/bin/phonon
description: Index one worktree and answer path, content, and symbol queries.
phase: symbols
message: Search ready. Symbols 120/5000.
partial: true
help[3]:
  Run `phonon find <query>`
  Run `phonon search <query>`
  Run `phonon --help`
```

Every successful query starts with `phase`, `message`, and `partial`. `message` is the indexer line. While `message` is not `Index ready.`, the model tells the user that sentence before using the hits. A list names its length, including zero:

```text
phase: symbols
message: Search ready. Symbols 120/5000.
partial: false
count: 2
truncated: false
hits[2]{path,line,def,mid}:
  src/auth.go,40,true,hmac.Equal
  src/sign.go,12,false,hmac.Equal
help[1]:
  Run `phonon define hmac.Equal`
```

```text
phase: ready
message: Index ready.
partial: false
count: 0
hits[0]:
help[1]:
  Run `phonon search <query> --glob <pattern>`
```

Default columns stay at four or fewer. Further fields wait for `--fields`, or for `--full`, which also returns an unabridged match line. A snippet cut by the rune budget ends with ` (truncated, N runes, use --full)`.

| Command | Default columns | `--full` or `--fields` adds |
|---|---|---|
| `find` | `path`, `kind`, `line` | `score` |
| `search` | `path`, `line`, `def`, `mid` | `pre`, `post`, `symbol` |
| `define` | `path`, `line`, `kind`, `sig` | `name` |
| `callers` | `path`, `line`, `name` | `depth` |
| `map` | `lines[N]`, one signature per row | `--fields` (`path`, `line`, `kind`, `name`, `sig`) or larger `--tokens` |

`help[N]` suggests the next command and leaves placeholders such as `<name>` and `<path>`. It does not invent an identifier from the hits.

Several matches for `callers` or `define` set `count` to 0 and fill `ambiguous` instead of guessing:

```text
phase: ready
message: Index ready.
partial: false
count: 0
ambiguous[2]{path,line,kind,name}:
  src/a.go,10,func,Equal
  src/b.go,4,method,Equal
help[1]:
  Run `phonon callers Equal --path <path> --line <line>`
```

Errors are TOON on stdout. The command never prompts.

```text
ok: false
error: invalid_query
message: unterminated pattern
```

| Exit | When |
|---|---|
| 0 | Success, including `count: 0` |
| 1 | `invalid_query`, `not_ready`, `root_missing`, `cancelled`, or the daemon did not start |
| 2 | Unknown command or unknown flag |

`--help` on a command prints a short flag list and does not query. An unknown flag exits 2. It is not ignored.

## CLI

```text
phonon [--root PATH]
phonon daemon --root PATH
phonon find QUERY [--root PATH] [--scope path|symbol|both] [--limit N] [--fields LIST] [--json]
phonon search QUERY [--root PATH] [--regex] [--case] [--word] [--glob PATTERN] [--partial] [--full] [--fields LIST] [--json]
phonon define NAME [--root PATH] [--partial] [--fields LIST] [--json]
phonon callers NAME [--root PATH] [--out] [--depth N] [--path REL] [--line N] [--fields LIST] [--json]
phonon map [QUERY] [--root PATH] [--tokens N] [--fields LIST] [--json]
phonon status [--root PATH] [--json]
phonon mcp --root PATH
```

`--root` defaults to the current directory.

## MCP

`phonon mcp --root PATH` speaks MCP on stdio and forwards each tool call to the socket. Required methods are `initialize`, `tools/list`, and `tools/call`. The server also advertises the logging capability and sends `notifications/message`. Other MCP methods return a method-not-found error.

Tools: `find`, `search_text`, `define`, `callers`, `map`, `status`. Arguments match the socket fields, plus `full` and `fields`. `search_text` is the `search` operation. `callers` takes `direction` of `in` or `out`. The tool result is a text content block containing the TOON above. A socket failure is a tool error whose text is the error TOON, with the same `error` code.

`initialize` returns this instruction: when `message` is not `Index ready.`, tell the user that sentence before using the hits. The server also sends `notifications/message` at level `info` on each phase change, and at level `warning` when a grammar download fails. The notification text is `message`. A host that did not enable logging still receives the line in the next tool result.

```mermaid
sequenceDiagram
  participant Agent
  participant MCP as mcp stdio
  participant Query as Query API

  Query-->>MCP: phase changes to symbols
  MCP-->>Agent: notifications/message
  Agent->>MCP: tools/call search_text
  MCP->>Query: Search
  Query-->>MCP: socket JSON
  MCP-->>Agent: TOON text
  Note over Agent: model repeats message until the index is ready
```

The MCP process exits when stdio closes. The daemon keeps running.

## Failure behavior

- A client disconnect during a search stops the workers for that request. The daemon stays up.
- A second CLI process may share the daemon. Requests run concurrently. The store snapshot pointer isolates them from an incremental swap.
- When the pid file exists and the socket does not, the CLI removes the stale pid file and starts a daemon. When the socket is in use by a live process, the CLI attaches.
- The daemon shuts down on SIGINT and SIGTERM, flushes a snapshot if the phase is `symbols` or `ready`, and unlinks the socket.

## Tests

- A client request with a `..` path returns `invalid_query` and does not read outside the root.
- Two concurrent `find` calls during an incremental swap both return without data races. The test runs under the race detector.
- `search` before the file list is published waits, and with a cancelled context returns `cancelled`.
- MCP `tools/list` returns the six tool names. `tools/call` on `find` returns TOON whose `hits` columns are `path`, `kind`, and `line`, matching the CLI stdout for the same fixture. `--json` on that CLI command returns the socket object.
- An empty search prints `count: 0` and `hits[0]:` and exits 0.
- An unknown flag exits 2 and prints `error: unknown_flag` on stdout.
- A tool call during phase `symbols` includes `message` starting with `Search ready. Symbols`. A phase change emits one `notifications/message` with that text.
