package ops

// WritingGETs are the GET routes whose handlers change state anyway, which
// their method does not reveal: an OAuth callback that signs a person in or
// stores an installation, a link a poll or a nonce completes, an OAuth
// authorization request and the consent page that binds it to a person,
// the session's WebSocket on which a sandbox streams its events. Each is a
// writing route of RouteAudits like any POST. A GET handler that starts
// writing is added here.
var WritingGETs = []string{
	"GET /auth/github/callback",
	"GET /auth/oidc/callback",
	"GET /auth/identity-link/{nonce}",
	"GET /auth/linear/callback",
	"GET /api/me/chatgpt-link",
	"GET /oauth/authorize",
	"GET /oauth/consent",
	"GET /sessions/{sessionID}/ws",
}

// RouteAudits is technical plan §51.2's register: every route the control
// plane registers with a writing method (POST, PUT, PATCH, DELETE), and every
// GET route of WritingGETs, bound to the audit actions its handler records,
// or exempt with a kind and a reason. CheckRouteAudits (routeaudit.go) reads
// this exact slice. A new writing route fails TestEveryWritingRouteIsAudited
// until it is named here.
var RouteAudits = []RouteAudit{
	// The sandbox's own callbacks (controlplane/serve.go, /sessions/...).
	{Route: "POST /sessions/{sessionID}/scm-credentials", Exempt: ExemptSandbox, Reason: "the session's sandbox asks for a short-lived code-host credential with its own session token, never a person; the one thing it stores is a warning event on the session when the code-host app is not installed"},
	{Route: "POST /sessions/{sessionID}/git/{repoName}/git-receive-pack", Exempt: ExemptSandbox, Reason: "the session's sandbox pushes its own branch with its own session token, never a person; the code host records the push"},
	{Route: "POST /model-relay/anthropic/v1/messages", Exempt: ExemptSandbox, Reason: "a review engine's host, the session's sandbox or its CI run, makes a model call with its attempt's own token, never a person; the relay's ledger records the call and its cost"},
	{Route: "POST /sessions/{sessionID}/provider-credentials", Exempt: ExemptSandbox, Reason: reasonSandboxDelivery},
	{Route: "POST /sessions/{sessionID}/sandbox-secrets", Exempt: ExemptSandbox, Reason: reasonSandboxDelivery},
	{Route: "POST /sessions/{sessionID}/opencode-config", Exempt: ExemptSandbox, Reason: reasonSandboxDelivery},
	{Route: "POST /sessions/{sessionID}/agent-config", Exempt: ExemptSandbox, Reason: reasonSandboxDelivery},
	{Route: "POST /sessions/{sessionID}/automation-env-vars", Exempt: ExemptSandbox, Reason: reasonSandboxDelivery},
	{Route: "POST /sessions/{sessionID}/cloud-identity-token", Exempt: ExemptSandbox, Reason: "the session's sandbox asks for a short-lived cloud token with its own session token; each mint is counted by cloud_identity_mint_total, and the binding it follows is audited where a person writes it"},
	{Route: "POST /sessions/{sessionID}/cloud-identity-config", Exempt: ExemptSandbox, Reason: reasonSandboxDelivery},
	{Route: "POST /sessions/{sessionID}/snapshot", Exempt: ExemptSandbox, Reason: reasonSandboxReport},
	{Route: "POST /sessions/{sessionID}/review/verdict", Exempt: ExemptSandbox, Reason: reasonSandboxReport},
	{Route: "POST /sessions/{sessionID}/workflow/step-outcome", Exempt: ExemptSandbox, Reason: reasonSandboxReport},
	{Route: "POST /sessions/{sessionID}/turn/epistemic-outcome", Exempt: ExemptSandbox, Reason: reasonSandboxReport},
	{Route: "POST /sessions/{sessionID}/release-manifest/composition-findings", Exempt: ExemptSandbox, Reason: reasonSandboxReport},
	{Route: "POST /sessions/{sessionID}/uploads", Exempt: ExemptSandbox, Reason: reasonSandboxReport},
	{Route: "POST /sessions/{sessionID}/uploads/{uploadID}/complete", Exempt: ExemptSandbox, Reason: reasonSandboxReport},
	{Route: "GET /sessions/{sessionID}/ws", Exempt: ExemptSandbox, Reason: "the session's sandbox streams the agent's events with its own session token, never a person; what it writes is the session's own record, its events and outcomes, and a browser on the same route, with its WebSocket token, only reads them"},

	// Deliveries from external systems.
	{Route: "POST /webhooks/slack", Exempt: ExemptProvider, Reason: reasonProviderDelivery},
	{Route: "POST /webhooks/slack/interactive", Exempt: ExemptProvider, Reason: reasonProviderDelivery},
	{Route: "POST /webhooks/github", Exempt: ExemptProvider, Reason: reasonProviderDelivery},
	{Route: "POST /webhooks/linear", Exempt: ExemptProvider, Reason: reasonProviderDelivery},
	{Route: "POST /webhooks/automations/{automationID}", Exempt: ExemptProvider, Reason: "an external system's delivery authenticated by the automation's webhook token, never a person's session; the invocation it records is the automation's own run history"},

	// Sign-in.
	{Route: "POST /auth/logout", Exempt: ExemptOwnCredential, Reason: "ends the caller's own cookie session and nothing else; no other person's access or configuration changes"},
	{Route: "GET /auth/github/callback", Actions: []string{
		"user.created", "identity.auto_linked", "identity.email_updated", "user.primary_email_changed",
		"identity.github_ambiguous_match", "identity.github_already_linked", "identity.github_email_held",
	}},
	{Route: "GET /auth/oidc/callback", Actions: []string{
		"user.created", "identity.auto_linked", "identity.email_updated", "user.primary_email_changed",
		"identity.oidc_ambiguous_match", "identity.oidc_already_linked", "identity.oidc_email_held",
		"identity.oidc_empty_subject", "identity.oidc_nonce_mismatch", "identity.oidc_audience_mismatch",
		"identity.oidc_email_not_verified", "identity.oidc_first_time_denied",
	}},
	{Route: "GET /auth/identity-link/{nonce}", Actions: []string{"identity.linked_via_prompt"}},

	// An integration a person installs.
	{Route: "GET /auth/linear/callback", Actions: []string{"integration.linear_connected", "integration.linear_reconnected"}},

	// Members and identities.
	{Route: "PATCH /api/members/{userID}/role", Actions: []string{"member.role_changed"}},
	{Route: "POST /api/members/{userID}/identities", Actions: []string{"identity.force_linked"}},
	{Route: "DELETE /api/members/{userID}/identities/{identityID}", Actions: []string{"identity.unlinked"}},
	{Route: "DELETE /api/members/{userID}/mcp-authorizations/{authorizationID}", Actions: []string{"mcp_authorization.revoked"}},

	// Platform-wide switches.
	{Route: "POST /api/autonomy/freeze", Actions: []string{"autonomy.frozen"}},
	{Route: "POST /api/autonomy/unfreeze", Actions: []string{"autonomy.unfrozen"}},
	{Route: "POST /api/platform-switches/{switch}/off", Actions: []string{"platform_switch.turned_off"}},
	{Route: "POST /api/platform-switches/{switch}/clear", Actions: []string{"platform_switch.cleared"}},

	// A person's own ChatGPT account.
	{Route: "POST /api/me/chatgpt-link", Exempt: ExemptOwnCredential, Reason: "starts linking the caller's own ChatGPT account and stores only a pending attempt; the link is audited as chatgpt_account.linked when it completes"},
	{Route: "GET /api/me/chatgpt-link", Actions: []string{"chatgpt_account.linked"}},
	{Route: "DELETE /api/me/chatgpt-link", Actions: []string{"chatgpt_account.unlinked"}},

	// The model catalogue and the model router.
	{Route: "POST /api/models/added", Actions: []string{"added_model.create"}},
	{Route: "PUT /api/models/added/{addedModelID}", Actions: []string{"added_model.update"}},
	{Route: "POST /api/models/added/{addedModelID}/confirm-prices", Actions: []string{"added_model.confirm_prices"}},
	{Route: "POST /api/models/added/{addedModelID}/default", Actions: []string{"added_model.set_default"}},
	{Route: "POST /api/models/added/{addedModelID}/probe", Actions: []string{"added_model.probe"}},
	{Route: "POST /api/models/added/{addedModelID}/retire", Actions: []string{"added_model.retire"}},
	{Route: "POST /api/models/added/{addedModelID}/restore", Actions: []string{"added_model.restore"}},
	{Route: "PUT /api/model-router/mode", Actions: []string{"model_router.mode_changed"}},
	{Route: "POST /api/model-router/parameters", Actions: []string{"model_router.parameters_created"}},
	{Route: "POST /api/model-router/parameters/{versionID}/activate", Actions: []string{"model_router.parameters_activated"}},
	{Route: "PUT /api/model-router/sessions/{sessionID}/label", Actions: []string{"model_router.session_labelled"}},

	// The decision inbox.
	{Route: "POST /api/decision-inbox/merge", Actions: []string{"merge_pr", "shadow.would_have_merged"}},
	{Route: "POST /api/decision-inbox/accept-verdict", Actions: []string{"review_verdict.accept", "review_verdict.accept_supersedes_prior"}},
	{Route: "POST /api/decision-inbox/revoke-verdict-acceptance", Actions: []string{"review_verdict.revoke_acceptance"}},

	// Intent templates.
	{Route: "POST /api/intent-templates/preview", Exempt: ExemptNoState, Reason: "renders a template against a sample request and answers it; nothing is stored"},
	{Route: "POST /api/intent-templates", Actions: []string{"prompt_template.upserted"}},

	// Sessions.
	{Route: "POST /api/sessions", Actions: []string{"session.create"}},
	{Route: "POST /api/sessions/{sessionID}/uploads", Exempt: ExemptSessionContent, Reason: reasonSessionUpload},
	{Route: "POST /api/sessions/{sessionID}/uploads/{uploadID}/complete", Exempt: ExemptSessionContent, Reason: reasonSessionUpload},
	{Route: "POST /api/sessions/{sessionID}/ws-token", Exempt: ExemptOwnCredential, Reason: "mints a short-lived socket token for the caller's own connection to a session they may already read; it grants nothing the caller does not hold"},
	{Route: "POST /api/sessions/{sessionID}/turns", Actions: []string{"turn.create"}},
	{Route: "POST /api/sessions/{sessionID}/stop", Actions: []string{"session.stop"}},
	{Route: "POST /api/sessions/{sessionID}/plans/{planId}/approve", Actions: []string{"plan.approve"}},
	{Route: "POST /api/sessions/{sessionID}/plans/{planId}/reject", Actions: []string{"plan.reject"}},
	{Route: "POST /api/sessions/{sessionID}/review/retrigger", Actions: []string{"turn.create"}},
	{Route: "POST /api/sessions/{sessionID}/review/findings/{identityHash}/rebut", Actions: []string{"review_finding.rebut"}},
	{Route: "POST /api/sessions/{sessionID}/review/findings/{identityHash}/apply-suggestion", Actions: []string{"review_finding.apply_suggestion"}},
	{Route: "POST /api/sessions/{sessionID}/release-manifest/block", Actions: []string{"release_manifest_check.block"}},
	{Route: "POST /api/sessions/{sessionID}/release-manifest/acknowledge", Actions: []string{"release_manifest_check.acknowledge"}},
	{Route: "POST /api/sessions/{sessionID}/release-manifest/unblock", Actions: []string{"release_manifest_check.unblock"}},

	// Workflows.
	{Route: "POST /api/workflow-runs/{runId}/steps/{stepRunId}/decide", Actions: []string{"workflow_step.decided"}},
	{Route: "POST /api/workflow-definitions", Actions: []string{"workflow_definition.created"}},
	{Route: "PUT /api/workflow-definitions/{id}", Actions: []string{"workflow_definition.updated"}},
	{Route: "DELETE /api/workflow-definitions/{id}", Actions: []string{"workflow_definition.deleted"}},
	{Route: "PUT /api/workflow-bindings", Actions: []string{"workflow_binding.set"}},

	// Repository settings.
	{Route: "PUT /api/repos/{owner}/{repo}/settings", Actions: []string{"repo_settings.updated"}},
	{Route: "PUT /api/repos/{owner}/{repo}/preview-config", Actions: []string{"repo_settings.updated"}},
	{Route: "PUT /api/repos/{owner}/{repo}/auto-approval-settings", Actions: []string{"repo_settings.updated"}},
	{Route: "PUT /api/repos/{owner}/{repo}/auto-merge", Actions: []string{"repo_settings.updated"}},
	{Route: "PUT /api/repos/{owner}/{repo}/auto-retrigger-review", Actions: []string{"repo_settings.updated"}},
	{Route: "PUT /api/repos/{owner}/{repo}/description-autofix", Actions: []string{"repo_settings.updated"}},
	{Route: "PUT /api/repos/{owner}/{repo}/review-depth", Actions: []string{"repo_settings.updated"}},
	{Route: "PUT /api/repos/{owner}/{repo}/review-cost-budget", Actions: []string{"repo_settings.updated"}},
	{Route: "PUT /api/repos/{owner}/{repo}/session-spend-cap", Actions: []string{"session_spend_cap.set"}},
	{Route: "PUT /api/repos/{owner}/{repo}/request-store", Actions: []string{"request_store.set"}},
	{Route: "POST /api/repos/{owner}/{repo}/shadow-ledger/activate", Actions: []string{"shadow.activated"}},
	{Route: "POST /api/repos/{owner}/{repo}/entitlement/revoke", Actions: []string{"repo_entitlement.revoked"}},
	{Route: "POST /api/repos/{owner}/{repo}/entitlement/restore", Actions: []string{"repo_entitlement.restored"}},
	{Route: "POST /api/repos/{owner}/{repo}/false-positive-patterns/{patternID}/retire", Actions: []string{"false_positive_pattern.retire"}},

	// Provider credentials, at each scope.
	{Route: "POST /api/repos/{owner}/{repo}/provider-credentials", Actions: []string{"provider_credential.created"}},
	{Route: "PUT /api/repos/{owner}/{repo}/provider-credentials/{credentialID}", Actions: []string{"provider_credential.updated"}},
	{Route: "DELETE /api/repos/{owner}/{repo}/provider-credentials/{credentialID}", Actions: []string{"provider_credential.deleted"}},
	{Route: "POST /api/environments/{environmentID}/provider-credentials", Actions: []string{"provider_credential.created"}},
	{Route: "PUT /api/environments/{environmentID}/provider-credentials/{credentialID}", Actions: []string{"provider_credential.updated"}},
	{Route: "DELETE /api/environments/{environmentID}/provider-credentials/{credentialID}", Actions: []string{"provider_credential.deleted"}},
	{Route: "POST /api/provider-credentials", Actions: []string{"provider_credential.created"}},
	{Route: "PUT /api/provider-credentials/{credentialID}", Actions: []string{"provider_credential.updated"}},
	{Route: "DELETE /api/provider-credentials/{credentialID}", Actions: []string{"provider_credential.deleted"}},

	// Sandbox secrets, at each scope.
	{Route: "POST /api/repos/{owner}/{repo}/sandbox-secrets", Actions: []string{"sandbox_secret.created"}},
	{Route: "PUT /api/repos/{owner}/{repo}/sandbox-secrets/{secretID}", Actions: []string{"sandbox_secret.updated"}},
	{Route: "DELETE /api/repos/{owner}/{repo}/sandbox-secrets/{secretID}", Actions: []string{"sandbox_secret.deleted"}},
	{Route: "POST /api/environments/{environmentID}/sandbox-secrets", Actions: []string{"sandbox_secret.created"}},
	{Route: "PUT /api/environments/{environmentID}/sandbox-secrets/{secretID}", Actions: []string{"sandbox_secret.updated"}},
	{Route: "DELETE /api/environments/{environmentID}/sandbox-secrets/{secretID}", Actions: []string{"sandbox_secret.deleted"}},
	{Route: "POST /api/sandbox-secrets", Actions: []string{"sandbox_secret.created"}},
	{Route: "PUT /api/sandbox-secrets/{secretID}", Actions: []string{"sandbox_secret.updated"}},
	{Route: "DELETE /api/sandbox-secrets/{secretID}", Actions: []string{"sandbox_secret.deleted"}},

	// Cloud identity.
	{Route: "POST /api/environments/{environmentID}/cloud-identity-bindings", Actions: []string{"cloud_identity_binding.created"}},
	{Route: "PUT /api/environments/{environmentID}/cloud-identity-bindings/{bindingID}", Actions: []string{"cloud_identity_binding.updated"}},
	{Route: "DELETE /api/environments/{environmentID}/cloud-identity-bindings/{bindingID}", Actions: []string{"cloud_identity_binding.deleted"}},
	{Route: "POST /api/cloud-identity-bindings", Actions: []string{"cloud_identity_binding.created"}},
	{Route: "PUT /api/cloud-identity-bindings/{bindingID}", Actions: []string{"cloud_identity_binding.updated"}},
	{Route: "DELETE /api/cloud-identity-bindings/{bindingID}", Actions: []string{"cloud_identity_binding.deleted"}},
	{Route: "POST /api/cloud-identity/signing-keys/rotate", Actions: []string{"cloud_identity_signing_key.rotated"}},
	{Route: "PUT /api/environments/{environmentID}/cluster-binding", Actions: []string{"cluster_binding.set"}},
	{Route: "DELETE /api/environments/{environmentID}/cluster-binding", Actions: []string{"cluster_binding.deleted"}},

	// The agent's configuration documents.
	{Route: "PUT /api/environments/{environmentID}/opencode-config", Actions: []string{"opencode_config.set"}},
	{Route: "DELETE /api/environments/{environmentID}/opencode-config", Actions: []string{"opencode_config.deleted"}},
	{Route: "PUT /api/opencode-config", Actions: []string{"opencode_config.set"}},
	{Route: "DELETE /api/opencode-config", Actions: []string{"opencode_config.deleted"}},
	{Route: "PUT /api/environments/{environmentID}/agent-config", Actions: []string{"agent_config.set"}},
	{Route: "DELETE /api/environments/{environmentID}/agent-config", Actions: []string{"agent_config.deleted"}},
	{Route: "PUT /api/agent-config", Actions: []string{"agent_config.set"}},
	{Route: "DELETE /api/agent-config", Actions: []string{"agent_config.deleted"}},

	// Automations: their management writes are a later row's (§13.3, §3.5).
	{Route: "POST /api/automations", Exempt: ExemptLaterStep, LaterStep: laterStepAutomationAudit, Reason: reasonAutomationManagement},
	{Route: "POST /api/automations/{automationID}/pause", Exempt: ExemptLaterStep, LaterStep: laterStepAutomationAudit, Reason: reasonAutomationManagement},
	{Route: "POST /api/automations/{automationID}/resume", Exempt: ExemptLaterStep, LaterStep: laterStepAutomationAudit, Reason: reasonAutomationManagement},
	{Route: "POST /api/automations/{automationID}/webhook-token", Exempt: ExemptLaterStep, LaterStep: laterStepAutomationAudit, Reason: reasonAutomationManagement},
	{Route: "DELETE /api/automations/{automationID}/webhook-token", Exempt: ExemptLaterStep, LaterStep: laterStepAutomationAudit, Reason: reasonAutomationManagement},
	{Route: "PUT /api/automations/{automationID}/session-spend-cap", Actions: []string{"session_spend_cap.set"}},
	{Route: "PUT /api/automations/{automationID}/runtime", Actions: []string{"automation_runtime.set"}},
	{Route: "PUT /api/automations/{automationID}/model", Actions: []string{"automation_model.set"}},

	// OAuth for MCP clients, and the MCP transport.
	{Route: "GET /oauth/authorize", Exempt: ExemptOAuthClient, Reason: "an MCP client's authorization request, stored pending before any person consents; it can act for nobody until a person's consent, which is audited as mcp_authorization.granted"},
	{Route: "GET /oauth/consent", Exempt: ExemptOAuthClient, Reason: "the consent page binds an MCP client's pending authorization request to the signed-in person and a CSRF nonce; nothing is granted until that person's decision, which is audited as mcp_authorization.granted"},
	{Route: "POST /oauth/consent", Actions: []string{"mcp_authorization.granted"}},
	{Route: "POST /oauth/token", Exempt: ExemptOAuthClient, Reason: "an MCP client exchanges a code or a refresh token for its own access token; the grant it uses was audited at consent, and a refresh token's reuse revokes the grant and records mcp_authorization.revoked"},
	{Route: "POST /oauth/revoke", Actions: []string{"mcp_authorization.revoked"}},
	{Route: "POST /oauth/register", Exempt: ExemptOAuthClient, Reason: "an MCP client registers itself before any person consents; it can act for nobody until a person's consent, which is audited as mcp_authorization.granted"},
	{Route: "POST /mcp", Exempt: ExemptMCPTransport, Reason: "the MCP transport: every tool call runs its REST twin's handler, bound here on its own route, and that row carries the grant and the client it came through"},
	{Route: "DELETE /api/me/mcp-authorizations/{authorizationID}", Actions: []string{"mcp_authorization.revoked"}},
	{Route: "POST /api/mcp-clients", Actions: []string{"mcp_client.created"}},
	{Route: "DELETE /api/mcp-clients/{clientID}", Actions: []string{"mcp_client.deleted", "mcp_authorization.revoked"}},
	{Route: "POST /api/mcp-clients/{clientID}/disable", Actions: []string{"mcp_client.disabled"}},
	{Route: "POST /api/mcp-clients/{clientID}/enable", Actions: []string{"mcp_client.enabled"}},
}

// laterStepAutomationAudit is the title of the plan row that audits the
// automations' management writes.
const laterStepAutomationAudit = "why an automation did, or did not, run is answerable afterwards"

// The reasons several entries share.
const (
	reasonSandboxDelivery      = "the session's sandbox fetches what it is owed with its own session token, never a person; it changes nothing stored, and the material it reads is audited where a person writes it"
	reasonSandboxReport        = "the session's sandbox reports the agent's work with its own session token, never a person; what it writes is the session's own record, its events and outcomes"
	reasonProviderDelivery     = "an external system's delivery, verified by its signature, never a person's cookie session; what it changes is the work it starts, recorded as the sessions, turns and events it creates"
	reasonSessionUpload        = "a participant attaches a file to a session they take part in; the artifact row names its uploader (created_by) and the session's events record it"
	reasonAutomationManagement = "creating, pausing and resuming an automation and rotating or revoking its webhook token are audited by the plan row that owns the automations' audit, until it ships (§13.3, §3.5)"
)
