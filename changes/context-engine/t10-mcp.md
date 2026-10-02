# Task: Stdio MCP with TOON tool results

- **id:** t10
- **slice:** mcp
- **status:** done

## Acceptance criteria

- [x]  `context-engine mcp` speaks MCP on stdio and forwards each tool call to the daemon socket.
- [x]  Required methods are `initialize`, `tools/list`, and `tools/call`. Other methods return method-not-found.
- [x]  Tools are `find`, `search_text`, `define`, `callers`, `map`, and `status`. The tool-result text is the same TOON the CLI prints. The JSON-RPC envelope stays JSON.
- [x]  `initialize` tells the model to say `message` when it is not `Index ready.`
- [x]  A phase change emits `notifications/message` at info. A grammar failure emits warning. The next tool result still includes `message` when the host ignores logging.
- [x]  The MCP process exits when stdio closes. The daemon keeps running.
- [x]  A socket failure is a tool error whose text is the error TOON.

## Interfaces this task owns

- `MCPServer` — stdio session, tool list, and TOON tool results.

## Test plan

`go test ./...`

`tools/list` returns the six names. `tools/call` on `find` matches CLI columns `path`, `kind`, and `line`. A call during phase `symbols` includes `message` starting with `Search ready. Symbols`, and one phase change emits one notification. Spec: [docs/design/06-query-api.md](../../docs/design/06-query-api.md).

## Notes

Depends on find, search, and symbols. This slice adds no index behavior.
