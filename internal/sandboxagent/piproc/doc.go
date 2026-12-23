// Package piproc starts pi, the agent runtime that replaces OpenCode
// (technical plan §45.3, D-14), closed, offline and version-checked, and
// talks to it over its RPC protocol on stdio. Its choices are recorded in
// docs/DECISIONS.md.
//
// pi's argv and environment come from piruntime.Args and piruntime.Env,
// pure builders this package never bypasses. What they cannot see, this
// package checks before every spawn:
//
//   - Narvi's instructions file and the command environment file exist,
//     are non-empty, owned by root and readable by the runtime's group
//     only (0440): pi reads an instructions path it cannot open as
//     literal text, and an unreadable command environment file would drop
//     every sandbox secret from the commands pi runs, silently.
//   - Each skill file exists, is a regular file and is root-owned.
//   - The session directory exists and is the runtime user's alone (pi
//     1.8.0 creates it only when it writes the first session file). It
//     lies in the runtime's home, which that user can rearrange, so it is
//     handed over only through a descriptor opened without following a
//     link.
//   - The auth.json pi locks is reset in a directory the runtime's user
//     owns, before every spawn, to {} or, when the session's openai
//     credential is the ChatGPT link, to pi-ai's OAuth entry for
//     openai-codex holding its access token and an empty refresh token
//     (piruntime.AuthFile): never an API key, never a refresh token, and
//     nothing a previous process or command left there.
//   - The agent directory holds exactly what PrepareSlot laid there: when
//     the spawn declares models added in Settings (Config.Models), a
//     models.json holding piruntime.ModelsFile's bytes for them, root's
//     and read-only, which pi reads at start (technical plan §45.3); when
//     the process is given MCP servers (Config.MCPFile), an mcp.json
//     holding piruntime.MCP's bytes, root's, readable by the runtime's
//     group alone (0440) since it may hold a sandbox secret's value,
//     which Narvi's MCP loader reads at start; and nothing else pi would
//     read as configuration.
//   - pi's own HOME is recreated empty, root-owned and read-only: Node
//     loads modules pi requires by bare name from ~/.node_modules, so pi
//     never runs with the runtime's home, which the commands get back from
//     the command environment file. Its TMPDIR is recreated empty too, the
//     runtime user's since pi writes temporary files there, and the code
//     caches pi would keep (Node's compile cache, jiti's transpiled
//     modules) are off: whatever pi writes, a command can rewrite.
//   - Node's and pi's versions equal the pin (piruntime.Pin), each run
//     under the closed environment and bounded.
//
// Sandbox secrets reach the commands pi runs through WriteCommandEnv's
// file, which BASH_ENV names, and never pi's own process. A model and its
// effort are selected through RPC and confirmed with get_state
// (Process.SetModel), never with --model. A rotation is Stop, which
// returns only once pi has exited, then Spawn on the same session id. Stop
// always lets pi's SIGTERM handler run for the stop grace: pi starts each
// command detached and only that handler kills their process groups; a
// command that left its group survives it.
//
// Every process starts through supervisor.Supervisor.Spawn, in its own
// process group. Nothing calls this package from a turn yet: the pi
// adapter will (technical plan §45.3).
package piproc
