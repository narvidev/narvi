---
name: procedure-command
description: Tags a release. Use when the release branch is green.
---

# Tag a release

1. Read the release checklist and confirm every item is ticked.
   Check: no item is left open.
2. Tag the release with `git tag v1.2.0`.
   Check: `git tag --list v1.2.0` prints it.

## Error recovery

- **an item is open**: close it, or move it to the next release with `gh issue edit`.
