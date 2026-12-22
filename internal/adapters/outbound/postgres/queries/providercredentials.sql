-- Queries backing ProviderCredentialStore ("provider credential
-- injection", §25.1/§25.3) -- migrations/000056_provider_credentials.up.sql.
-- value_encrypted is ciphertext (platform.EncryptToken output) end to
-- end here; nothing in this file, or the Go store wrapping it, ever
-- decrypts -- that happens exactly once, server-side, in the sandbox-
-- facing delivery endpoint (internal/adapters/inbound/httpapi/
-- providercredentialsdelivery.go), only for the ONE row Resolve picked as
-- the winner.

-- name: CreateProviderCredential :one
-- scope_target_id is sqlc.narg: NULL for a global-scoped row (the CHECK
-- constraint provider_credentials_scope_target_id_shape enforces it can
-- ONLY be NULL for scope='global'), non-NULL otherwise. A duplicate
-- (scope, scope_target_id, provider) violates one of this table's own two
-- partial unique indexes -- the caller (httpapi.CreateProviderCredential)
-- maps that Postgres error into a 409 Conflict, never retried here.
INSERT INTO provider_credentials (scope, scope_target_id, provider, value_encrypted)
VALUES ($1, sqlc.narg('scope_target_id'), $2, $3)
RETURNING *;

-- name: GetProviderCredential :one
SELECT * FROM provider_credentials WHERE id = $1;

-- name: ListProviderCredentialsByScope :many
-- Lists every row at exactly one (scope, scope_target_id) pair -- e.g.
-- every provider configured for ONE repo, or every provider configured
-- for ONE environment, or (scope='global', scope_target_id NULL) every
-- global-scoped provider. scope_target_id is sqlc.narg (NULL for the
-- global case) with an explicit IS NOT DISTINCT FROM comparison, since a
-- plain "=" never matches NULL = NULL.
SELECT * FROM provider_credentials
WHERE scope = $1 AND scope_target_id IS NOT DISTINCT FROM sqlc.narg('scope_target_id')
ORDER BY provider;

-- name: UpdateProviderCredentialValue :one
-- Rotates ONLY the encrypted value -- scope/scope_target_id/provider are
-- immutable once created (see providercredentials.go's own doc comment
-- for why: changing what a row scopes to is modeled as delete-then-create,
-- never an in-place identity change).
UPDATE provider_credentials
SET value_encrypted = $2, updated_at = now()
WHERE id = $1
RETURNING *;

-- name: DeleteProviderCredential :execrows
DELETE FROM provider_credentials WHERE id = $1;

-- name: UpsertOAuthProviderCredential :one
-- §8.8's own ChatGPT-account-OAuth link/relink flow (§29.3/§29.4),
-- internal/app/chatgptlink. Always scope='user', kind='oauth' -- the ONLY
-- creating path for either value (§29.4: "v1 creates user-scope rows ONLY
-- via the link flow"). The ON CONFLICT arbiter matches provider_
-- credentials_scoped_uniq's own exact partial-index shape (migrations/
-- 000056_provider_credentials.up.sql) -- "relink replaces the row (same
-- upsert)" (§29.3): a second link for the same user+provider overwrites
-- the stored ciphertext/expiry and clears any prior oauth_needs_relink,
-- never leaving a stale duplicate row behind.
INSERT INTO provider_credentials (scope, scope_target_id, provider, kind, value_encrypted, oauth_expires_at, oauth_needs_relink)
VALUES ('user', $1, $2, 'oauth', $3, $4, false)
ON CONFLICT (scope, scope_target_id, provider) WHERE scope_target_id IS NOT NULL
DO UPDATE SET value_encrypted = EXCLUDED.value_encrypted, oauth_expires_at = EXCLUDED.oauth_expires_at, oauth_needs_relink = false, updated_at = now()
RETURNING *;

-- name: GetOAuthProviderCredentialForUser :one
-- Backs GET /api/me/chatgpt-link's own "already linked?" check and DELETE
-- /api/me/chatgpt-link's unlink lookup (§29.3/§29.9) -- pgx.ErrNoRows means
-- "not linked", the caller's own ordinary not-found branch, never a
-- distinguished error.
SELECT * FROM provider_credentials
WHERE scope = 'user' AND scope_target_id = $1 AND provider = $2 AND kind = 'oauth';

-- name: DeleteOAuthProviderCredentialForUser :execrows
-- Unlink (§29.3's own "unlink deletes it"). :execrows so the caller can
-- distinguish "actually deleted a row" from "nothing to unlink" without a
-- separate SELECT.
DELETE FROM provider_credentials
WHERE scope = 'user' AND scope_target_id = $1 AND provider = $2 AND kind = 'oauth';

-- name: ListExpiringOAuthProviderCredentials :many
-- The refresh pump's own candidate SNAPSHOT query (§29.5): every
-- openai/oauth row not already marked oauth_needs_relink, expiring within
-- margin of now -- ordered soonest-first, FOR UPDATE SKIP LOCKED so a
-- concurrent pump tick (this pod's own next tick, racing in from another
-- pod) skips whatever a DIFFERENT tick already has locked rather than
-- double-refreshing the same row (§29.5: "N concurrent sandboxes...
-- exactly the case OpenAI's docs prohibit" -- the identical concurrency
-- hazard applies to two pump instances racing each other, not only to
-- sandboxes). expiresBefore is the caller's own now()+margin; limit
-- mirrors outboxworker's own pumpBatchSize precedent.
--
-- R2 (adversarial review, cheap hardening): explicitly scoped to
-- provider = 'openai', not just kind = 'oauth' -- the pump
-- (internal/app/chatgptrefresh) posts every refresh token it claims to
-- the hardcoded auth.openai.com token endpoint (chatgptoauth.Client's own
-- DefaultBaseURL); kind='oauth' alone would silently also claim, decrypt,
-- and post a FUTURE second OAuth provider's own refresh token to OpenAI.
-- Zero exploitability today (chatgptlink, the only writer of oauth-kind
-- rows, only ever creates provider='openai' ones) -- this closes the gap
-- BEFORE a second OAuth provider could ever silently inherit it.
--
-- S1 fix (adversarial review): the caller (internal/app/chatgptrefresh)
-- runs this inside its OWN short transaction, committed immediately --
-- just a snapshot of candidate ids, not held open across any row's own
-- refresh -- then re-claims and refreshes each candidate id ONE AT A TIME
-- via GetExpiringOAuthProviderCredentialForUpdate below, each inside ITS
-- OWN short transaction. See that package's own doc.go/PumpOnce for why.
SELECT * FROM provider_credentials
WHERE provider = 'openai' AND kind = 'oauth' AND oauth_needs_relink = false AND oauth_expires_at < $1
ORDER BY oauth_expires_at
FOR UPDATE SKIP LOCKED
LIMIT $2;

-- name: GetExpiringOAuthProviderCredentialForUpdate :one
-- The refresh pump's own PER-ROW re-claim (§29.5, S1 fix): re-verifies id
-- (one of ListExpiringOAuthProviderCredentials' own earlier candidates)
-- STILL matches the identical due criteria (openai/oauth, not already
-- needs-relink, still expiring before expiresBefore -- R2's own provider
-- restriction mirrored here too) AND locks it (FOR UPDATE SKIP LOCKED),
-- immediately before actually refreshing it. Returns no rows
-- (pgx.ErrNoRows) -- never an error -- when id is currently locked by a
-- concurrent pump instance's own still-in-flight refresh, or when a
-- SIBLING row's own earlier refresh already advanced id past due (or
-- needs-relink) since the snapshot was taken; the caller treats either
-- case identically: nothing to do for id right now, move on to the next
-- candidate.
SELECT * FROM provider_credentials
WHERE id = $1 AND provider = 'openai' AND kind = 'oauth' AND oauth_needs_relink = false AND oauth_expires_at < $2
FOR UPDATE SKIP LOCKED;

-- name: UpdateOAuthProviderCredentialTokens :one
-- The refresh pump's own success path: atomically rewrites value_encrypted
-- (the rotated {access, refresh, expires_ms, account_id} blob) and its
-- plaintext oauth_expires_at mirror together -- never one without the
-- other, so the two can never drift out of sync.
UPDATE provider_credentials
SET value_encrypted = $2, oauth_expires_at = $3, updated_at = now()
WHERE id = $1
RETURNING *;

-- name: MarkProviderCredentialNeedsRelink :one
-- The refresh pump's own terminal-failure path (§29.5: invalid_grant/
-- refresh_token_reused) -- the row stops being served by the delivery
-- endpoint's own resolution (providercredentialsdelivery.go filters
-- winners; a needs-relink row is left exactly as it was found, still
-- present so its own oauth_needs_relink flag can drive the Settings
-- "reconnect your ChatGPT account" card) until a fresh link (Upsert
-- above) clears it back to false.
UPDATE provider_credentials
SET oauth_needs_relink = true, updated_at = now()
WHERE id = $1
RETURNING *;

-- name: ListProviderCredentialsForResolution :many
-- The delivery endpoint's own single, session-scoped read: every
-- candidate row (across ALL 4 scopes, for EVERY provider at once) that
-- could possibly apply to one session -- the global row for each
-- provider (always included), any repo-scoped row for one of this
-- session's own repo_full_names, the environment-scoped row for this
-- session's own environment_id (if any), and -- §29.4's own
-- "resolution keys on sessions.created_by" rule -- the user-scoped row for
-- the session's own creator (if any). repo_full_names may be an empty
-- array (matches nothing, never an error); environment_id/user_id are
-- both sqlc.narg, NULL when the session has none (matches nothing --
-- scope_target_id is NEVER NULL for an environment- or user-scoped row,
-- so "IS NULL" correctly excludes every row of that scope when the caller
-- has none at all, rather than needing a separate branch). userID is
-- passed as NULL for a bot/automation session (sessions.created_by IS
-- NULL, migration 000004's own comment) -- it then simply contributes no
-- user candidate, falling through to the static-key scopes exactly as
-- today (§29.4's own named, accepted "creator's seat" consequence). The
-- caller (providercredentialsdelivery.go) groups the result by provider
-- and runs internal/domain/providercredential.Resolve over each group.
--
-- The trailing AND (kind <> 'oauth' OR oauth_needs_relink = false) is
-- §8.8's own addition (§29.5: "a terminal refresh failure ... the row
-- stops being served"): a needs-relink oauth row is excluded from the
-- candidate set entirely, so Resolve simply never sees it -- exactly as
-- if no credential were configured for that provider at that scope,
-- falling through to whatever OTHER scope might still resolve. A no-op
-- for every api_key row (oauth_needs_relink is NEVER true for kind <>
-- 'oauth', enforced by provider_credentials_kind_oauth_shape), so this
-- changes nothing for §25.1's own existing static-key resolution.
SELECT * FROM provider_credentials
WHERE (scope = 'global'
   OR (scope = 'repo' AND scope_target_id = ANY(sqlc.arg('repo_full_names')::text[]))
   OR (scope = 'environment' AND scope_target_id IS NOT NULL AND scope_target_id = sqlc.narg('environment_id'))
   OR (scope = 'user' AND scope_target_id IS NOT NULL AND scope_target_id = sqlc.narg('user_id')))
  AND (kind <> 'oauth' OR oauth_needs_relink = false)
ORDER BY provider;

-- name: ListServedNonPersonalProviderCredentialKinds :many
-- Every (provider, kind) a credential that is not a person's own is
-- stored and still served for, at any scope but the user's: what the model
-- router's replay reads (technical plan §50.6) to know whether some
-- session could reach a model's provider, as the router's own pick
-- requires a credential resolved for it and not a person's own (§50.5). A
-- needs-relink oauth row is not served, as
-- ListProviderCredentialsForResolution leaves it out. Reads no
-- credential's value and no person's own row.
SELECT DISTINCT provider, kind
FROM provider_credentials
WHERE scope <> 'user'
  AND (kind <> 'oauth' OR oauth_needs_relink = false)
ORDER BY provider, kind;
