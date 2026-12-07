---
name: strict-no-command
description: Tags a release under the strict profile. Use when the release branch is green.
---

# Tag a release

1. Decide whether this release needs a tag at all.
   Check: the decision is in the release issue.
2. Push the tag with `git push origin v1.2.0`.
   Check: `git ls-remote --tags origin v1.2.0` prints it.

## Error recovery

- **the push is refused**: fetch first with `git fetch origin`, then push again.
