package httpapi

import (
	"encoding/json"
	"reflect"
	"testing"

	"github.com/jackc/pgx/v5/pgtype"

	"github.com/narvidev/narvi/internal/adapters/outbound/postgres/sqlcgen"
)

func TestPreviewDispatchKeyChange(t *testing.T) {
	key := "a-dispatch-key"
	tests := []struct {
		name     string
		provided bool
		key      *string
		want     string
	}{
		{"absent", false, nil, "unchanged"},
		{"absent with a stray value", false, &key, "unchanged"},
		{"empty", true, nil, "cleared"},
		{"set", true, &key, "replaced"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := previewDispatchKeyChange(tt.provided, tt.key); got != tt.want {
				t.Errorf("previewDispatchKeyChange(%v, %v) = %q, want %q", tt.provided, tt.key, got, tt.want)
			}
		})
	}
}

func TestRepoSettingsAuditDetail(t *testing.T) {
	maxFiles := int32(15)
	mode := "always_deep"
	var light pgtype.Numeric
	if err := light.Scan("1.25"); err != nil {
		t.Fatal(err)
	}
	oldTemplate := "https://deploy:s3cret@{{prNumber}}.old.example.test/app?key=s3cret"
	newTemplate := "https://{{prNumber}}.preview.example.test:8443/app#part"
	previous := sqlcgen.RepoSetting{RepoFullName: "acme/widgets", RwxPreviewEndpointTemplate: &oldTemplate}
	written := sqlcgen.RepoSetting{
		RepoFullName:               "acme/widgets",
		BlockOnHighRisk:            true,
		AutoMergeEnabled:           true,
		MaxAutoApproveFilesChanged: &maxFiles,
		SensitiveBlastRadiusTags:   []byte(`["auth"]`),
		ReviewDepthMode:            &mode,
		ReviewDepthDeepPaths:       []byte(`not json`),
		ReviewCostBudgetLightUsd:   light,
		RwxPreviewDispatchKey:      &mode,
		RwxPreviewEndpointTemplate: &newTemplate,
	}
	tests := []struct {
		name    string
		columns []string
		extra   map[string]any
		want    string
	}{
		{"a flag", []string{repoSettingAutoMergeEnabled}, nil,
			`{"auto_merge_enabled":{"previous":false,"value":true}}`},
		{"two columns", []string{repoSettingBlockOnHighRisk, repoSettingSentinelAutofixEnabled}, nil,
			`{"block_on_high_risk":{"previous":false,"value":true},"sentinel_autofix_enabled":{"previous":false,"value":false}}`},
		{"a number, a list and null", []string{repoSettingMaxAutoApproveFilesChanged, repoSettingSensitiveBlastRadiusTags}, nil,
			`{"max_auto_approve_files_changed":{"previous":null,"value":15},"sensitive_blast_radius_tags":{"previous":null,"value":["auth"]}}`},
		{"text, a list that does not decode, and an amount", []string{repoSettingReviewDepthMode, repoSettingReviewDepthDeepPaths, repoSettingReviewCostBudgetLight}, nil,
			`{"review_cost_budget_light_usd":{"previous":null,"value":1.25},"review_depth_deep_paths":{"previous":null,"value":null},"review_depth_mode":{"previous":null,"value":"always_deep"}}`},
		{"a URL template, by its scheme, host, port and path", []string{repoSettingPreviewEndpointTemplate}, nil,
			`{"rwx_preview_endpoint_template":{"previous":"https://{{prNumber}}.old.example.test/app","value":"https://{{prNumber}}.preview.example.test:8443/app"}}`},
		{"an extra entry", []string{repoSettingPreviewOrgSlug}, map[string]any{repoSettingPreviewDispatchKey: "replaced"},
			`{"rwx_preview_dispatch_key":"replaced","rwx_preview_org_slug":{"previous":null,"value":null}}`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			raw, err := json.Marshal(repoSettingsAuditDetail(previous, written, tt.columns, tt.extra))
			if err != nil {
				t.Fatal(err)
			}
			var got, want any
			if err := json.Unmarshal(raw, &got); err != nil {
				t.Fatal(err)
			}
			if err := json.Unmarshal([]byte(tt.want), &want); err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(got, want) {
				t.Errorf("repoSettingsAuditDetail = %s, want %s", raw, tt.want)
			}
		})
	}
}

// TestRepoSettingsColumnsNeverReadTheDispatchKey: the dispatch key is a
// credential, so no column reader exists for it, and every other column a
// settings route names has one.
func TestRepoSettingsColumnsNeverReadTheDispatchKey(t *testing.T) {
	if _, ok := repoSettingsColumns[repoSettingPreviewDispatchKey]; ok {
		t.Fatalf("repoSettingsColumns reads %s: a credential's value would reach the audit row", repoSettingPreviewDispatchKey)
	}
	for _, c := range []string{
		repoSettingBlockOnHighRisk, repoSettingSentinelAutofixEnabled, repoSettingAutoMergeEnabled,
		repoSettingMaxAutoApproveFilesChanged, repoSettingSensitiveBlastRadiusTags, repoSettingAutoRetriggerReview,
		repoSettingDescriptionAutofix, repoSettingReviewDepthMode, repoSettingReviewDepthDeepPaths,
		repoSettingReviewCostBudgetLight, repoSettingReviewCostBudgetDeep, repoSettingPreviewEndpointTemplate,
		repoSettingPreviewOrgSlug,
	} {
		if _, ok := repoSettingsColumns[c]; !ok {
			t.Errorf("no reader for column %s", c)
		}
	}
}
