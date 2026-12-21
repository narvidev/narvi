package httpapi

import (
	"context"
	"encoding/json"
	"net/http"

	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/narvidev/narvi/internal/adapters/outbound/postgres"
	"github.com/narvidev/narvi/internal/adapters/outbound/postgres/sqlcgen"
	"github.com/narvidev/narvi/internal/platform"
)

// The audit_log names of a repository settings write (technical plan
// §51.2): resource repo_settings/<owner/repo>, the detail naming each
// column the route writes with its previous and its new value.
const (
	auditResourceTypeRepoSettings  = "repo_settings"
	auditActionRepoSettingsUpdated = "repo_settings.updated"
)

// The repo_settings columns the settings routes write, as their audit
// detail names them.
const (
	repoSettingBlockOnHighRisk            = "block_on_high_risk"
	repoSettingSentinelAutofixEnabled     = "sentinel_autofix_enabled"
	repoSettingAutoMergeEnabled           = "auto_merge_enabled"
	repoSettingMaxAutoApproveFilesChanged = "max_auto_approve_files_changed"
	repoSettingSensitiveBlastRadiusTags   = "sensitive_blast_radius_tags"
	repoSettingAutoRetriggerReview        = "auto_retrigger_review_enabled"
	repoSettingDescriptionAutofix         = "description_autofix_enabled"
	repoSettingReviewDepthMode            = "review_depth_mode"
	repoSettingReviewDepthDeepPaths       = "review_depth_deep_paths"
	repoSettingReviewCostBudgetLight      = "review_cost_budget_light_usd"
	repoSettingReviewCostBudgetDeep       = "review_cost_budget_deep_usd"
	repoSettingPreviewEndpointTemplate    = "rwx_preview_endpoint_template"
	repoSettingPreviewOrgSlug             = "rwx_preview_org_slug"
	// repoSettingPreviewDispatchKey is never read from a row: the preview
	// route records only whether the request replaced, cleared or kept it
	// (previewDispatchKeyChange).
	repoSettingPreviewDispatchKey = "rwx_preview_dispatch_key"
)

// repoSettingsColumns reads each column a settings route writes, as its
// audit detail shows it: a flag as a boolean, a number or text as itself or
// null, a JSON list as the list, the preview endpoint template as its
// scheme, host, port and path (auditURL). rwx_preview_dispatch_key is
// absent on purpose: it is a credential, and no reader of it exists here.
var repoSettingsColumns = map[string]func(sqlcgen.RepoSetting) any{
	repoSettingBlockOnHighRisk:        func(s sqlcgen.RepoSetting) any { return s.BlockOnHighRisk },
	repoSettingSentinelAutofixEnabled: func(s sqlcgen.RepoSetting) any { return s.SentinelAutofixEnabled },
	repoSettingAutoMergeEnabled:       func(s sqlcgen.RepoSetting) any { return s.AutoMergeEnabled },
	repoSettingMaxAutoApproveFilesChanged: func(s sqlcgen.RepoSetting) any {
		if s.MaxAutoApproveFilesChanged == nil {
			return nil
		}
		return *s.MaxAutoApproveFilesChanged
	},
	repoSettingSensitiveBlastRadiusTags: func(s sqlcgen.RepoSetting) any { return auditJSONColumn(s.SensitiveBlastRadiusTags) },
	repoSettingAutoRetriggerReview:      func(s sqlcgen.RepoSetting) any { return s.AutoRetriggerReviewEnabled },
	repoSettingDescriptionAutofix:       func(s sqlcgen.RepoSetting) any { return s.DescriptionAutofixEnabled },
	repoSettingReviewDepthMode:          func(s sqlcgen.RepoSetting) any { return auditTextColumn(s.ReviewDepthMode) },
	repoSettingReviewDepthDeepPaths:     func(s sqlcgen.RepoSetting) any { return auditJSONColumn(s.ReviewDepthDeepPaths) },
	repoSettingReviewCostBudgetLight:    func(s sqlcgen.RepoSetting) any { return auditUSDColumn(s.ReviewCostBudgetLightUsd) },
	repoSettingReviewCostBudgetDeep:     func(s sqlcgen.RepoSetting) any { return auditUSDColumn(s.ReviewCostBudgetDeepUsd) },
	repoSettingPreviewEndpointTemplate: func(s sqlcgen.RepoSetting) any {
		if s.RwxPreviewEndpointTemplate == nil {
			return nil
		}
		return auditURL(*s.RwxPreviewEndpointTemplate)
	},
	repoSettingPreviewOrgSlug: func(s sqlcgen.RepoSetting) any { return auditTextColumn(s.RwxPreviewOrgSlug) },
}

func auditTextColumn(v *string) any {
	if v == nil {
		return nil
	}
	return *v
}

func auditUSDColumn(n pgtype.Numeric) any {
	if v := sessionSpendCapUSD(n); v != nil {
		return *v
	}
	return nil
}

// auditJSONColumn is a JSON column as its decoded value, null when the
// column is NULL or does not decode.
func auditJSONColumn(raw []byte) any {
	if len(raw) == 0 {
		return nil
	}
	var v any
	if err := json.Unmarshal(raw, &v); err != nil {
		return nil
	}
	return v
}

// repoSettingsAuditDetail is a repo_settings.updated row's detail: each of
// columns with its value in previous and in written, as
// {"previous": ..., "value": ...}, plus extra.
func repoSettingsAuditDetail(previous, written sqlcgen.RepoSetting, columns []string, extra map[string]any) map[string]any {
	detail := make(map[string]any, len(columns)+len(extra))
	for _, c := range columns {
		read := repoSettingsColumns[c]
		detail[c] = map[string]any{"previous": read(previous), "value": read(written)}
	}
	for k, v := range extra {
		detail[k] = v
	}
	return detail
}

// repoSettingsWrite is a settings route's write, run on the transaction's
// own store.
type repoSettingsWrite func(ctx context.Context, store *postgres.RepoSettingsStore) error

// auditedRepoSettingsWrite runs write on repoFullName's settings row in one
// transaction with its repo_settings.updated audit row: it locks the row
// first (its previous values), runs write, reads the row again (the values
// written), records columns with both, plus extra, and commits. Of two
// writes at once, the second waits on the lock and records the first's
// values as its previous ones. It returns the written row, or answers and
// returns false.
func auditedRepoSettingsWrite(w http.ResponseWriter, r *http.Request, pool *pgxpool.Pool, repoSettings *postgres.RepoSettingsStore, auditLog *postgres.AuditLogStore,
	actor pgtype.UUID, repoFullName string, columns []string, extra map[string]any, write repoSettingsWrite,
) (sqlcgen.RepoSetting, bool) {
	ctx := r.Context()
	logger := platform.Logger(ctx)

	tx, ok := beginAuditedWrite(w, r, pool, "write repo settings")
	if !ok {
		return sqlcgen.RepoSetting{}, false
	}
	defer func() { _ = tx.Rollback(ctx) }()
	txSettings := repoSettings.WithTx(tx)

	previous, err := txSettings.LockForUpdate(ctx, repoFullName)
	if err != nil {
		logger.Error("httpapi: write repo settings: lock failed", "error", err, "repo", repoFullName)
		writeError(w, http.StatusInternalServerError, "internal error")
		return sqlcgen.RepoSetting{}, false
	}
	if err := write(ctx, txSettings); err != nil {
		logger.Error("httpapi: write repo settings failed", "error", err, "repo", repoFullName)
		writeError(w, http.StatusInternalServerError, "internal error")
		return sqlcgen.RepoSetting{}, false
	}
	written, err := txSettings.Get(ctx, repoFullName)
	if err != nil {
		logger.Error("httpapi: write repo settings: read back failed", "error", err, "repo", repoFullName)
		writeError(w, http.StatusInternalServerError, "internal error")
		return sqlcgen.RepoSetting{}, false
	}
	if !commitAuditedWrite(w, r, tx, auditLog, actor, auditActionRepoSettingsUpdated, auditResourceTypeRepoSettings, repoFullName,
		repoSettingsAuditDetail(previous, written, columns, extra)) {
		return sqlcgen.RepoSetting{}, false
	}
	return written, true
}
