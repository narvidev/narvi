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
- **Live** (`go run ./cmd/narvi-eval live -ceiling-usd N -out DIR`; this build holds one executor,
  for OpenCode, which runs each review case read-only on the pinned binary, its verdict caught on
  loopback (`internal/evalbench/opencodelive`), and refuses a target on any other runtime): runs the review on each case against a named
  model, effort and runtime, one case at a time in case-id order, under a spend ceiling it is always
  given (no default; above zero, at most 25 USD), and stores its outputs as the next recorded set. It
  is the only source of a quality result. CI's `eval-live` workflow runs it and keeps its set as an
  artifact a person imports and commits ("Running a live run" below); run by hand, with no workflow
  run named, it writes the report only. No live run is made on this repository (the owner's
  decision of 2026-12-17, `docs/DECISIONS.md`): the workflow stays dormant here, and the recorded set
  stays the seed set.
  What a run spends is what the runtime reports, step by step; a model call a stop cuts short may
  report no step, so the provider's own usage bounds a run's spend from above.

## Files

| Path | What it is |
|---|---|
| `case.schema.json` | JSON Schema of a case file. |
| `cases/<id>.json` | One case: a commit pair of this repository (`base`, `head`, the `fetchRef` that reaches `head`, always a merged pull request's ref or `main`, since CI's fast-checks job, which the required checks job needs, fetches it and an open pull request can be force-pushed out from under it), the triage signals of its full diff (`triage`), and the defects this project's reviews confirmed in `base..head`, present at `head`, each with the commit that fixed it (or `null` while it is still on main). A `review` case holds at least one defect, a `clean` case none. |
| `prompt-hashes.json` | The hash of every rendered review prompt, from fixed inputs, of what a live review on OpenCode reads besides its prompt (`live-opencode-profile`: the read-only overlay and the request tool's name, description and schema), and their combination. |
| `target.json` | What the bench measures besides the prompts, per depth as production resolves it (`reviewtriage.ModelAndEffort`): the light path's model and effort, the deep path's model, effort (`high`, pinned by a test) and counter-reviewer model (`none` when no model is pinned, production's case for a human-authored pull request or a single-provider deployment), each `null` until a live run names it; the runtime's name and version; the runtime extension's lockfile (or `null`); the routing policy version (or `""`). |
| `recorded/set.json` | The recorded set's source (`live`, or `seed` for hand-written payloads), its stamp, and its runs: case id, the case's hash and head as it ran, the review depth with the model, effort and counter-reviewer model that ran at it (which must be the stamp's for that depth), and whether a verdict was posted. A live set also carries its `live` block (`/contracts`' `BenchLiveRun`), refused on a seed: the workflow run and commit, the ceiling, what the run spent before and after its stop, why it stopped, and every case it did not measure with the reason; such a case leaves no run and reads "not run". |
| `recorded/<id>/verdict.json` | The verdict payload the reviewer posted, byte for byte. Present exactly when the run says a verdict was posted. |
| `recorded/<id>/passes.json` | The review passes' outputs; present for every run, so a missing run directory is refused, never read as "no verdict". |
| `baselines/*.json` | Stored results; `baselines/baseline.json` is compared with by default. |

The cases come from this repository's own history, never from a customer's code; the case files hold
commit ids, and a run reads the code with git. A clean case is a small mechanical change where a defect
is implausible (a rename, a moved constant, a dependency bump with its `go.sum`, a test-only fix), read
for a promise its code does not keep: four pull requests whose review recorded zero findings held such
a gap in turn, and the one still in the set when it was found (#83) became a review case.

## Rules

- **Stamp.** A recorded set carries the prompts' combined hash, the model, the effort, the runtime's
  name and version, the extension lockfile's hash and, for a routed run, the policy version. When any
  of them differs from the current values (`prompt-hashes.json`, `target.json`), while `target.json`
  leaves the model or the effort `null`, or when the set is a seed, every case reads "not measured",
  never "no regression".
- **Cases.** Each run carries the hash and head of the case it ran. A run whose case changed since
  (its commits, its defects, any field but the triage signals) reads "not measured"; a new case reads
  "not run".
- **Depth.** A case's `triage` signals are what production's parsers read off its full diff
  (`git diff base...head`): at least one changed path, every file's lines under a changed path, the
  additions and deletions their sums, and the diff no longer than production reads (4 MiB) before
  cutting it. `make eval-triage` recomputes them from the diff, every diff option a git
  configuration could change pinned, and fails on a difference, a diff past the cap, no case, or a
  commit it cannot read (`EVAL_TRIAGE_UPDATE=1 make eval-triage` rewrites them). The required checks
  job runs it with the full history and every case's pull-request ref fetched, so a parser change or
  a hand edit cannot merge with a stale signal. Replay recomputes each case's depth with the current
  `reviewtriage.Decide` over those signals, under the default configuration and size exclusions a
  repository with no settings gets. A run at another depth ran another model, effort and set of
  passes than the current code would, and reads "not measured". The signals are left out of the case
  hash: a parser change moves only the cases whose depth moves.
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
- **Baselines** are compared case by case, each bound to the case's hash: a case either side did not
  measure, or whose version changed since the baseline, reads "not measured". A measured comparison
  shows both sides' outcomes and depths and, for a clean case, whether it passed, so a case that went
  from accepted to refused or to no verdict, or from light to deep, is never read as unchanged.
- A real defect a case does not list counts against precision when a reviewer finds it. Each case
  lists every defect its review rounds confirmed in that diff, to keep that error small.

## The seed set

`recorded/` holds a seed set (source `seed`) of hand-written payloads stamped `seed`, and
`baselines/baseline.json` is its result. On this repository it stays the seed set, since no live run
is made here (below). Replayed, it reads "not measured": it exists to prove the harness, the parsing
path and the report in CI.
`TestRunRecorded_CommittedSet`, in the required checks job, fails when a seed payload no longer
parses or a seed reads as measured, so a contract change (a wire field, a rule of the parsing path, a
case removed) must update the seed set in the same pull request. A live set replaces the seed set
whole, and the baseline written from it replaces the seed's. The same test then holds the live set to
its own rule: it measures exactly when its stamp equals the current values, and a refused payload, a
case changed since the run or a stamp a later change moved reads as the replay reads it, never as a
failure, since only a new live run could change it. Where it came from is the provenance check's
(below). Every file of a set is read with its keys matched exactly: a key named twice, or one that
names a field only by case folding (`Source`, `ſource`), is refused, so no reader takes a set for a
seed that the replay measures as live.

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

`TestTarget_PinsTheRuntimeVersion` fails when the pinned runtime moves and `target.json` does not,
when `target.json`'s deep effort is not the one production forces, and when either branch of
`reviewtriage.ModelAndEffort` changes what the target's per-depth names stand for.
CI's `eval-recorded` job names on its summary what a pull request changes that a recorded result is
bound to, reading the recorded set's source: `prompt-hashes.json`, `target.json`, the extension
lockfile it names, or reviewtriage's `costbudget.go` and `modeleffort.go`, the cost-budget server, and
what a live run's recorder and request tool answer, which change the review without moving a depth or
a prompt hash (a live run is needed); the rest of
`internal/domain/reviewtriage/` outside its tests (only the cases whose recomputed depth moves); `cases/` (the changed cases, under a live set);
`recorded/` (a new recorded set; a live one is checked against the run that produced it, below). The
job is advisory.

To store a run's result as a baseline: `go run ./cmd/narvi-eval recorded -write-baseline evals/baselines/<name>.json`.

## Running a live run

**Not on this repository.** No live run is made here, and neither key below is kept as its secret
(the owner's decision of 2026-12-17, `docs/DECISIONS.md`): this is the project's repository, not a
deployment's, and the project holds no provider account for evaluations. The mechanism stays in the
code, dormant: without the keys the `eval-live` workflow says so in a notice and passes, and this
repository keeps no `eval-live` label. This section describes what a deployment that brings its own
keys and its own copy of the workflow would run; "the repository" below is the one the workflow runs
in.

**Before the first run**, the repository needs the CI secrets `LIVE_ANTHROPIC_API_KEY` and
`LIVE_OPENAI_API_KEY` (the ones `pi-live` uses): `target.json` names a model of each provider, and the
executor refuses a run missing a key. Without both, the workflow says so in a notice and passes.

**Starting it.** Add the `eval-live` label to an open pull request whose branch is in the
repository: the run measures its head, every case, at the default ceiling of 10 USD. A fork's pull
request never runs it, labelled or not, nor does a closed one, and it never runs on
`pull_request_target`. To run again, remove the label and add
it back: the workflow changes no label. Or start it by hand on any branch, naming the ceiling and the
cases:

```
gh workflow run eval-live.yml --ref <branch> -f ceiling-usd=25 -f cases=<id>,<id>
```

**What bounds it.** The ceiling (above 0, at most 25 USD, the command having no default of its own),
spent case by case in case-id order, one case at a time; production's `TurnDeadline` per case; the
run's own deadline, `EvalLiveRunDeadline` (320 minutes), under the job's timeout (350). One live run
runs in the repository at a time: another waits, a newer one waiting replaces an older one that has
not started, and a run that started is never cancelled for another. At 10 USD a full run may stop
before the last cases in id order: give the first full run 25 USD.

**What the keys reach.** The key check and the live run step alone; `narvi-eval` runs with `PATH`,
`HOME` and the two keys and nothing else of the job's; OpenCode gets an environment built from
nothing, each key under the name it reads. The job holds `contents: read` and no GitHub token in any
step, and the checkout keeps no credential. Each case runs read-only (below). Before anything is
written, every verdict, pass output, executor error and the report are scanned for both keys: a hit
drops that case's outputs and fails the job. A public repository's artifact is public too.

**What it leaves.** The report, on the job's summary; and the directory the run wrote (the set under
`recorded/` and `report.md`) as the artifact `eval-live-set`, kept 90 days (a re-run replaces it). It
posts no comment, changes no label and pushes nothing. Its job fails only when the bench itself fails:
a request it refuses, the executor failing on every case it ran, a credential in an output; never on
a regression.

**Importing its set.** From a checkout of the pull request whose head the run measured (after a
dispatch on `main`, a branch of its own from that commit), with `gh` signed in:

```
make eval-live-import RUN=<the run's id>
```

It reads GitHub's record of the run and downloads its artifact from the repository `go.mod` names
(never one `gh` would resolve from the checkout), and runs `narvi-eval live import`, which replaces
`recorded/` only when the run vouches for the set (a completed run of
`.github/workflows/eval-live.yml` in that repository, on its own branches, started by a dispatch or
the label, on the commit the set names), the set's stamp equals the current values, and the set holds
exactly a recorded set's files; it copies them byte for byte. Commit `recorded/` into that pull
request, and, when you accept the result, the baseline written from it:
`go run ./cmd/narvi-eval recorded -write-baseline evals/baselines/baseline.json`. In a copy whose
`go.mod` still names this repository, the target reads this repository, where no run exists: there,
run the target's two `gh` calls against the copy by hand, then `narvi-eval live import` with `-repo`
naming the copy.

**Its provenance.** When a pull request changes `recorded/`, CI's `eval-recorded` job asks
`narvi-eval live run-id` whether the set is live and which run produced it, reading the set as the
replay does (a set that does not load fails the step). For a live set it reads GitHub's record of that
run and downloads its artifact from the job's repository (its `actions: read`), and `narvi-eval live
verify` fails unless the run vouches for the set as the import checks it and the committed files are
the artifact's, byte for byte, no file more or less. The check is advisory, like the job, until the
bench becomes blocking.

**How a review case runs.** Read-only, on the pinned OpenCode: production's review prompt, byte for
byte, with its sub-agents, under a profile that allows reading the case's tree and nothing else (no
shell, no edit, no web), the verdict posted through the bench's one tool to a recorder on loopback, the
cost-budget read answered there too. It differs from production's review in what it reads: `git
diff base...head` with the options `make eval-triage` pins, rather than GitHub's diff; no pull request
description and no stack, since a case is a commit pair; a tree exported from the head's objects, in
a repository of its own holding one empty commit, never the case's history; no shell. A head holding
OpenCode's own configuration is not run (`runtime_config`). Review cases on pi, and plan, build and
skill cases, wait for the review engine and the workflow host (`docs/IMPLEMENTATION_PLAN.md`, row 267).

## Linting skills

`narvi-eval skills lint [-config FILE] [-format text|json|sarif] PATH [PATH ...]` lints every Agent Skill
(a directory holding a `SKILL.md`) found under each `PATH`, all of them together (technical plan
§46.3; `internal/domain/skilllint` holds the rules). It prints a report for a person, `/contracts`'
`SkillLintReport` (`json`) or SARIF 2.1.0 (`sarif`), the same bytes for the same files, every path
relative to the working directory, and exits non-zero when an error is not suppressed.

- **Errors**: the open format (the frontmatter parses; `name` is 1 to 64 characters of `a-z`, `0-9`
  and single inner hyphens and equals its directory's name; `description` 1 to 1024 characters;
  `compatibility` at most 500; `metadata` maps strings to strings; `license` and `allowed-tools` are
  strings), the links (a link or image in the body is relative, never through `..`, never through
  a symlink that leaves the skill's directory, and names a file the directory holds; a symlink in
  the directory that leaves it fails even unlinked), and the set budget.
- **Warnings**: a field the open format does not define, and the budgets it only recommends: 100
  estimated tokens for a name and description, 500 lines and 5000 estimated tokens for a body.
- **Tokens** are estimated, `ceil(UTF-8 bytes / 4)`, tied to no model's tokenizer.
- **The set budget** bounds the names and descriptions of every skill linted together, which every
  session loads: 1500 estimated tokens unless the configuration raises it.
- **Procedures**, by a written convention, and only in a skill that holds one: a procedure is a
  numbered list of at least two steps. Each step holds a line starting `Check:` saying how to check
  it before the next (`procedure/check`) and names a command, in a code span or a fenced block
  (`procedure/command`). The skill has a recovery section, a heading titled "Error recovery" or
  "Troubleshooting" holding a `Failure | Fix` table or a list of `- **failure**: fix`
  (`procedure/recovery`), and no fix in it is empty, or says "try again", "re-run it", "check the
  logs" or a close variant without naming a command (`procedure/vague-fix`). Each is a warning;
  `internal/domain/skilllint`'s package documentation lists the variants and how a list is read.
  Whether a step has a single objective is not checked: no rule can decide it.
- **The strict profile**, for each skill `strictSkills` names: a missing `Check:`, a missing
  recovery section and a vague fix become errors (a step naming no command stays a warning, since a
  step may decide rather than act), and the skill must have a contract (`contract/missing`).
- **A skill's contract** is `SKILL.contract.json` beside its `SKILL.md`, `/contracts`'
  `SkillContract`: the outputs the skill must produce and the tools it requires or forbids once it
  is activated, each list optional and every entry an identifier, never prose. A contract that does
  not parse, holds another field, lists an entry twice, both requires and forbids a tool, or declares
  nothing is an error under either profile (`contract/invalid`):

  ```json
  {"outputs": ["release-notes"], "requires": ["bash"], "forbids": ["github_create_issue"]}
  ```

The configuration is `.narvi/skill-lint.json` in the working directory, when it exists, or the file
`-config` names; a key it does not define is refused:

```json
{
  "setBudgetEstimatedTokens": 1500,
  "disabledRules": {"budget/body-lines": "the written reason"},
  "strictSkills": ["release-notes"]
}
```

A name in `strictSkills` that no skill linted carries is reported on the configuration file as a
warning (`config/strict-skills`): a typo would otherwise leave a skill unchecked, and one skill may
still be linted alone under its repository's configuration.

A rule is disabled only with a written reason, and its findings are still reported, as suppressed,
and never fail the run: in the JSON report a finding keeps its severity and carries the reason in
`suppressed.reason`; in SARIF it keeps its level and carries an external suppression whose
justification is the reason. `budget/set` is never disabled, only raised, by a reviewed pull request. A
repository runs the linter from its root after
`go install github.com/narvidev/narvi/cmd/narvi-eval@<version>`. `make lint-skills` runs it on the
passing fixtures under `cmd/narvi-eval/testdata/skilllint/`, in CI's advisory `lint-skills` job.
