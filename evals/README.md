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
| `target.json` | What the bench measures besides the prompts: model and effort (`null` until a live run names them), runtime name and version, the runtime extension's lockfile (or `null`), the routing policy version (or `""`). |
| `recorded/set.json` | The recorded set's source (`live`, or `seed` for hand-written payloads), its stamp, and its runs: case id, the case's hash and head as it ran, review depth, and whether a verdict was posted. |
| `recorded/<id>/verdict.json` | The verdict payload the reviewer posted, byte for byte. Present exactly when the run says a verdict was posted. |
| `recorded/<id>/passes.json` | The review passes' outputs; present for every run, so a missing run directory is refused, never read as "no verdict". |
| `baselines/*.json` | Stored results; `baselines/baseline.json` is compared with by default. |

The cases come from this repository's own history, never from a customer's code; the case files hold
commit ids, and a run reads the code with git.

## Rules

- **Stamp.** A recorded set carries the prompts' combined hash, the model, the effort, the runtime's
  name and version, the extension lockfile's hash and, for a routed run, the policy version. When any
  of them differs from the current values (`prompt-hashes.json`, `target.json`), while `target.json`
  leaves the model or the effort `null`, or when the set is a seed, every case reads "not measured",
  never "no regression".
- **Cases.** Each run carries the hash and head of the case it ran. A run whose case changed since
  (its commits, its defects, any field) reads "not measured"; a new case reads "not run".
- **Parsing.** A payload goes through the verdict endpoint's own path, body cap included
  (`verdictwire.Decode`, 1 MiB). Whether the prompt asked for finding sources is read off the
  current instruction, as the endpoint reads it off the turn's stored prompt.
- **Matching.** A finding matches a defect when its path equals one of the defect's locations'
  paths (after `./` and `/` are cleaned) and its line is inside that location's range. A finding with
  no line matches nothing. A maximum matching pairs findings with defects, each finding establishing
  at most one defect.
- **Recall** is defects found over defects, in the measured review cases. **Precision** is the
  findings the matching kept over all findings, in the measured review and clean cases: a duplicate of
  a finding already credited counts against it. **Clean cases passed** is clean cases whose payload was
  accepted with no finding over the measured clean cases; a refusal or no verdict fails. Each is
  printed with its denominator, and a zero denominator prints no rate.
- **Measured or not.** A case not run, run under another stamp, or whose case changed, is not
  measured. A case run whose reviewer posted no verdict, or a payload the parsing path refused, is
  measured: its defects are missed, it reports no finding, and the report counts it apart.
- **Baselines** are compared case by case; a case either side did not measure reads "not measured".
- A real defect a case does not list counts against precision when a reviewer finds it. Each case
  lists every defect its review rounds confirmed in that diff, to keep that error small.

## The seed set

No live run exists yet. `recorded/` holds a seed set (source `seed`) of hand-written payloads stamped
`seed`, and `baselines/baseline.json` is its result. Replayed, it reads "not measured": it exists to
prove the harness, the parsing path and the report in CI. `TestRunRecorded_CommittedSeed`, in the
required checks job, fails when a seed payload no longer parses, so a contract change (a wire field, a
rule of the parsing path, a case removed) must update the seed set in the same pull request.

## Changing a prompt, the runtime or the target

`internal/evalbench`'s `TestPromptHashes` renders every review prompt from fixed inputs with the
functions production calls: the instruction through `reviewcontext.ComposeReviewTurnPrompt` (light,
deep, with no description, and with no context at all), the review sub-agents' configuration (with and
without a counter-reviewer model), the already-answered, prior-decisions and false-positive blocks, and
the automatic, manual and label re-review prompts composed with all three. It fails when
`prompt-hashes.json` does not match. Regenerate it with:

```
go test ./internal/evalbench -run TestPromptHashes -update-prompt-hashes
```

`narvi-eval` reads the prompts' hash from the committed `prompt-hashes.json` rather than rendering
the prompts itself (that takes the session actor and the runtime's adapter). It can trust the file
because `TestPromptHashes` runs in the required checks job: a stale file cannot reach main.

`TestTarget_PinsTheRuntimeVersion` fails when the pinned runtime moves and `target.json` does not.
CI's `eval-recorded` job names a pull request that changes `prompt-hashes.json`, `target.json`, the
extension lockfile it names, `cases/` or `recorded/` as needing a live run, on the job's summary. The
job is advisory.

To store a run's result as a baseline: `go run ./cmd/narvi-eval recorded -write-baseline evals/baselines/<name>.json`.
