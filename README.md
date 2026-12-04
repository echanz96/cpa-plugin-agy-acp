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

- CLIProxyAPI with native plugin support (ABI v1). The plugin negotiates its
  JSON schema with the host at `plugin.register`: tested on v8.0.4 (schema 6)
  and compatible with v8.1.14+ (schema 11).
- Go **1.26.10+** to build (matches `go.mod`)
- `agy` installed and logged in (`agy acp --login`), for the accounts you use

## Build

```bash
./build.sh
```

The script produces `agy-acp.so` in the repository root. GitHub releases ship
prebuilt macOS zips containing `agy-acp.dylib` for `arm64` and `amd64`.

## Install

1. Copy the plugin into CLIProxyAPI's platform plugin directory:

   | OS | File name | Directory |
   |---|---|---|
   | macOS | `agy-acp.dylib` | `plugins/darwin/<arch>/` |
   | Linux | `agy-acp.so` | `plugins/linux/<arch>/` |
   | Windows | `agy-acp.dll` | `plugins/windows/<arch>/` |

   The build output is named `agy-acp.so`; on macOS it must be renamed to
   `.dylib`, because the host only discovers `.dylib` files on darwin.

2. Enable plugins and the plugin itself in `config.yaml`. Plugins that are not
   listed under `configs` are skipped:

   ```yaml
   plugins:
     enabled: true
     configs:
       agy-acp:
         enabled: true
   ```

3. Add an auth record in the configured auth dir (`oauth.auth-dir`, usually
   `auths`) so the executor has a provider to route to:

   ```json
   { "type": "agy-acp", "priority": 5 }
   ```

4. If `agy` is not on the host process's PATH (common under launchd/systemd),
   set `AGY_BIN` to its absolute path, e.g.
   `export AGY_BIN="$HOME/.local/bin/agy"`.

5. Restart CLIProxyAPI. Models appear as `agy/<model>` in `/v1/models`.

## Model IDs

| Model ID | Account | agy model |
|---|---|---|
| `agy/gemini-4-neon-high` | default (`~/.gemini`) | `gemini-4-neon-high` |
| `agy/acc-b:gemini-4-neon-high` | `acc-b` | `gemini-4-neon-high` |

Account-prefixed IDs route to `$AGY_HOME/<account>/.gemini` (default
`~/.agy/<account>/.gemini`) — the same layout produced by `agy-multi.sh`.

### Model aliases

Give any model (or account:model) a friendly name. Aliases live in
`$AGY_HOME/aliases.json`:

```json
{ "aliases": { "fast": "acc-b:gemini-4-neon-low", "smart": "gemini-pro-orchestrator" } }
```

Clients then call `agy/fast` / `agy/smart`. Aliases are registered as models at
startup (so they appear in `/v1/models`) and resolved by the executor; edit them
via the admin page or `POST /aliases`, then restart CLIProxyAPI to refresh the
catalog.

| Endpoint | Purpose |
|---|---|
| `GET  /aliases` | current alias map |
| `POST /aliases` `{"alias":"fast","target":"acc-b:gemini-4-neon-low"}` | set |
| `POST /aliases` `{"alias":"fast","delete":true}` | remove |

### Borrowing existing model names (failover pool)

So agy can act as a low-priority failover for names other upstreams already
serve, the plugin advertises these bare IDs (no `agy/` prefix) and maps them to
`gemini-4-hydrogen-low` on the default account:

| Client model | agy model |
|---|---|
| `gemini-3.8-flash` | `gemini-4-hydrogen-low` |
| `gemini-4-hydrogen` | `gemini-4-hydrogen-low` |

Because CLIProxyAPI pools same-named models across providers by priority, a
higher-priority credential (e.g. an API-key upstream) is tried first and agy
only serves when the others fail or cool down. Set the `agy-acp` auth
`priority` lower than those upstreams (e.g. `1`) to keep agy as fallback.
This list is in `builtinLegacyModels` (aliases.go).

## Configuration (environment)

| Variable | Default | Meaning |
|---|---|---|
| `AGY_BIN` | `agy` | path to the agy binary |
| `AGY_HOME` | `$HOME/.agy` | root of per-account dirs |
| `AGY_DISABLE_TELEMETRY` | unset | `1` adds `--disable-telemetry` |
| `AGY_ACP_ADMIN_PORT` | `8765` | standalone admin server port (`0` disables) |
| `AGY_ACP_ADMIN_DISABLE` | unset | `1` disables the admin server |

## Account management

Each account is one `--gemini-dir`: the default account lives in `~/.gemini`,
and named accounts live in `$AGY_HOME/<name>/.gemini` (see `agy-multi.sh`). The
plugin lists them and lets you enable/disable each one. Disabled accounts are
rejected before any `agy` process is spawned.

Because CLIProxyAPI does not reliably deliver plugin **management routes** to
c-shared plugins on some 8.x builds, the plugin ships a small standalone admin
server instead:

| URL | Purpose |
|---|---|
| `http://127.0.0.1:8765/` | HTML page: per-account login state, enabled/disabled, OK/fail counts, last error |
| `GET  /accounts` | JSON account list |
| `POST /accounts/toggle` | body `{"name":"acc-b","enabled":false}` |
| `GET  /accounts/toggle?name=acc-b&enabled=0` | same, for page links |
| `POST /accounts/add` | body `{"name":"acc-b"}` — starts `agy acp --login`, returns `{state,link}` |
| `POST /accounts/login-code` | body `{"name":"acc-b","code":"<code or redirect URL>"}` — completes login |
| `GET  /accounts/login-status?name=acc-b` | login progress (`pending`/`waiting-code`/`running`/`done`/`failed`) |
| `POST /accounts/delete` | body `{"name":"acc-b","confirm":true}` — removes the account dir (default is protected) |

Adding an account runs the same interactive Google flow as `agy acp --login`:
the page shows the auth link, you sign in with the target Google account, then
paste the code (or redirect URL) back. Deleting removes `$AGY_HOME/<name>`
and its persisted state; the default account (`~/.gemini`) cannot be deleted.

**Re-binding / switching accounts**: every row (including `default`) has a
**Re-login** button. It runs the same login flow against that account's
`--gemini-dir`; the existing token is only replaced once the new Google login
completes, so the current account keeps serving until you finish signing in.
Use it to swap the Google account behind `default` or any named account.

It binds loopback only. Toggle state is persisted in
`$AGY_HOME/plugin-state.json`.

The plugin also implements the `management_api` capability (routes
`/v0/management/agy-acp/accounts` and `/v0/management/agy-acp/accounts/toggle`,
plus a `/v0/resource/plugins/agy-acp/accounts` page), so it will appear inside
the CLIProxyAPI dashboard once the host delivers those routes.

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
