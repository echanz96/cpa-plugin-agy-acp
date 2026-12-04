# cpa-plugin-agy-acp

A [CLIProxyAPI](https://github.com/router-for-me/CLIProxyAPI) dynamic plugin
that serves inference through **agy** (Google Antigravity CLI) using the
**Agent Client Protocol** (ACP, JSON-RPC over stdio).

Each request is handled by an `agy acp` subprocess:

```
client ──HTTP(OpenAI)──> CLIProxyAPI ──plugin──> agy acp (stdio JSON-RPC) ──> Antigravity backend
```

The request is **stateless**: every call gets a fresh ACP session built from
the client's full message history. Clients that resend the whole conversation
on each call (the common case) never accumulate stale server-side history.

## Requirements

- CLIProxyAPI **v8.1.14+** (plugin ABI v1, schema v11)
- Go **1.24+** to build
- `agy` installed and logged in (`agy acp --login`), for the accounts you use

## Build

```bash
go mod tidy
go build -buildmode=c-shared -o agy-acp.so .
```

## Install

1. Copy `agy-acp.so` into CLIProxyAPI's `plugins/` directory.
2. Enable plugins in `config.yaml`:

   ```yaml
   plugins:
     enabled: true
     dir: plugins
   ```

3. Add an auth record so the executor has a provider to route to. Create
   `auth/agy-acp.json` in the CLIProxyAPI auth dir:

   ```json
   { "type": "agy-acp", "priority": 5 }
   ```

4. Restart CLIProxyAPI. Models appear as `agy/<model>` in `/v1/models`.

## Model IDs

| Model ID | Account | agy model |
|---|---|---|
| `agy/gemini-4-neon-high` | default (`~/.gemini`) | `gemini-4-neon-high` |
| `agy/acc-b:gemini-4-neon-high` | `acc-b` | `gemini-4-neon-high` |

Account-prefixed IDs route to `$AGY_HOME/<account>/.gemini` (default
`~/.agy/<account>/.gemini`) — the same layout produced by `agy-multi.sh`.

## Configuration (environment)

| Variable | Default | Meaning |
|---|---|---|
| `AGY_BIN` | `agy` | path to the agy binary |
| `AGY_HOME` | `$HOME/.agy` | root of per-account dirs |
| `AGY_DISABLE_TELEMETRY` | unset | `1` adds `--disable-telemetry` |

## How the system prompt works

agy always runs with its own built-in harness prompt (several thousand tokens).
The client's `system` message is sent as `_meta.acp_system_prompt` on
`session/new`, which agy **appends** after its own prompt. It cannot replace or
disable agy's prompt — that is a limitation of agy, not of this plugin.

## Notes

- One `agy acp` process is started per request and torn down afterwards. On
  memory-constrained hosts this trades latency for a clean, isolated session
  per call. A future version may pool processes per account.
- The executor is chat-completions only (OpenAI schema in, OpenAI schema out).
- Tools/function calling are not bridged; agy uses its own tools internally.
