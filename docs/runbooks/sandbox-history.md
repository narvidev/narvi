# A session's sandboxes, one after the other

Backs no alert: it answers "why did this session start again?" for one
session. Query:
[sandbox-history.sql](../../deploy/observability/queries/sandbox-history.sql).
Technical plan §3.2, §51.5.

## Symptom

A person says their session lost its context, keeps restarting, or was slow
to answer after a pause.

## Confirm

From psql, as a role that can read `sandbox_history` and `sandboxes`, with
the session's id:

```sh
{ printf 'PREPARE sandbox_history(uuid) AS\n'
  sed 's/;[[:space:]]*$//' deploy/observability/queries/sandbox-history.sql
  printf ";\nEXECUTE sandbox_history('%s');\n" "$SESSION_ID"
} | psql "$DATABASE_URL" -v ON_ERROR_STOP=1
```

One row per sandbox gen, oldest first, the live one last:

| `replaced_by` | What happened to that gen |
|---|---|
| `restore` | it died or was stopped, and its snapshot was restored: the agent kept its context |
| `resume` | the provider resumed the same stopped sandbox |
| `rotation` | it was replaced before its lifetime ran out (§35.3) |
| `fresh_lineage` | it died with nothing to restore: the agent's context and any work not pushed were lost, and the next turn opens with a recap (§35.5) |
| `spawn` | it died before any turn ran: nothing was lost |
| `force_respawn` | it was given up on as stuck, in the `status` shown |
| empty | the live gen |

`lived_seconds` runs to its last sign of life, `waited_seconds` from there to
its replacement. A long wait is a session nobody used. `missing_before` counts
gens a release older than migration 000225 replaced without a row.

## Remediation

1. **`force_respawn` more than once, in `spawning`, `connecting` or
   `booting`:** the sandbox does not start.
   [slow-boot-and-spawn.md](slow-boot-and-spawn.md).
2. **`force_respawn` in `ready`:** its connection dropped and never came
   back: the provider's log for that sandbox.
3. **`fresh_lineage`:** `sandbox_fresh_lineage_total` by cause says whether
   it is this session's or everyone's.
4. **`rotation` again and again:** each gen starts too near its end: read
   the lifetime the provider gives.

## Resilience scenario

None in §9.3. Every way a gen is replaced is tested in
`internal/app/sessionactor` (`sandboxhistory_integration_test.go`), the query
among them.
