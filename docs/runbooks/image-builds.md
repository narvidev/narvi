# Image builds failing in a streak

Backs alert: `ImageBuildFailureStreakAny`
(`deploy/observability/alerts/reliability.json`), Step 26's streak alert.
Dashboard: [sandbox-lifecycle.json](../../deploy/observability/dashboards/sandbox-lifecycle.json)
(the image build panels).

## Symptom

Sessions that should start from a prebuilt image (§19) boot slowly, every
time, on the same repository or Environment. Nothing fails outright: the
background builder keeps retrying the build, on a backoff, and sessions
boot without the image in the meantime.

## Confirm

```json narvi-metrics
{"metrics": ["image_build_failure_streak", "image_build_attempt_total", "image_build_duration_seconds", "image_build_permanently_failed", "image_refresh_claim_reclaimed"]}
```

- `image_build_failure_streak` moved: some fingerprint's attempt landed at
  or past `ImageBuildStreakThreshold` (3) consecutive failures. The WARN
  line `"imagebuild: fingerprint has reached the consecutive-failure streak
  threshold"` gives the next retry; the WARN line `"imagebuild: BuildImage
  failed"` just before it carries the provider's error.
- The failing rows:

  ```sql
  SELECT fingerprint, base, repo_urls, attempt_count, last_attempt_at, next_retry_at
  FROM image_builds
  WHERE status = 'failed' AND NOT permanently_failed
  ORDER BY attempt_count DESC;
  ```

- `image_build_attempt_total{outcome="failure"}` against all attempts says
  whether one fingerprint fails or every build does.

## Remediation

1. **Every build fails.** The provider or the base image: read the
   `BuildImage failed` errors for a common cause (a provider outage, a
   quota, a base image reference that no longer resolves). Nothing to
   reset: the builder retries on its own, at most `ImageBuildBackoffMax`
   (30 minutes) apart, and a success clears the streak.
2. **One fingerprint fails.** Its repository: a clone that fails (access
   revoked, a repository renamed), or a setup step that fails inside the
   build. `repo_urls` names the repositories; reproduce the build's setup
   by hand against the same commit.
3. **Builds that never finish.** `image_build_duration_seconds` p95
   climbing toward the failures is builds timing out, not erroring.
4. **A fingerprint given up.** `image_build_permanently_failed` counts
   fingerprints whose repository URL names a source-control host this
   deployment does not support; they are never retried and never alert.
   Fix the URL on the Environment, and a new fingerprint builds.

## Resilience scenario

§9.3 scenarios 13 to 16 (warm boot) exercise booting with and without a
prebuilt image; the streak itself is tested in
`internal/domain/imagebuild` (`EvaluateBackoff`).
