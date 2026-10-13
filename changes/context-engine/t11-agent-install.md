# Task: Agent skill and MCP install

- **id:** t11
- **slice:** agent-install
- **status:** done

## Acceptance criteria

- [x] The installer asks whether agents should use a skill (recommended), MCP, or both. The question is read from the terminal.
- [x] Without a terminal, `CONTEXT_ENGINE_AGENT` and `CONTEXT_ENGINE_HOSTS` make the same choice. Unset means the binary is installed and agent setup is skipped.
- [x] The skill is one `skills/context-engine/SKILL.md`. It tells the agent to run the CLI in the current worktree and to say `message` when it is not `Index ready.`
- [x] The skill is copied to `~/.agents/skills/context-engine/` and linked for Claude Code, Codex, and Pi. An existing real directory is left in place.
- [x] MCP writes a project server that runs the installed binary as `mcp --root <absolute worktree>` for Claude Code, Copilot CLI, Codex, Pi, OpenCode, and Grok. Existing servers in those files stay.
- [x] A JSON file that is not valid JSON is left unchanged.

## Interfaces this task owns

- `AgentSkill` — the shared skill directory and the host links.
- `AgentMCP` — per-worktree stdio registration for one absolute root.

## Test plan

`bash install-agents.sh --test`

`bash -n install.sh`

The engine's `go test ./...` does not cover this shell path.

## Notes

`gh` is not an agent. Copilot CLI is the GitHub host. `gh skill install` needs a published skill repo, so the installer copies the folder.
