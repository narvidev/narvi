---
name: full-fields
description: >-
  Checks a release's notes against its tag. Use when a release is drafted
  and before it is published.
license: Apache-2.0
compatibility: Needs git and a POSIX shell.
metadata:
  author: narvi
  version: "1.0"
allowed-tools: Bash(git:*) Read
---

# Full fields

1. Run [the check script](scripts/check.sh) on the tag: `scripts/check.sh v1.2.0`.
   Check: it exits 0.
2. Compare with [the guide](references/guide.md#notes), [the latest guide](latest.md)
   and [the same guide through a directory symlink](refs/guide.md), against `git log v1.1.0..v1.2.0`.
   Check: every change the log lists is in the notes.

![How a release flows](assets/flow.svg "The flow")

See [the guide][guide], the [open format](https://agentskills.io/specification) and
[the steps above](#full-fields).

`[not a link](nowhere.md)` is code, and so is this block:

```text
[not a link either](../../missing.md)
```

[guide]: <references/guide.md>

## Troubleshooting

- **the check script fails**: run `scripts/check.sh -v v1.2.0` and fix what it names.
