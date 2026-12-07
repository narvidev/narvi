---
name: procedure
description: Publishes a release's notes from its tag. Use when a release tag is pushed.
---

# Publish the release notes

1. Build the notes from the tag with `make notes TAG=v1.2.0`.
   Check: `notes/v1.2.0.md` exists and is not empty.
2. Decide whether the release needs a migration section, from `git log --oneline v1.1.0..v1.2.0`.
   Check: the decision is written at the top of the notes.
3. Publish them:

   ```sh
   gh release edit v1.2.0 --notes-file notes/v1.2.0.md
   ```

   Check: `gh release view v1.2.0` prints the notes.

## Error recovery

| Failure | Fix |
|---|---|
| `make notes` cannot find the tag | Fetch it with `git fetch --tags`, then run `make notes TAG=v1.2.0` again. |
| `gh release edit` is refused | Ask the repository's owner for write access to releases. |
