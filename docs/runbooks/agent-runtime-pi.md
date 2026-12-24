# Making pi the default agent runtime

A routine operator procedure, not a failure: a deployment moves its new
sessions from OpenCode to pi (`docs/TECHNICAL_PLAN.md` §45.3). Two variables
decide, and both need a restart of the control plane.

| Variable | What it does |
|---|---|
| `NARVI_PI_DEFAULT_MODEL` | The `provider/model` a pi turn runs on when it names none. Setting it offers pi: an administrator may then choose pi for one session or one automation. |
| `NARVI_AGENT_RUNTIME_DEFAULT` | The runtime of every new session that names none: `opencode` when unset, or `pi`, which needs the first variable. |

## Do not do this yet on a deployment that reviews pull requests

pi does not run a review yet. With pi the default, the review a mention, a
label or a push asks for is refused when it is sent, on every pull request. A
release's composition pass is the one turn of a review session pi runs.
Reviews reach pi through the review engine (`docs/TECHNICAL_PLAN.md` §45);
until then, keep the default on OpenCode and offer pi beside it.

## Before

1. **The sandbox image carries pi.** Build `deploy/sandbox-image/Dockerfile`
   at the release you run and point `NARVI_SANDBOX_BASE_IMAGE` at it, by
   digest. A pi session on an older image has its turns refused, naming the
   image as what to rebuild.
2. **Keys are stored as provider credentials** (Settings → Secrets). pi reads
   no provider key from a sandbox secret.
3. **Set `NARVI_PI_DEFAULT_MODEL` alone and restart.** Pick a model pi's
   catalogue lists; the control plane refuses to start on another. Nothing
   changes for new sessions.
4. **Ask what pi cannot run.** With the same environment as `serve`:

   ```
   kubectl exec deploy/narvi-control-plane -- /narvi runtime-references
   ```

   It lists every stored model and effort pi cannot run, with its owner, and
   every sandbox secret or automation variable no session receives any more.
   It writes nothing. Have each one changed, then run it again.
5. **Try it.** An administrator starts one session on pi and lets it finish a
   turn that edits a file.

## The change

1. Set `NARVI_AGENT_RUNTIME_DEFAULT=pi` and restart.
2. The control plane refuses to start when `NARVI_REVIEW_MODEL_DEEP` names a
   model pi does not run, or one that does not serve the `high` effort a deep
   review asks for; the message names the variable, the model and why. Two
   cases are only logged, as a warning, since they can be put right while it
   runs: a model added in Settings that is not active, and, with the variable
   unset, a default model that does not serve `high`.
3. Check that a new session reads pi as its runtime.

What was there before does not move. A session keeps the runtime it was
created on, and so does an automation: change an automation's runtime from
its row, or with `PUT /api/automations/{automationID}/runtime`.

## Going back

Set `NARVI_AGENT_RUNTIME_DEFAULT=opencode`, or unset it, and restart. Leave
`NARVI_PI_DEFAULT_MODEL` set: without it pi is no longer offered, a pi session
whose sandbox must start again has its turn refused, and so has a pi
automation its launch.
