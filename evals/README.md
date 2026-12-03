# Review bench

The bench measures a review prompt, model or runtime on fixed cases before it ships, instead of
arguing it (technical plan §21.5; implementation plan, Step 267). This directory holds its cases, its
recorded results and its baselines; `cmd/narvi-eval` runs it, `internal/evalbench` is its harness and
`internal/domain/evalscore` its scoring.

## Two modes

- **Recorded** (`go run ./cmd/narvi-eval recorded`): replays the recorded set under `recorded/`
  through the verdict endpoint's own parsing path (`internal/adapters/inbound/verdictwire`, then
  `reviewpost.ValidateVerdictInput` and `BuildFindings`), scores it and prints one Markdown report. No
  key, no network, no model call. It runs on every pull request. It proves the harness; it measures
  the review only when the set's stamp equals the current values.
- **Live** (not built yet): runs the review on each case against a named model, effort and runtime,
  under a spend ceiling, and stores its outputs as the next recorded set. It is the only source of a
  quality result.

## Files

| Path | What it is |
|---|---|
| `case.schema.json` | JSON Schema of a case file. |
| `cases/<id>.json` | One case: a commit pair of this repository (`base`, `head`, the `fetchRef` that reaches `head`), and the defects this project's reviews confirmed in `base..head`, present at `head`. A `review` case holds at least one defect, a `clean` case none. |
| `prompt-hashes.json` | The hash of every rendered review prompt, from fixed inputs, and their combination. |
| `target.json` | What the bench measures besides the prompts: model, effort, runtime name and version, the runtime extension's lockfile (or `null`), the routing policy version (or `""`). |
| `recorded/set.json` | The recorded set's stamp and the runs it holds (case id, review depth, whether the prompt asked for finding sources). |
| `recorded/<id>/verdict.json` | The verdict payload the reviewer posted, byte for byte. Absent when it posted none. |
| `recorded/<id>/passes.json` | The review passes' outputs. |
| `baselines/*.json` | Stored results; `baselines/baseline.json` is compared with by default. |

The cases come from this repository's own history, never from a customer's code; the case files hold
commit ids, and a run reads the code with git.

## Rules

- **Stamp.** A recorded set carries the prompts' combined hash, the model, the effort, the runtime's
  name and version, the extension lockfile's hash and, for a routed run, the policy version. When any
  of them differs from the current values (`prompt-hashes.json`, `target.json`), every case reads
  "not measured", never "no regression".
- **Matching.** A finding matches a defect when its path equals one of the defect's locations'
  paths (after `./` and `/` are cleaned) and its line is inside that location's range. A finding with
  no line matches nothing. A finding establishes at most one defect as found.
- **Recall** is defects found over defects, in the measured review cases. **Precision** is findings
  matching a defect of their own case over findings, in the measured review and clean cases. Each is
  printed with its denominator, and a zero denominator prints no rate.
- **Measured or not.** A case not run, or run under another stamp, is not measured. A case run whose
  reviewer posted no verdict, or a payload the parsing path refused, is measured: its defects are
  missed and it reports no finding, and the report counts it apart.
- **Baselines** are compared case by case; a case either side did not measure reads "not measured".
- A defect not listed in a case counts against precision when a reviewer finds it, so precision is a
  lower bound. Each case lists the defects its review rounds confirmed in that diff.

## The seed set

No live run exists yet. `recorded/` holds a seed set of hand-written payloads stamped `seed`, and
`baselines/baseline.json` is its result. Replayed, it reads "not measured": it exists to prove the
harness, the parsing path and the report in CI.

## Changing a prompt, the runtime or the target

`internal/evalbench`'s `TestPromptHashes` renders the instruction (`review.RenderTurnPrompt`, light and
deep), the review sub-agents' configuration (`opencode.MergeReviewSubAgentsConfig`), the
already-answered block (`reviewpost.RenderAlreadyAnsweredFacts`) and the automatic re-review prompt,
and fails when `prompt-hashes.json` does not match. Regenerate it with:

```
go test ./internal/evalbench -run TestPromptHashes -update-prompt-hashes
```

`TestTarget_PinsTheRuntimeVersion` fails when the pinned runtime moves and `target.json` does not.
CI's `eval-recorded` job names a pull request that changes either file as needing a live run, on the
job's summary. The job is advisory.

To store a run's result as a baseline: `go run ./cmd/narvi-eval recorded -write-baseline evals/baselines/<name>.json`.
