---
name: procedure-vague-fix
description: Tags a release. Use when the release branch is green.
---

# Tag a release

1. Tag the release with `git tag v1.2.0`.
   Check: `git tag --list v1.2.0` prints it.
2. Push the tag with `git push origin v1.2.0`.
   Check: `git ls-remote --tags origin v1.2.0` prints it.

## Troubleshooting

| Failure | Fix |
|---|---|
| the push is refused | Try again. |
