package platform_test

import (
	"bytes"
	"encoding/base64"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/narvidev/narvi/internal/app/modelcatalog"
	"github.com/narvidev/narvi/internal/domain/agentruntime"
	"github.com/narvidev/narvi/internal/domain/integrations"
	"github.com/narvidev/narvi/internal/domain/providercredential"
	"github.com/narvidev/narvi/internal/domain/reviewtriage"
	"github.com/narvidev/narvi/internal/domain/rollout"
	"github.com/narvidev/narvi/internal/platform"
)

// setRequiredEnv sets NARVI_STAGE, NARVI_DATABASE_URL, the three
// per-direction HMAC secret env vars (PR-06), §13.1's ("auth v1") own
// required vars (GitHub OAuth credentials, PublicBaseURL, a valid 32-byte
// base64 token encryption key, and one allowlist mechanism),
// §8.2's ("GitHub ingress") own required vars (the real GitHub webhook
// secret and the bot mention handle), and §5.1's ("outbox delivery")
// own GitHub bot token to valid dummy values for the
// duration of the calling (sub)test, via
// t.Setenv. Tests that exercise one specific, unrelated env var
// (NARVI_LOG_LEVEL, NARVI_DATABASE_URL, ...) call this first so Load
// doesn't also fail on these other required vars; tests that exercise one
// of these vars themselves call this first and then override that one var
// with the value under test.
func setRequiredEnv(t *testing.T) {
	t.Helper()
	t.Setenv("NARVI_STAGE", "development")
	t.Setenv("NARVI_DATABASE_URL", "postgres://narvi:narvi@localhost:5432/narvi_test?sslmode=disable")
	t.Setenv("NARVI_HMAC_SANDBOX_SECRET", "test-sandbox-secret")
	t.Setenv("NARVI_HMAC_BOTS_SECRET", "test-bots-secret")
	t.Setenv("NARVI_HMAC_WEBHOOK_SECRET", "test-webhook-secret")
	t.Setenv("NARVI_GITHUB_CLIENT_ID", "test-github-client-id")
	t.Setenv("NARVI_GITHUB_CLIENT_SECRET", "test-github-client-secret")
	t.Setenv("NARVI_GITHUB_WEBHOOK_SECRET", "test-github-webhook-secret")
	t.Setenv("NARVI_GITHUB_BOT_HANDLE", "test-bot")
	t.Setenv("NARVI_GITHUB_BOT_TOKEN", "test-github-bot-token")
	t.Setenv("NARVI_PUBLIC_BASE_URL", "http://localhost:8080")
	t.Setenv("NARVI_TOKEN_ENCRYPTION_KEY", "MDEyMzQ1Njc4OTAxMjM0NTY3ODkwMTIzNDU2Nzg5MDE=") // base64 of exactly 32 bytes
	t.Setenv("NARVI_ALLOWED_EMAIL_DOMAINS", "example.com")
	t.Setenv("NARVI_ALLOWED_GITHUB_ORGS", "")
	t.Setenv("NARVI_ALLOWED_EMAILS", "")
	t.Setenv("NARVI_INITIAL_ADMIN_EMAILS", "")
	t.Setenv("NARVI_MODAL_BASE_URL", "https://modal.example.test")
	t.Setenv("NARVI_MODAL_AUTH_TOKEN", "test-modal-auth-token")
	t.Setenv("NARVI_MODAL_EGRESS_PROXY_URL", "")
	t.Setenv("NARVI_SANDBOX_BASE_IMAGE", "")
	t.Setenv("NARVI_OPENCODE_RUNTIME_VERSION", "")
	t.Setenv("NARVI_AGENT_RUNTIME_DEFAULT", "")
	t.Setenv("NARVI_PI_DEFAULT_MODEL", "")
	t.Setenv("NARVI_LINEAR_WEBHOOK_SECRET", "test-linear-webhook-secret")
	t.Setenv("NARVI_LINEAR_CLIENT_ID", "test-linear-client-id")
	t.Setenv("NARVI_LINEAR_CLIENT_SECRET", "test-linear-client-secret")
	t.Setenv("NARVI_LINEAR_DEFAULT_REPO_NAME", "narvi")
	t.Setenv("NARVI_LINEAR_DEFAULT_REPO_URL", "https://github.com/narvidev/narvi")
	// §8.10 ("Slack ingress") own required vars -- SlackDefaultRepoName/
	// URL are deliberately left unset here since they're optional (see
	// internal/platform/config.go's own slackDefaultRepoNameEnvVarName doc
	// comment).
	t.Setenv("NARVI_SLACK_SIGNING_SECRET", "test-slack-signing-secret")
	t.Setenv("NARVI_SLACK_BOT_TOKEN", "test-slack-bot-token")
	// §8.3 ("intent classifier") own required vars --
	// NARVI_INTENT_CLASSIFIER_ACTIVE_SURFACES is deliberately left unset
	// here since it's optional (§18.5: every surface defaults to shadow
	// mode when unset).
	t.Setenv("NARVI_ANTHROPIC_API_KEY", "test-anthropic-api-key")
	t.Setenv("NARVI_INTENT_CLASSIFIER_PROVIDER", "anthropic")
	t.Setenv("NARVI_INTENT_CLASSIFIER_MODEL", "claude-haiku-4-5")
	// §30.4's own required GitHub App plumbing -- testGitHubAppPrivateKeyPEM
	// is a fixed, test-only 2048-bit RSA key (never used against a real
	// GitHub App), base64-encoded exactly like a real operator would encode
	// a downloaded .pem file (gitHubAppPrivateKeyEnvVarName's own doc
	// comment).
	t.Setenv("NARVI_GITHUB_APP_ID", "123456")
	t.Setenv("NARVI_GITHUB_APP_PRIVATE_KEY", testGitHubAppPrivateKeyPEM)
}

// testGitHubAppPrivateKeyPEM is a fixed, test-only 2048-bit RSA private key,
// base64-encoded PEM (PKCS#1, "BEGIN RSA PRIVATE KEY" -- the shape GitHub
// itself issues), generated once for this test file and never used against
// any real GitHub App or any other credential in this codebase.
const testGitHubAppPrivateKeyPEM = "LS0tLS1CRUdJTiBSU0EgUFJJVkFURSBLRVktLS0tLQpNSUlFcEFJQkFBS0NBUUVBMlozYVRnSXR6cE1YaXd0UVZGZW16VlZsd0JYY1E1RUJ1UUNnT281SG1tNnpyV25DCjliR0xUSzF4S1I1eFVqLy9Rck9taXJBb25lZlB3QmhnVmloTXpoL1NYMHpPOUgvWWhiS3F5aVVsRHI3ck0vMlYKMDZhVWxFdEtLcEZwbWVDemNSaUtPaGFTeWt1Q09XYVJzQWpWMzFSUGVVTi9MaVl6VUswTmlhL2piU05BRENYQwp3MzJKUjh0TmE1U1VwOFJ6amJkdWdUd0EvT1l4SXZTNmZSTnYvM0lWUXVBSGZaTFhHTmFhZGt3KzBPem1LY2x3Ck9NQmZZejRYRjdzOHFGOWR5eFhscm84eTNZak1COGcxYXJBcG9IeExyVlZ5S0xmN3h6VWJ3cG1uTW9QS2NKanYKMXN4bG5BMFhWcEwrZk1RN3RoV3dkOUZuSDBpOS8vcCs0c0dmeXdJREFRQUJBb0lCQUNIUngyQ0NOQzQ3YTlnLwpETi9lczF5TDNnRkpKRzhYdFFYVVZCSmxsRGtxNVIrWkpTUmIwRU05WFMyL3ZtckM2VityWGNHRitQbjVVYThQCjJzRHBDRzZzUVZ4d0ttV1RETXBTWnZwOVpWSHlWOGsvcXE0MjREWmZzUW9HaVR2UjBQRk5tQVhKQmswTUNSUDAKbmNXV3llNG9ReVdjV01LS1MwVkpiNllyUUpQd01lYVpwbkxEUGsvUDFhZnZyVkxHMG81SXRZNUxGa1dHaVdTYgpDbCtwOERGbytSWlFmVW1ERzdEY2hPWHIvZTJvd1NEODFIV2N3SXlzUlZxcGxPL3d4M2xuMjJIaUR5dVVxWTN4CmNQS2w5RHZ6c0I1NzZVU09MS0IvSGkvTjNIemc1bCt2V1MzZVZYeXovWlZYRnkrY3NkVkV6eG03QjA4QWlZK1UKRmo3Q3hjRUNnWUVBLzVDMkRWazMwQXUzRElYTnpxalFXUWJYV3BsWG5MNFU1NUJsUExYSWt3QlRHVU4rNFlOMQppQUNOM00wMUkyVnRHQ1B4a2pVbTg1WWxMc2tJYitaNGpyeW9NWk5XQzd1dzNyQ01LYit4aCtmZmdpdWNjSnRMClBMWGNsU203NzFBQ2FBT2FOR0R5RkduK3V3UzM5WDZ6MGJvaXIzc1I2NkFkVGx6TzJVYlhDNnNDZ1lFQTJmeWQKemhaYXRaMGxsYnZrcHdTbnozOEd5aWpnQjI1NmNyQ1dBSFo1dmwrVndvZ2Y0ZnllT0tacTFIalZkVSs3cUJOUgpEcGJDYVlkQWEwTXdMdXZ2Ti9jWVROVkpYUlM2S2ZOL3ZLUXBFQVFSMXN4L29Rd2s5TW9lbjJoSFoxVnBzM0pCClYrdVk3cDE0bVYxR2JIdjM1V3hQeXdKR1FWdlZiMklVWnNaK25HRUNnWUVBNVYwNUpxM0YyNkJIL3FNdjNLUEIKcWNUc0RsSEZRZFdPNld5OGowb080Mi9OSk1WZzRJQ2RRUnhPTmJhdVZFQTVNd3MvU1pzT2hGdGlyNlNaUCtTMgptbFJURjN0R0pHMmxCWmVwaythSkxKSThGSldUWjdUWVIzcG9xQzYyanNkZUFZQUtLNncrVjNmeHVHTTV2c2lpCkZqNVoxdWc3WXg5bWJlZjVkU09RNk5VQ2dZQlBWRGx4aUgwV1hzd1F3OElnYmZkTDhlUmNxYWR0ek96TzFDaWkKbm5zTHB1bHZVKzZXWlVLSFJ6alZmZXZndDFXSmd3NGFpdzdSTEtGcTU1YWZYTWsveXJLVE00TnhWbHV4YktYdAoxcWdDNWhnLzNVZ05LY2hCTlZVVG1mVnlTNGtkL3RSODFJWmhQL2xsaHFaY1VIa1VpdWcyN3VyMldoOUFXNmNsCkI5T0h3UUtCZ1FEekt2YzMvWDZ6NzdMeUFqb1BIZUpIbXQyL2tSWllJQjNmUUlsRkg0R3JoVUg1TXdLNklIeUkKWGxPUU53ZHVwdm5QaXlHS0dYeUwvcHJSVGdxQXpGMUFPNW0xWG8wVlJnMVZTeGp6Y1RPTU0zVGpnYU5GYmlMdwpreUovZjlhdzhrUTU2RFA2OWlzV1BKaVUyQko1blZLUTJPVEJwSHNTa2h5eS94amZaT29zbFE9PQotLS0tLUVORCBSU0EgUFJJVkFURSBLRVktLS0tLQo="

// TestLoad is table-driven over NARVI_STAGE values: each of the three
// valid stages succeeds, an invalid one fails fast with a
// *platform.InvalidStageError, and unset fails fast with a
// *platform.MissingRequiredEnvError (NARVI_STAGE has no safe default --
// see internal/platform/config.go's own envVarName doc comment: a
// production deploy that forgets to set it must never silently boot as
// StageDevelopment, since that would weaken every auth cookie's Secure
// attribute).
func TestLoad(t *testing.T) {
	tests := []struct {
		name      string
		envVal    string // value passed to t.Setenv; "" also covers "unset" (os.Getenv returns "" either way)
		wantStage platform.Stage
		wantErr   bool
		wantUnset bool // true only for the "unset" case: expect *MissingRequiredEnvError, not *InvalidStageError
	}{
		{name: "unset fails fast", envVal: "", wantErr: true, wantUnset: true},
		{name: "development", envVal: "development", wantStage: platform.StageDevelopment},
		{name: "staging", envVal: "staging", wantStage: platform.StageStaging},
		{name: "production", envVal: "production", wantStage: platform.StageProduction},
		{name: "bogus", envVal: "bogus", wantErr: true},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			setRequiredEnv(t)
			t.Setenv("NARVI_STAGE", tc.envVal)

			cfg, err := platform.Load()

			if tc.wantErr {
				if err == nil {
					t.Fatalf("Load() error = nil, want error for NARVI_STAGE=%q", tc.envVal)
				}
				if tc.wantUnset {
					var missErr *platform.MissingRequiredEnvError
					if !errors.As(err, &missErr) {
						t.Fatalf("Load() error = %v, want *platform.MissingRequiredEnvError", err)
					}
					if missErr.EnvVar != "NARVI_STAGE" {
						t.Fatalf("MissingRequiredEnvError.EnvVar = %q, want %q", missErr.EnvVar, "NARVI_STAGE")
					}
					if cfg != nil {
						t.Fatalf("Load() cfg = %+v, want nil on error", cfg)
					}
					return
				}
				var invErr *platform.InvalidStageError
				if !errors.As(err, &invErr) {
					t.Fatalf("Load() error = %v, want *platform.InvalidStageError", err)
				}
				if invErr.Value != tc.envVal {
					t.Fatalf("InvalidStageError.Value = %q, want %q", invErr.Value, tc.envVal)
				}
				if cfg != nil {
					t.Fatalf("Load() cfg = %+v, want nil on error", cfg)
				}
				return
			}

			if err != nil {
				t.Fatalf("Load() error = %v, want nil", err)
			}
			if cfg == nil {
				t.Fatal("Load() cfg = nil, want non-nil on success")
			}
			if cfg.Stage != tc.wantStage {
				t.Fatalf("Load().Stage = %q, want %q", cfg.Stage, tc.wantStage)
			}
			if err := cfg.Timeouts.Validate(); err != nil {
				t.Fatalf("Load().Timeouts.Validate() = %v, want nil", err)
			}
			if cfg.LogLevel != slog.LevelInfo {
				t.Fatalf("Load().LogLevel = %v, want %v (NARVI_LOG_LEVEL unset in this test)", cfg.LogLevel, slog.LevelInfo)
			}
		})
	}
}

// TestLoadMakeDevEnv proves config.Load() succeeds when called with
// exactly the env vars the Makefile's own `dev` target sets (including its
// NARVI_STAGE=development line, added alongside the pre-existing
// NARVI_DATABASE_URL/NARVI_HMAC_* lines) plus this codebase's own other
// required vars, supplied here via setRequiredEnv's own generic
// placeholders rather than the Makefile's real literal values --
// TestLoadMakefileDevTargetValues below is the one that asserts against the
// Makefile's own complete, real literal env-var set (GitHub OAuth, Modal,
// token encryption key, allowlist all included, since a later batch closed
// the gap this comment used to describe); this test's own narrower job is
// just confirming NARVI_STAGE itself keeps Load() passing.
func TestLoadMakeDevEnv(t *testing.T) {
	setRequiredEnv(t)
	t.Setenv("NARVI_STAGE", "development")
	t.Setenv("NARVI_DATABASE_URL", "postgres://narvi:narvi@localhost:5432/narvi?sslmode=disable")
	t.Setenv("NARVI_HMAC_SANDBOX_SECRET", "dev-only-insecure-sandbox-secret")
	t.Setenv("NARVI_HMAC_BOTS_SECRET", "dev-only-insecure-bots-secret")
	t.Setenv("NARVI_HMAC_WEBHOOK_SECRET", "dev-only-insecure-webhook-secret")

	cfg, err := platform.Load()
	if err != nil {
		t.Fatalf("Load() error = %v, want nil (make dev's own env vars must be sufficient)", err)
	}
	if cfg.Stage != platform.StageDevelopment {
		t.Fatalf("Load().Stage = %q, want %q", cfg.Stage, platform.StageDevelopment)
	}
}

// TestLoadLogLevel is table-driven over NARVI_LOG_LEVEL values: unset, each
// of the four valid levels (including mixed-case, to cover the
// case-insensitive requirement), and a bogus one. Load must succeed for the
// first six and fail fast with a *platform.InvalidLogLevelError for the
// last.
func TestLoadLogLevel(t *testing.T) {
	tests := []struct {
		name      string
		envVal    string // value passed to t.Setenv; "" also covers "unset"
		wantLevel slog.Level
		wantErr   bool
	}{
		{name: "unset defaults to info", envVal: "", wantLevel: slog.LevelInfo},
		{name: "debug", envVal: "debug", wantLevel: slog.LevelDebug},
		{name: "info", envVal: "info", wantLevel: slog.LevelInfo},
		{name: "warn", envVal: "warn", wantLevel: slog.LevelWarn},
		{name: "error", envVal: "error", wantLevel: slog.LevelError},
		{name: "mixed case is accepted", envVal: "WaRn", wantLevel: slog.LevelWarn},
		{name: "bogus", envVal: "verbose", wantErr: true},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			setRequiredEnv(t)
			t.Setenv("NARVI_LOG_LEVEL", tc.envVal)

			cfg, err := platform.Load()

			if tc.wantErr {
				if err == nil {
					t.Fatalf("Load() error = nil, want error for NARVI_LOG_LEVEL=%q", tc.envVal)
				}
				var invErr *platform.InvalidLogLevelError
				if !errors.As(err, &invErr) {
					t.Fatalf("Load() error = %v, want *platform.InvalidLogLevelError", err)
				}
				if invErr.Value != tc.envVal {
					t.Fatalf("InvalidLogLevelError.Value = %q, want %q", invErr.Value, tc.envVal)
				}
				if cfg != nil {
					t.Fatalf("Load() cfg = %+v, want nil on error", cfg)
				}
				return
			}

			if err != nil {
				t.Fatalf("Load() error = %v, want nil", err)
			}
			if cfg == nil {
				t.Fatal("Load() cfg = nil, want non-nil on success")
			}
			if cfg.LogLevel != tc.wantLevel {
				t.Fatalf("Load().LogLevel = %v, want %v", cfg.LogLevel, tc.wantLevel)
			}
		})
	}
}

// TestLoadDatabaseURL is table-driven over NARVI_DATABASE_URL: set (Load
// succeeds and threads the value through) and unset (Load fails fast with a
// *platform.MissingRequiredEnvError naming the env var — §5.2-adjacent
// "fail-fast if empty", no DSN-parses validation attempted here).
func TestLoadDatabaseURL(t *testing.T) {
	tests := []struct {
		name    string
		envVal  string
		wantErr bool
	}{
		{name: "set", envVal: "postgres://narvi:narvi@localhost:5432/narvi?sslmode=disable"},
		{name: "unset", envVal: "", wantErr: true},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			setRequiredEnv(t)
			t.Setenv("NARVI_DATABASE_URL", tc.envVal)

			cfg, err := platform.Load()

			if tc.wantErr {
				if err == nil {
					t.Fatalf("Load() error = nil, want error for NARVI_DATABASE_URL=%q", tc.envVal)
				}
				var missErr *platform.MissingRequiredEnvError
				if !errors.As(err, &missErr) {
					t.Fatalf("Load() error = %v, want *platform.MissingRequiredEnvError", err)
				}
				if missErr.EnvVar != "NARVI_DATABASE_URL" {
					t.Fatalf("MissingRequiredEnvError.EnvVar = %q, want %q", missErr.EnvVar, "NARVI_DATABASE_URL")
				}
				if cfg != nil {
					t.Fatalf("Load() cfg = %+v, want nil on error", cfg)
				}
				return
			}

			if err != nil {
				t.Fatalf("Load() error = %v, want nil", err)
			}
			if cfg.DatabaseURL != tc.envVal {
				t.Fatalf("Load().DatabaseURL = %q, want %q", cfg.DatabaseURL, tc.envVal)
			}
		})
	}
}

// TestLoadHTTPAddr is table-driven over NARVI_HTTP_ADDR: unset (defaults to
// ":8080") and set (threaded through as-is). Unlike DatabaseURL, this is
// optional -- Load must succeed either way.
func TestLoadHTTPAddr(t *testing.T) {
	tests := []struct {
		name   string
		envVal string
		want   string
	}{
		{name: "unset defaults to :8080", envVal: "", want: ":8080"},
		{name: "set", envVal: ":9090", want: ":9090"},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			setRequiredEnv(t)
			t.Setenv("NARVI_HTTP_ADDR", tc.envVal)

			cfg, err := platform.Load()
			if err != nil {
				t.Fatalf("Load() error = %v, want nil", err)
			}
			if cfg.HTTPAddr != tc.want {
				t.Fatalf("Load().HTTPAddr = %q, want %q", cfg.HTTPAddr, tc.want)
			}
		})
	}
}

// TestLoadDBPoolMaxConns covers the optional NARVI_DB_POOL_MAX_CONNS:
// unset defaults to defaultDBPoolMaxConns (20 -- deliberately NOT pgxpool's
// own CPU-tied default, see dbPoolMaxConnsEnvVarName's own doc comment), an
// explicit positive integer threads through, and a non-integer or
// non-positive value fails fast with *platform.InvalidDBPoolMaxConnsError.
func TestLoadDBPoolMaxConns(t *testing.T) {
	t.Run("unset defaults to 20", func(t *testing.T) {
		setRequiredEnv(t)
		t.Setenv("NARVI_DB_POOL_MAX_CONNS", "")

		cfg, err := platform.Load()
		if err != nil {
			t.Fatalf("Load() error = %v, want nil (this override is optional)", err)
		}
		if cfg.DBPoolMaxConns != 20 {
			t.Errorf("Load().DBPoolMaxConns = %d, want 20", cfg.DBPoolMaxConns)
		}
	})

	t.Run("explicit override threads through", func(t *testing.T) {
		setRequiredEnv(t)
		t.Setenv("NARVI_DB_POOL_MAX_CONNS", "50")

		cfg, err := platform.Load()
		if err != nil {
			t.Fatalf("Load() error = %v, want nil", err)
		}
		if cfg.DBPoolMaxConns != 50 {
			t.Errorf("Load().DBPoolMaxConns = %d, want 50", cfg.DBPoolMaxConns)
		}
	})

	for _, tc := range []struct {
		name   string
		envVal string
	}{
		{name: "not an integer", envVal: "not-a-number"},
		{name: "zero", envVal: "0"},
		{name: "negative", envVal: "-5"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			setRequiredEnv(t)
			t.Setenv("NARVI_DB_POOL_MAX_CONNS", tc.envVal)

			cfg, err := platform.Load()
			if err == nil {
				t.Fatalf("Load() error = nil, want error for NARVI_DB_POOL_MAX_CONNS=%q", tc.envVal)
			}
			var poolErr *platform.InvalidDBPoolMaxConnsError
			if !errors.As(err, &poolErr) {
				t.Fatalf("Load() error = %v, want *platform.InvalidDBPoolMaxConnsError", err)
			}
			if poolErr.Value != tc.envVal {
				t.Fatalf("InvalidDBPoolMaxConnsError.Value = %q, want %q", poolErr.Value, tc.envVal)
			}
			if cfg != nil {
				t.Fatalf("Load() cfg = %+v, want nil on error", cfg)
			}
		})
	}
}

// TestLoadHMACSecrets is table-driven over each of the three per-direction
// HMAC secret env vars, individually unset: Load must fail fast with a
// *platform.InvalidHMACSecretError naming that exact env var (not a
// generic error, and not silently defaulted for any direction -- §5.2). A
// final subtest confirms Load succeeds and threads all three values through
// when every direction's secret is set.
func TestLoadHMACSecrets(t *testing.T) {
	tests := []struct {
		name   string
		envVar string
	}{
		{name: "sandbox secret missing", envVar: "NARVI_HMAC_SANDBOX_SECRET"},
		{name: "bots secret missing", envVar: "NARVI_HMAC_BOTS_SECRET"},
		{name: "webhook secret missing", envVar: "NARVI_HMAC_WEBHOOK_SECRET"},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			setRequiredEnv(t)
			t.Setenv(tc.envVar, "")

			cfg, err := platform.Load()
			if err == nil {
				t.Fatalf("Load() error = nil, want error for %s=%q", tc.envVar, "")
			}
			var hmacErr *platform.InvalidHMACSecretError
			if !errors.As(err, &hmacErr) {
				t.Fatalf("Load() error = %v, want *platform.InvalidHMACSecretError", err)
			}
			if hmacErr.EnvVar != tc.envVar {
				t.Fatalf("InvalidHMACSecretError.EnvVar = %q, want %q", hmacErr.EnvVar, tc.envVar)
			}
			if cfg != nil {
				t.Fatalf("Load() cfg = %+v, want nil on error", cfg)
			}
		})
	}

	t.Run("all three set succeeds", func(t *testing.T) {
		setRequiredEnv(t)

		cfg, err := platform.Load()
		if err != nil {
			t.Fatalf("Load() error = %v, want nil", err)
		}
		if cfg.HMACSandboxSecret != "test-sandbox-secret" {
			t.Fatalf("Load().HMACSandboxSecret = %q, want %q", cfg.HMACSandboxSecret, "test-sandbox-secret")
		}
		if cfg.HMACBotsSecret != "test-bots-secret" {
			t.Fatalf("Load().HMACBotsSecret = %q, want %q", cfg.HMACBotsSecret, "test-bots-secret")
		}
		if cfg.HMACWebhookSecret != "test-webhook-secret" {
			t.Fatalf("Load().HMACWebhookSecret = %q, want %q", cfg.HMACWebhookSecret, "test-webhook-secret")
		}
	})
}

// TestLoadHMACSecretsAllMissing proves Load reports all three missing
// direction secrets together (via errors.Join), not just the first one it
// happens to check.
func TestLoadHMACSecretsAllMissing(t *testing.T) {
	t.Setenv("NARVI_DATABASE_URL", "postgres://narvi:narvi@localhost:5432/narvi_test?sslmode=disable")
	t.Setenv("NARVI_HMAC_SANDBOX_SECRET", "")
	t.Setenv("NARVI_HMAC_BOTS_SECRET", "")
	t.Setenv("NARVI_HMAC_WEBHOOK_SECRET", "")

	_, err := platform.Load()
	if err == nil {
		t.Fatal("Load() error = nil, want error")
	}

	joined, ok := err.(interface{ Unwrap() []error })
	if !ok {
		t.Fatalf("Load() error %v does not support errors.Join unwrapping", err)
	}

	gotEnvVars := map[string]bool{}
	for _, e := range joined.Unwrap() {
		var hmacErr *platform.InvalidHMACSecretError
		if errors.As(e, &hmacErr) {
			gotEnvVars[hmacErr.EnvVar] = true
		}
	}

	for _, want := range []string{
		"NARVI_HMAC_SANDBOX_SECRET",
		"NARVI_HMAC_BOTS_SECRET",
		"NARVI_HMAC_WEBHOOK_SECRET",
	} {
		if !gotEnvVars[want] {
			t.Errorf("Load() did not report missing %q; got: %v", want, gotEnvVars)
		}
	}
	if len(gotEnvVars) != 3 {
		t.Errorf("Load() reported %d distinct missing HMAC secrets, want exactly 3 (got: %v)", len(gotEnvVars), gotEnvVars)
	}
}

// TestLoadGitHubOAuthConfig is table-driven over NARVI_GITHUB_CLIENT_ID /
// NARVI_GITHUB_CLIENT_SECRET / NARVI_PUBLIC_BASE_URL, each individually
// unset: Load must fail fast with a *platform.MissingRequiredEnvError
// naming that exact env var. A final subtest confirms Load succeeds and
// threads all three values through when every one is set.
func TestLoadGitHubOAuthConfig(t *testing.T) {
	tests := []struct {
		name   string
		envVar string
	}{
		{name: "client id missing", envVar: "NARVI_GITHUB_CLIENT_ID"},
		{name: "client secret missing", envVar: "NARVI_GITHUB_CLIENT_SECRET"},
		{name: "public base url missing", envVar: "NARVI_PUBLIC_BASE_URL"},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			setRequiredEnv(t)
			t.Setenv(tc.envVar, "")

			cfg, err := platform.Load()
			if err == nil {
				t.Fatalf("Load() error = nil, want error for %s=%q", tc.envVar, "")
			}
			var missErr *platform.MissingRequiredEnvError
			if !errors.As(err, &missErr) {
				t.Fatalf("Load() error = %v, want *platform.MissingRequiredEnvError", err)
			}
			if missErr.EnvVar != tc.envVar {
				t.Fatalf("MissingRequiredEnvError.EnvVar = %q, want %q", missErr.EnvVar, tc.envVar)
			}
			if cfg != nil {
				t.Fatalf("Load() cfg = %+v, want nil on error", cfg)
			}
		})
	}

	t.Run("all three set succeeds", func(t *testing.T) {
		setRequiredEnv(t)

		cfg, err := platform.Load()
		if err != nil {
			t.Fatalf("Load() error = %v, want nil", err)
		}
		if cfg.GitHubClientID != "test-github-client-id" {
			t.Errorf("Load().GitHubClientID = %q, want %q", cfg.GitHubClientID, "test-github-client-id")
		}
		if cfg.GitHubClientSecret != "test-github-client-secret" {
			t.Errorf("Load().GitHubClientSecret = %q, want %q", cfg.GitHubClientSecret, "test-github-client-secret")
		}
		if cfg.PublicBaseURL != "http://localhost:8080" {
			t.Errorf("Load().PublicBaseURL = %q, want %q", cfg.PublicBaseURL, "http://localhost:8080")
		}
	})
}

// TestLoadModalConfig mirrors TestLoadGitHubOAuthConfig's own table shape:
// NARVI_MODAL_BASE_URL/NARVI_MODAL_AUTH_TOKEN are each individually
// required (§9.3, "e2e happy path" -- this Step is the SandboxProvider's
// first real production caller), NARVI_MODAL_EGRESS_PROXY_URL stays
// optional.
func TestLoadModalConfig(t *testing.T) {
	tests := []struct {
		name   string
		envVar string
	}{
		{name: "base url missing", envVar: "NARVI_MODAL_BASE_URL"},
		{name: "auth token missing", envVar: "NARVI_MODAL_AUTH_TOKEN"},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			setRequiredEnv(t)
			t.Setenv(tc.envVar, "")

			cfg, err := platform.Load()
			if err == nil {
				t.Fatalf("Load() error = nil, want error for %s=%q", tc.envVar, "")
			}
			var missErr *platform.MissingRequiredEnvError
			if !errors.As(err, &missErr) {
				t.Fatalf("Load() error = %v, want *platform.MissingRequiredEnvError", err)
			}
			if missErr.EnvVar != tc.envVar {
				t.Fatalf("MissingRequiredEnvError.EnvVar = %q, want %q", missErr.EnvVar, tc.envVar)
			}
			if cfg != nil {
				t.Fatalf("Load() cfg = %+v, want nil on error", cfg)
			}
		})
	}

	t.Run("both required set, proxy optional, succeeds", func(t *testing.T) {
		setRequiredEnv(t)

		cfg, err := platform.Load()
		if err != nil {
			t.Fatalf("Load() error = %v, want nil", err)
		}
		if cfg.ModalBaseURL != "https://modal.example.test" {
			t.Errorf("Load().ModalBaseURL = %q, want %q", cfg.ModalBaseURL, "https://modal.example.test")
		}
		if cfg.ModalAuthToken != "test-modal-auth-token" {
			t.Errorf("Load().ModalAuthToken = %q, want %q", cfg.ModalAuthToken, "test-modal-auth-token")
		}
		if cfg.ModalEgressProxyURL != "" {
			t.Errorf("Load().ModalEgressProxyURL = %q, want empty (unset in this test)", cfg.ModalEgressProxyURL)
		}
	})
}

// TestLoadGitHubWebhookConfig mirrors TestLoadModalConfig's own table
// shape: NARVI_GITHUB_WEBHOOK_SECRET/NARVI_GITHUB_BOT_HANDLE (
// "GitHub ingress", §8.2) are each individually required -- never
// defaulted, matching every other secret/credential this file already
// reads.
func TestLoadGitHubWebhookConfig(t *testing.T) {
	tests := []struct {
		name   string
		envVar string
	}{
		{name: "webhook secret missing", envVar: "NARVI_GITHUB_WEBHOOK_SECRET"},
		{name: "bot handle missing", envVar: "NARVI_GITHUB_BOT_HANDLE"},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			setRequiredEnv(t)
			t.Setenv(tc.envVar, "")

			cfg, err := platform.Load()
			if err == nil {
				t.Fatalf("Load() error = nil, want error for %s=%q", tc.envVar, "")
			}
			var missErr *platform.MissingRequiredEnvError
			if !errors.As(err, &missErr) {
				t.Fatalf("Load() error = %v, want *platform.MissingRequiredEnvError", err)
			}
			if missErr.EnvVar != tc.envVar {
				t.Fatalf("MissingRequiredEnvError.EnvVar = %q, want %q", missErr.EnvVar, tc.envVar)
			}
			if cfg != nil {
				t.Fatalf("Load() cfg = %+v, want nil on error", cfg)
			}
		})
	}

	t.Run("both set, succeeds", func(t *testing.T) {
		setRequiredEnv(t)

		cfg, err := platform.Load()
		if err != nil {
			t.Fatalf("Load() error = %v, want nil", err)
		}
		if cfg.GitHubWebhookSecret != "test-github-webhook-secret" {
			t.Errorf("Load().GitHubWebhookSecret = %q, want %q", cfg.GitHubWebhookSecret, "test-github-webhook-secret")
		}
		if cfg.GitHubBotHandle != "test-bot" {
			t.Errorf("Load().GitHubBotHandle = %q, want %q", cfg.GitHubBotHandle, "test-bot")
		}
	})
}

// TestLoadIngressEnabled covers §12.5's own ingress-surface-optionality
// decision: NARVI_INGRESS_ENABLED gates which of the three ingress
// surfaces' full credential sets Load actually enforces.
func TestLoadIngressEnabled(t *testing.T) {
	t.Run("unset enables all three (byte-for-byte no-op for every existing deployment)", func(t *testing.T) {
		setRequiredEnv(t)
		// Deliberately not set at all (t.Setenv is never called for this
		// var in this sub-test) -- proves the DEFAULT, not merely a
		// "happens to equal a set value" coincidence.

		cfg, err := platform.Load()
		if err != nil {
			t.Fatalf("Load() error = %v, want nil", err)
		}
		for _, p := range integrations.Providers {
			if !cfg.IngressEnabled[p] {
				t.Errorf("Load().IngressEnabled[%q] = false, want true when NARVI_INGRESS_ENABLED is unset", p)
			}
		}
	})

	t.Run("explicitly empty disables all three, and their secrets become optional", func(t *testing.T) {
		setRequiredEnv(t)
		t.Setenv("NARVI_INGRESS_ENABLED", "")
		// With GitHub ingress excluded, the outbound axis must be declared
		// (§12.5's rule R1) -- declared off here, the shape of every
		// deployment that narrowed ingress before the axes were split.
		t.Setenv("NARVI_OUTBOUND_ENABLED", "")
		// Blank out every ingress-surface secret setRequiredEnv set --
		// proves Load no longer enforces any of them once all three
		// surfaces are explicitly disabled.
		t.Setenv("NARVI_GITHUB_WEBHOOK_SECRET", "")
		t.Setenv("NARVI_GITHUB_BOT_HANDLE", "")
		t.Setenv("NARVI_GITHUB_BOT_TOKEN", "")
		t.Setenv("NARVI_LINEAR_WEBHOOK_SECRET", "")
		t.Setenv("NARVI_LINEAR_CLIENT_ID", "")
		t.Setenv("NARVI_LINEAR_CLIENT_SECRET", "")
		t.Setenv("NARVI_LINEAR_DEFAULT_REPO_NAME", "")
		t.Setenv("NARVI_LINEAR_DEFAULT_REPO_URL", "")
		t.Setenv("NARVI_SLACK_SIGNING_SECRET", "")
		t.Setenv("NARVI_SLACK_BOT_TOKEN", "")

		cfg, err := platform.Load()
		if err != nil {
			t.Fatalf("Load() error = %v, want nil (every ingress surface explicitly disabled, none of their secrets should be enforced)", err)
		}
		for _, p := range integrations.Providers {
			if cfg.IngressEnabled[p] {
				t.Errorf("Load().IngressEnabled[%q] = true, want false when NARVI_INGRESS_ENABLED=\"\"", p)
			}
		}
	})

	t.Run("naming exactly one surface enables only that one", func(t *testing.T) {
		setRequiredEnv(t)
		t.Setenv("NARVI_INGRESS_ENABLED", "github")
		// Slack/Linear secrets are irrelevant once their surface is
		// disabled -- blank them out to prove Load truly does not check
		// them, not merely that setRequiredEnv happened to leave valid
		// values behind.
		t.Setenv("NARVI_LINEAR_WEBHOOK_SECRET", "")
		t.Setenv("NARVI_LINEAR_CLIENT_ID", "")
		t.Setenv("NARVI_LINEAR_CLIENT_SECRET", "")
		t.Setenv("NARVI_LINEAR_DEFAULT_REPO_NAME", "")
		t.Setenv("NARVI_LINEAR_DEFAULT_REPO_URL", "")
		t.Setenv("NARVI_SLACK_SIGNING_SECRET", "")
		t.Setenv("NARVI_SLACK_BOT_TOKEN", "")

		cfg, err := platform.Load()
		if err != nil {
			t.Fatalf("Load() error = %v, want nil (only GitHub is enabled; Slack/Linear secrets must not be enforced)", err)
		}
		if !cfg.IngressEnabled[integrations.ProviderGitHub] {
			t.Error("Load().IngressEnabled[github] = false, want true")
		}
		if cfg.IngressEnabled[integrations.ProviderSlack] {
			t.Error("Load().IngressEnabled[slack] = true, want false")
		}
		if cfg.IngressEnabled[integrations.ProviderLinear] {
			t.Error("Load().IngressEnabled[linear] = true, want false")
		}
	})

	t.Run("naming a surface without its full credential set is a loud boot failure", func(t *testing.T) {
		setRequiredEnv(t)
		t.Setenv("NARVI_INGRESS_ENABLED", "slack")
		t.Setenv("NARVI_SLACK_BOT_TOKEN", "") // Slack enabled but incomplete.

		_, err := platform.Load()
		if err == nil {
			t.Fatal("Load() error = nil, want error (Slack is named enabled but missing a required secret)")
		}
		var missErr *platform.MissingRequiredEnvError
		if !errors.As(err, &missErr) {
			t.Fatalf("Load() error = %v, want *platform.MissingRequiredEnvError", err)
		}
		if missErr.EnvVar != "NARVI_SLACK_BOT_TOKEN" {
			t.Errorf("MissingRequiredEnvError.EnvVar = %q, want %q", missErr.EnvVar, "NARVI_SLACK_BOT_TOKEN")
		}
	})

	t.Run("an unrecognized entry fails loudly rather than being silently dropped", func(t *testing.T) {
		setRequiredEnv(t)
		t.Setenv("NARVI_INGRESS_ENABLED", "slack,slcak")

		_, err := platform.Load()
		if err == nil {
			t.Fatal("Load() error = nil, want error (a typo'd surface name must never be silently ignored)")
		}
		var invErr *platform.InvalidIngressEnabledError
		if !errors.As(err, &invErr) {
			t.Fatalf("Load() error = %v, want *platform.InvalidIngressEnabledError", err)
		}
		if invErr.Value != "slcak" {
			t.Errorf("InvalidIngressEnabledError.Value = %q, want %q", invErr.Value, "slcak")
		}
	})

	t.Run("all three named explicitly is identical to unset", func(t *testing.T) {
		setRequiredEnv(t)
		t.Setenv("NARVI_INGRESS_ENABLED", "slack,linear,github")

		cfg, err := platform.Load()
		if err != nil {
			t.Fatalf("Load() error = %v, want nil", err)
		}
		for _, p := range integrations.Providers {
			if !cfg.IngressEnabled[p] {
				t.Errorf("Load().IngressEnabled[%q] = false, want true", p)
			}
		}
	})
}

// TestLoadRWXPreviewsRequireGitHubOutbound covers
// RWXPreviewsRequireGitHubOutboundError (§12.5's rule R6):
// NARVI_RWX_ACCESS_TOKEN configures an explicit opt-in into RWX previews
// (§4.1.1/§4.1.2), whose GitHub half (the preview link, a commit status
// posted as the bot) can only ever work with GitHub outbound on. The
// refusal is keyed on the outbound axis, never on ingress: with GitHub
// ingress off but outbound on, previews boot fine.
func TestLoadRWXPreviewsRequireGitHubOutbound(t *testing.T) {
	tests := []struct {
		name     string
		ingress  *string // nil leaves NARVI_INGRESS_ENABLED unset
		outbound *string // nil leaves NARVI_OUTBOUND_ENABLED unset
		rwx      string
		wantRWX  bool // want *RWXPreviewsRequireGitHubOutboundError
		wantOK   bool
		// wantUndeclaredAlone: the outbound axis is undeclared (rule R1),
		// so R6 -- keyed on that axis -- is not evaluated, and
		// UndeclaredOutboundError is the one error reported.
		wantUndeclaredAlone bool
	}{
		{name: "RWX set, outbound off, ingress off: refused", ingress: ptr("slack,linear"), outbound: ptr(""), rwx: "test-rwx-access-token", wantRWX: true},
		{name: "RWX set, outbound on, ingress off: boots", ingress: ptr("slack,linear"), outbound: ptr("github"), rwx: "test-rwx-access-token", wantOK: true},
		{name: "RWX set, outbound defaulted on by GitHub ingress: boots", rwx: "test-rwx-access-token", wantOK: true},
		{name: "RWX unset, outbound off, ingress off: boots", ingress: ptr("slack,linear"), outbound: ptr(""), wantOK: true},
		{name: "RWX set, outbound undeclared, ingress off: the undeclared axis alone", ingress: ptr("slack,linear"), rwx: "test-rwx-access-token", wantUndeclaredAlone: true},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			setRequiredEnv(t)
			setOrUnsetEnv(t, "NARVI_INGRESS_ENABLED", tc.ingress)
			setOrUnsetEnv(t, "NARVI_OUTBOUND_ENABLED", tc.outbound)
			t.Setenv("NARVI_RWX_ACCESS_TOKEN", tc.rwx)
			if tc.ingress != nil {
				// GitHub ingress is off in every row that sets ingress --
				// blank its secrets to prove the outcome is about the
				// RWX/outbound combination, not a leftover ingress secret.
				t.Setenv("NARVI_GITHUB_WEBHOOK_SECRET", "")
				t.Setenv("NARVI_GITHUB_BOT_HANDLE", "")
			}

			cfg, err := platform.Load()
			var rwxErr *platform.RWXPreviewsRequireGitHubOutboundError
			if got := errors.As(err, &rwxErr); got != tc.wantRWX {
				t.Fatalf("Load() error = %v; errors.As(*RWXPreviewsRequireGitHubOutboundError) = %v, want %v", err, got, tc.wantRWX)
			}
			if tc.wantUndeclaredAlone {
				leaves := flattenJoinedErrors(err)
				var undErr *platform.UndeclaredOutboundError
				if len(leaves) != 1 || !errors.As(leaves[0], &undErr) {
					t.Fatalf("Load() error = %v, want *UndeclaredOutboundError alone", err)
				}
			}
			if tc.wantOK {
				if err != nil {
					t.Fatalf("Load() error = %v, want nil", err)
				}
				if cfg.RWXAccessToken != tc.rwx {
					t.Errorf("Load().RWXAccessToken = %q, want %q", cfg.RWXAccessToken, tc.rwx)
				}
			}
		})
	}
}

// ptr returns a pointer to s, for the table rows above and below that
// distinguish an unset variable (nil) from one set to a value, "" included.
func ptr(s string) *string { return &s }

// setOrUnsetEnv sets key to *value for the calling test, or makes sure it
// is UNSET when value is nil -- the distinction NARVI_INGRESS_ENABLED and
// NARVI_OUTBOUND_ENABLED both depend on. t.Setenv first, so the test's
// cleanup restores whatever the process had, then os.Unsetenv.
func setOrUnsetEnv(t *testing.T, key string, value *string) {
	t.Helper()
	if value != nil {
		t.Setenv(key, *value)
		return
	}
	t.Setenv(key, "")
	if err := os.Unsetenv(key); err != nil {
		t.Fatalf("unset %s: %v", key, err)
	}
}

// TestLoadOutboundAxis is §12.5's outbound-axis decision table: every
// combination of GitHub ingress (on: unset or "github"; off: "slack,linear"
// or ""), NARVI_OUTBOUND_ENABLED (unset, "github", "") and the bot token
// (set, empty), with the exact errors rules R1-R5 promise -- and, as
// importantly, the errors they promise NOT to add beside them ("only"
// rows). Every ingress-on case runs under both of its spellings, and
// every ingress-off case under both of its, so a rule accidentally keyed
// on how ingress was spelled rather than on whether it includes github
// shows up as a failing row.
func TestLoadOutboundAxis(t *testing.T) {
	type want int
	const (
		wantOn         want = iota // boots, GitHubOutbound non-nil with the token
		wantOff                    // boots, GitHubOutbound nil
		wantMissing                // only *MissingRequiredEnvError{NARVI_GITHUB_BOT_TOKEN, RequiredBy set}
		wantRequiresO              // only *GitHubIngressRequiresOutboundError
		wantUndeclared             // only *UndeclaredOutboundError
	)
	ingressOn := []*string{nil, ptr("github")}
	ingressOff := []*string{ptr("slack,linear"), ptr("")}

	rows := []struct {
		ingressOn bool
		outbound  *string
		token     string
		want      want
	}{
		{true, ptr("github"), "tok", wantOn},
		{true, ptr("github"), "", wantMissing},
		{true, ptr(""), "tok", wantRequiresO},
		{true, ptr(""), "", wantRequiresO},
		{true, nil, "tok", wantOn},
		{true, nil, "", wantMissing},
		{false, ptr("github"), "tok", wantOn},
		{false, ptr("github"), "", wantMissing},
		{false, ptr(""), "tok", wantOff},
		{false, ptr(""), "", wantOff},
		{false, nil, "tok", wantUndeclared},
		{false, nil, "", wantUndeclared},
	}

	label := func(v *string) string {
		if v == nil {
			return "unset"
		}
		return strconv.Quote(*v)
	}

	for _, row := range rows {
		spellings := ingressOff
		if row.ingressOn {
			spellings = ingressOn
		}
		for _, ingress := range spellings {
			name := "ingress=" + label(ingress) + "/outbound=" + label(row.outbound) + "/token=" + strconv.Quote(row.token)
			t.Run(name, func(t *testing.T) {
				setRequiredEnv(t)
				setOrUnsetEnv(t, "NARVI_INGRESS_ENABLED", ingress)
				setOrUnsetEnv(t, "NARVI_OUTBOUND_ENABLED", row.outbound)
				t.Setenv("NARVI_GITHUB_BOT_TOKEN", row.token)
				if !row.ingressOn {
					// Ingress off: the webhook secret and bot handle are
					// ingress-only and must not be required, whatever the
					// outbound axis says.
					t.Setenv("NARVI_GITHUB_WEBHOOK_SECRET", "")
					t.Setenv("NARVI_GITHUB_BOT_HANDLE", "")
				}
				if ingress != nil && *ingress == "" {
					// Every surface off: blank Slack's and Linear's
					// secrets too, as TestLoadIngressEnabled does.
					for _, v := range []string{"NARVI_LINEAR_WEBHOOK_SECRET", "NARVI_LINEAR_CLIENT_ID", "NARVI_LINEAR_CLIENT_SECRET", "NARVI_LINEAR_DEFAULT_REPO_NAME", "NARVI_LINEAR_DEFAULT_REPO_URL", "NARVI_SLACK_SIGNING_SECRET", "NARVI_SLACK_BOT_TOKEN"} {
						t.Setenv(v, "")
					}
				}

				cfg, err := platform.Load()

				switch row.want {
				case wantOn, wantOff:
					if err != nil {
						t.Fatalf("Load() error = %v, want nil", err)
					}
					if row.want == wantOff {
						if cfg.GitHubOutbound != nil {
							t.Errorf("Load().GitHubOutbound = %v, want nil (GitHub outbound off; a set token is ignored, never stored)", cfg.GitHubOutbound)
						}
						return
					}
					if cfg.GitHubOutbound == nil {
						t.Fatal("Load().GitHubOutbound = nil, want non-nil (GitHub outbound on)")
					}
					if got := cfg.GitHubOutbound.BotToken(); got != row.token {
						t.Errorf("Load().GitHubOutbound.BotToken() = %q, want %q", got, row.token)
					}
					return
				}

				if err != nil && cfg != nil {
					t.Errorf("Load() cfg = %+v, want nil on error", cfg)
				}
				leaves := flattenJoinedErrors(err)
				if len(leaves) != 1 {
					t.Fatalf("Load() returned %d errors, want exactly 1: %v", len(leaves), err)
				}
				switch row.want {
				case wantMissing:
					var missErr *platform.MissingRequiredEnvError
					if !errors.As(leaves[0], &missErr) || missErr.EnvVar != "NARVI_GITHUB_BOT_TOKEN" {
						t.Fatalf("Load() error = %v, want *MissingRequiredEnvError{EnvVar: NARVI_GITHUB_BOT_TOKEN}", err)
					}
					if !strings.Contains(missErr.RequiredBy, "NARVI_OUTBOUND_ENABLED") {
						t.Errorf("MissingRequiredEnvError.RequiredBy = %q, want it to name NARVI_OUTBOUND_ENABLED", missErr.RequiredBy)
					}
					if !strings.Contains(missErr.Error(), missErr.RequiredBy) {
						t.Errorf("MissingRequiredEnvError.Error() = %q, want it to carry RequiredBy %q", missErr.Error(), missErr.RequiredBy)
					}
				case wantRequiresO:
					var reqErr *platform.GitHubIngressRequiresOutboundError
					if !errors.As(leaves[0], &reqErr) {
						t.Fatalf("Load() error = %v, want *GitHubIngressRequiresOutboundError", err)
					}
					for _, name := range []string{"NARVI_INGRESS_ENABLED", "NARVI_OUTBOUND_ENABLED"} {
						if !strings.Contains(reqErr.Error(), name) {
							t.Errorf("GitHubIngressRequiresOutboundError.Error() = %q, want it to name %s", reqErr.Error(), name)
						}
					}
				case wantUndeclared:
					var undErr *platform.UndeclaredOutboundError
					if !errors.As(leaves[0], &undErr) {
						t.Fatalf("Load() error = %v, want *UndeclaredOutboundError", err)
					}
					for _, fragment := range []string{"NARVI_OUTBOUND_ENABLED=github", "NARVI_GITHUB_BOT_TOKEN", "NARVI_OUTBOUND_ENABLED= (empty)", "auto-merge and release-manifest workers", "never posted before"} {
						if !strings.Contains(undErr.Error(), fragment) {
							t.Errorf("UndeclaredOutboundError.Error() = %q, want it to contain %q", undErr.Error(), fragment)
						}
					}
				}
			})
		}
	}
}

// TestLoadInvalidIngressEntry_ReportedAlone proves rule R1 applies only to
// a fully valid NARVI_INGRESS_ENABLED: when an entry is invalid (a wrong
// case "GitHub" is not an exclusion of github, it is a typo), whether the
// list "excludes github" is not known, so InvalidIngressEnabledError is the
// one error reported -- not beside UndeclaredOutboundError, whose advice
// would send the operator round a second restart once the typo is fixed --
// and neither is R6, keyed on the still-undeclared outbound axis.
func TestLoadInvalidIngressEntry_ReportedAlone(t *testing.T) {
	tests := []struct {
		name    string
		ingress string
		rwx     string
	}{
		{name: "wrong case github, outbound unset", ingress: "GitHub,slack"},
		{name: "a typo alone, outbound unset", ingress: "slcak"},
		{name: "wrong case github, outbound unset, RWX set", ingress: "GitHub,slack", rwx: "test-rwx-access-token"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			setRequiredEnv(t)
			setOrUnsetEnv(t, "NARVI_INGRESS_ENABLED", ptr(tc.ingress))
			setOrUnsetEnv(t, "NARVI_OUTBOUND_ENABLED", nil)
			t.Setenv("NARVI_RWX_ACCESS_TOKEN", tc.rwx)

			_, err := platform.Load()
			leaves := flattenJoinedErrors(err)
			var invErr *platform.InvalidIngressEnabledError
			if len(leaves) != 1 || !errors.As(leaves[0], &invErr) {
				t.Fatalf("Load() error = %v, want *InvalidIngressEnabledError alone", err)
			}
		})
	}
}

// TestLoadBotHandleStoredOnlyWithGitHubIngress proves the bot handle is
// kept exactly while GitHub ingress is on: it names a mention only the
// webhook listens for, so with ingress off a set NARVI_GITHUB_BOT_HANDLE is
// ignored, never stored, and a verdict posted through GitHub outbound
// renders reviewpost.RerunGuidance's button-only sentence rather than a
// mention nothing would act on.
func TestLoadBotHandleStoredOnlyWithGitHubIngress(t *testing.T) {
	tests := []struct {
		name       string
		ingress    *string
		outbound   *string
		wantHandle string
	}{
		{name: "GitHub ingress on: stored", wantHandle: "test-bot"},
		{name: "GitHub ingress off, outbound on, handle set: not stored", ingress: ptr("slack,linear"), outbound: ptr("github")},
		{name: "GitHub ingress off, outbound off, handle set: not stored", ingress: ptr("slack,linear"), outbound: ptr("")},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			setRequiredEnv(t) // sets NARVI_GITHUB_BOT_HANDLE=test-bot
			setOrUnsetEnv(t, "NARVI_INGRESS_ENABLED", tc.ingress)
			setOrUnsetEnv(t, "NARVI_OUTBOUND_ENABLED", tc.outbound)

			cfg, err := platform.Load()
			if err != nil {
				t.Fatalf("Load() error = %v, want nil", err)
			}
			if cfg.GitHubBotHandle != tc.wantHandle {
				t.Errorf("Load().GitHubBotHandle = %q, want %q", cfg.GitHubBotHandle, tc.wantHandle)
			}
		})
	}
}

// TestLoadOutboundEnabledInvalid proves NARVI_OUTBOUND_ENABLED accepts only
// integrations.OutboundProviders: a typo and a real provider with no
// outbound axis of its own (slack, linear) are both loud boot failures,
// and the message says why the latter is refused.
func TestLoadOutboundEnabledInvalid(t *testing.T) {
	tests := []struct {
		raw       string
		wantValue string
	}{
		{raw: "slack", wantValue: "slack"},
		{raw: "linear", wantValue: "linear"},
		{raw: "gihtub", wantValue: "gihtub"},
		{raw: "github,slack", wantValue: "slack"},
	}
	for _, tc := range tests {
		t.Run(tc.raw, func(t *testing.T) {
			setRequiredEnv(t)
			t.Setenv("NARVI_OUTBOUND_ENABLED", tc.raw)

			_, err := platform.Load()
			var invErr *platform.InvalidOutboundEnabledError
			if !errors.As(err, &invErr) {
				t.Fatalf("Load() error = %v, want *platform.InvalidOutboundEnabledError", err)
			}
			if invErr.Value != tc.wantValue {
				t.Errorf("InvalidOutboundEnabledError.Value = %q, want %q", invErr.Value, tc.wantValue)
			}
			if !strings.Contains(invErr.Error(), "ingress sets") {
				t.Errorf("InvalidOutboundEnabledError.Error() = %q, want it to say Slack's and Linear's outbound credentials are part of their ingress sets", invErr.Error())
			}
		})
	}
}

// TestNewGitHubOutboundConfig proves the typed axis refuses an empty token
// (rule R4 is this refusal), that RequireGitHubOutbound refuses nil for a
// required consumer, and that no rendering of the config leaks the token.
func TestNewGitHubOutboundConfig(t *testing.T) {
	if c, err := platform.NewGitHubOutboundConfig(""); err == nil || c != nil {
		t.Errorf("NewGitHubOutboundConfig(\"\") = (%v, %v), want (nil, error)", c, err)
	}

	c, err := platform.NewGitHubOutboundConfig("gho_secret-token-value")
	if err != nil {
		t.Fatalf("NewGitHubOutboundConfig(non-empty) error = %v, want nil", err)
	}
	if got := c.BotToken(); got != "gho_secret-token-value" {
		t.Errorf("BotToken() = %q, want the token given", got)
	}
	for _, rendered := range []string{fmt.Sprintf("%v", c), fmt.Sprintf("%+v", c), fmt.Sprintf("%#v", c), fmt.Sprintf("%+v", platform.Config{GitHubOutbound: c})} {
		if strings.Contains(rendered, "secret-token") {
			t.Errorf("a rendering of the config leaks the token: %s", rendered)
		}
	}

	if err := platform.RequireGitHubOutbound(c, "test consumer"); err != nil {
		t.Errorf("RequireGitHubOutbound(non-nil) = %v, want nil", err)
	}
	err = platform.RequireGitHubOutbound(nil, "test consumer")
	if !errors.Is(err, platform.ErrGitHubOutboundRequired) {
		t.Errorf("RequireGitHubOutbound(nil) = %v, want an error wrapping ErrGitHubOutboundRequired", err)
	}
	if err != nil && !strings.Contains(err.Error(), "test consumer") {
		t.Errorf("RequireGitHubOutbound(nil) = %q, want it to name the consumer", err)
	}

	defer func() {
		if recover() == nil {
			t.Error("MustNewGitHubOutboundConfig(\"\") did not panic")
		}
	}()
	_ = platform.MustNewGitHubOutboundConfig("")
}

// TestLoadOpenCodeRuntimeVersion covers §8.5's ("image builds") own
// optional NARVI_OPENCODE_RUNTIME_VERSION: unset defaults to
// defaultOpenCodeRuntimeVersion (pinned equal to .github/workflows/ci.yml's
// own opencode-ai pin at the time this Step was written -- see that
// constant's own doc comment for the residual, honestly-named drift risk),
// and an explicit override threads through verbatim.
func TestLoadOpenCodeRuntimeVersion(t *testing.T) {
	t.Run("unset defaults to the pinned CI version", func(t *testing.T) {
		setRequiredEnv(t)

		cfg, err := platform.Load()
		if err != nil {
			t.Fatalf("Load() error = %v, want nil", err)
		}
		if cfg.OpenCodeRuntimeVersion != "1.17.15" {
			t.Errorf("Load().OpenCodeRuntimeVersion = %q, want %q", cfg.OpenCodeRuntimeVersion, "1.17.15")
		}
	})

	t.Run("explicit override threads through verbatim", func(t *testing.T) {
		setRequiredEnv(t)
		t.Setenv("NARVI_OPENCODE_RUNTIME_VERSION", "1.18.0")

		cfg, err := platform.Load()
		if err != nil {
			t.Fatalf("Load() error = %v, want nil", err)
		}
		if cfg.OpenCodeRuntimeVersion != "1.18.0" {
			t.Errorf("Load().OpenCodeRuntimeVersion = %q, want %q", cfg.OpenCodeRuntimeVersion, "1.18.0")
		}
	})
}

// TestLoadSandboxBaseImage covers NARVI_SANDBOX_BASE_IMAGE (technical plan
// §5.3, §27.7): unset is the placeholder tag, a reference given by digest
// or by a tag is taken verbatim (a tag's digest unknown, the owner's
// decision of 2026-12-16), and one whose "@" is not followed by a digest
// is refused, since it tries to pin an image and pins none.
func TestLoadSandboxBaseImage(t *testing.T) {
	pinned := "registry.example/narvi/sandbox@sha256:" + strings.Repeat("5e", 32)
	for _, tc := range []struct {
		name    string
		value   string
		want    string
		wantErr bool
	}{
		{name: "unset is the placeholder", value: "", want: platform.DefaultSandboxBaseImage},
		{name: "a digest-pinned reference", value: pinned, want: pinned},
		{name: "a tag is accepted, its digest unknown", value: "registry.example/narvi/sandbox:v1", want: "registry.example/narvi/sandbox:v1"},
		{name: "an @ with no digest is refused", value: "registry.example/narvi/sandbox@latest", wantErr: true},
		{name: "a short digest is refused", value: "registry.example/narvi/sandbox@sha256:5e5e", wantErr: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			setRequiredEnv(t)
			t.Setenv("NARVI_SANDBOX_BASE_IMAGE", tc.value)

			cfg, err := platform.Load()
			if tc.wantErr {
				var invalid *platform.InvalidSandboxBaseImageError
				if !errors.As(err, &invalid) || invalid.Value != tc.value {
					t.Fatalf("Load() error = %v, want *InvalidSandboxBaseImageError for %q", err, tc.value)
				}
				return
			}
			if err != nil {
				t.Fatalf("Load() error = %v, want nil", err)
			}
			if cfg.SandboxBaseImage != tc.want {
				t.Errorf("Load().SandboxBaseImage = %q, want %q", cfg.SandboxBaseImage, tc.want)
			}
		})
	}
}

// TestLoadAgentRuntimeDefault covers NARVI_AGENT_RUNTIME_DEFAULT and
// NARVI_PI_DEFAULT_MODEL (technical plan §45.3, docs/DECISIONS.md): unset
// runs every new session on OpenCode and needs no model; pi
// needs a default model pi's generated catalogue lists; a model, whenever
// set, must be one a pi sandbox would boot with, of a provider pi runs,
// openai-codex included, which runs on the openai credential's ChatGPT
// link; a runtime this release does not know is refused.
func TestLoadAgentRuntimeDefault(t *testing.T) {
	notRun := piModelOfAnUndeclaredProvider(t)
	linked := piModelOf(t, "openai-codex")
	for _, tc := range []struct {
		name        string
		runtime     string
		model       string
		wantRuntime agentruntime.Name
		wantModel   string
		wantErr     error
		wantText    string
	}{
		{name: "unset is opencode, with no model", wantRuntime: agentruntime.OpenCode},
		{name: "opencode explicitly", runtime: "opencode", wantRuntime: agentruntime.OpenCode},
		{name: "pi with a listed model", runtime: "pi", model: "anthropic/claude-haiku-4-5", wantRuntime: agentruntime.Pi, wantModel: "anthropic/claude-haiku-4-5"},
		{name: "pi with a listed model of a provider run on another's credential", runtime: "pi", model: linked, wantRuntime: agentruntime.Pi, wantModel: linked},
		{name: "opencode with a listed pi model kept", runtime: "opencode", model: "openai/gpt-5.4", wantRuntime: agentruntime.OpenCode, wantModel: "openai/gpt-5.4"},
		{name: "pi without a model", runtime: "pi", wantErr: &platform.InvalidPiDefaultModelError{}, wantText: "NARVI_PI_DEFAULT_MODEL is required when NARVI_AGENT_RUNTIME_DEFAULT=pi"},
		{name: "pi with a model the catalogue does not list", runtime: "pi", model: "anthropic/claude-nonexistent-9", wantErr: &platform.InvalidPiDefaultModelError{}, wantText: "catalogue does not list it"},
		{name: "pi with a model that is not provider/model", runtime: "pi", model: "claude-haiku-4-5", wantErr: &platform.InvalidPiDefaultModelError{}, wantText: "provider/model"},
		{name: "opencode with an unlisted model set", model: "anthropic/claude-nonexistent-9", wantErr: &platform.InvalidPiDefaultModelError{}, wantText: "catalogue does not list it"},
		{name: "pi with a listed model of a provider pi does not run yet", runtime: "pi", model: notRun, wantErr: &platform.InvalidPiDefaultModelError{}, wantText: "pi does not run its provider"},
		{name: "opencode with a listed pi model of a provider pi does not run yet", model: notRun, wantErr: &platform.InvalidPiDefaultModelError{}, wantText: "pi does not run its provider"},
		{name: "an unknown runtime", runtime: "nonesuch", wantErr: &platform.InvalidAgentRuntimeDefaultError{}, wantText: `NARVI_AGENT_RUNTIME_DEFAULT="nonesuch"`},
		{name: "a runtime in the wrong case", runtime: "Pi", wantErr: &platform.InvalidAgentRuntimeDefaultError{}, wantText: `"Pi"`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			setRequiredEnv(t)
			t.Setenv("NARVI_AGENT_RUNTIME_DEFAULT", tc.runtime)
			t.Setenv("NARVI_PI_DEFAULT_MODEL", tc.model)

			cfg, err := platform.Load()
			if tc.wantErr != nil {
				switch want := tc.wantErr.(type) {
				case *platform.InvalidPiDefaultModelError:
					if !errors.As(err, &want) {
						t.Fatalf("Load() error = %v, want an *InvalidPiDefaultModelError", err)
					}
				case *platform.InvalidAgentRuntimeDefaultError:
					if !errors.As(err, &want) {
						t.Fatalf("Load() error = %v, want an *InvalidAgentRuntimeDefaultError", err)
					}
				}
				if !strings.Contains(err.Error(), tc.wantText) {
					t.Fatalf("Load() error = %q, want it to contain %q", err, tc.wantText)
				}
				return
			}
			if err != nil {
				t.Fatalf("Load() error = %v, want nil", err)
			}
			if cfg.AgentRuntimeDefault != tc.wantRuntime || cfg.PiDefaultModel != tc.wantModel {
				t.Errorf("Load() = runtime %q, model %q; want %q, %q", cfg.AgentRuntimeDefault, cfg.PiDefaultModel, tc.wantRuntime, tc.wantModel)
			}
		})
	}
}

// piModelOf is a model pi's generated catalogue lists under provider,
// whose id holds no slash, so SESSION_CONFIG's defaultModel shape admits
// it.
func piModelOf(t *testing.T, provider string) string {
	t.Helper()
	for _, p := range modelcatalog.PiCatalog().Providers {
		if p.ID != provider {
			continue
		}
		for _, m := range p.Models {
			if !strings.Contains(m.ID, "/") {
				return p.ID + "/" + m.ID
			}
		}
	}
	t.Fatalf("pi's generated catalogue lists no model without a slash under %s", provider)
	return ""
}

// piModelOfAnUndeclaredProvider is a model pi's generated catalogue lists
// under a provider pi's declaration does not hold, nor runs on another
// provider's credential: one opened on 2026-12-18 (docs/DECISIONS.md),
// before Narvi's credential table holds it. Its id holds no slash, so
// SESSION_CONFIG's defaultModel shape admits it and only the provider
// check can refuse it.
func piModelOfAnUndeclaredProvider(t *testing.T) string {
	t.Helper()
	pi, _ := agentruntime.Declared(agentruntime.Pi)
	for _, p := range modelcatalog.PiCatalog().Providers {
		_, declared := pi.Providers[providercredential.Provider(p.ID)]
		_, linked := pi.CredentialOf[providercredential.Provider(p.ID)]
		if declared || linked {
			continue
		}
		for _, m := range p.Models {
			if !strings.Contains(m.ID, "/") {
				return p.ID + "/" + m.ID
			}
		}
	}
	t.Fatal("pi's generated catalogue lists no model without a slash under a provider pi does not run")
	return ""
}

// TestLoadTokenEncryptionKey covers all three outcomes for
// NARVI_TOKEN_ENCRYPTION_KEY: unset (*platform.MissingRequiredEnvError),
// not valid base64 or the wrong decoded length (both
// *platform.InvalidTokenEncryptionKeyError), and a valid 32-byte key
// (Load succeeds and threads the DECODED bytes through, never the raw
// base64 string).
func TestLoadTokenEncryptionKey(t *testing.T) {
	t.Run("unset", func(t *testing.T) {
		setRequiredEnv(t)
		t.Setenv("NARVI_TOKEN_ENCRYPTION_KEY", "")

		_, err := platform.Load()
		var missErr *platform.MissingRequiredEnvError
		if !errors.As(err, &missErr) {
			t.Fatalf("Load() error = %v, want *platform.MissingRequiredEnvError", err)
		}
		if missErr.EnvVar != "NARVI_TOKEN_ENCRYPTION_KEY" {
			t.Fatalf("MissingRequiredEnvError.EnvVar = %q, want %q", missErr.EnvVar, "NARVI_TOKEN_ENCRYPTION_KEY")
		}
	})

	t.Run("not valid base64", func(t *testing.T) {
		setRequiredEnv(t)
		t.Setenv("NARVI_TOKEN_ENCRYPTION_KEY", "not-valid-base64!!!")

		_, err := platform.Load()
		var keyErr *platform.InvalidTokenEncryptionKeyError
		if !errors.As(err, &keyErr) {
			t.Fatalf("Load() error = %v, want *platform.InvalidTokenEncryptionKeyError", err)
		}
	})

	t.Run("wrong decoded length", func(t *testing.T) {
		setRequiredEnv(t)
		// Valid base64, but decodes to far fewer than 32 bytes.
		t.Setenv("NARVI_TOKEN_ENCRYPTION_KEY", "dG9vc2hvcnQ=")

		_, err := platform.Load()
		var keyErr *platform.InvalidTokenEncryptionKeyError
		if !errors.As(err, &keyErr) {
			t.Fatalf("Load() error = %v, want *platform.InvalidTokenEncryptionKeyError", err)
		}
	})

	t.Run("valid 32-byte key succeeds", func(t *testing.T) {
		setRequiredEnv(t)

		cfg, err := platform.Load()
		if err != nil {
			t.Fatalf("Load() error = %v, want nil", err)
		}
		if len(cfg.TokenEncryptionKey) != 32 {
			t.Fatalf("len(Load().TokenEncryptionKey) = %d, want 32", len(cfg.TokenEncryptionKey))
		}
	})
}

// TestLoadTraceKey covers NARVI_TRACE_KEY (technical plan §52.3): optional,
// so unset loads with no key; set, it must be valid base64 decoding to
// exactly 32 bytes (*platform.InvalidTraceKeyError otherwise), and the
// decoded bytes are what Load threads through.
func TestLoadTraceKey(t *testing.T) {
	valid := base64.StdEncoding.EncodeToString(bytes.Repeat([]byte{7}, 32))
	tests := []struct {
		name    string
		value   string
		wantErr bool
		wantLen int
	}{
		{"unset loads unkeyed", "", false, 0},
		{"not valid base64", "not-valid-base64!!!", true, 0},
		{"wrong decoded length", base64.StdEncoding.EncodeToString([]byte("tooshort")), true, 0},
		{"a 32-byte key", valid, false, 32},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			setRequiredEnv(t)
			t.Setenv("NARVI_TRACE_KEY", tc.value)
			cfg, err := platform.Load()
			var keyErr *platform.InvalidTraceKeyError
			if tc.wantErr {
				if !errors.As(err, &keyErr) {
					t.Fatalf("Load() error = %v, want *platform.InvalidTraceKeyError", err)
				}
				return
			}
			if err != nil {
				t.Fatalf("Load() error = %v, want nil", err)
			}
			if len(cfg.TraceKey) != tc.wantLen {
				t.Fatalf("len(Load().TraceKey) = %d, want %d", len(cfg.TraceKey), tc.wantLen)
			}
		})
	}
}

// TestLoadGitHubAppConfig covers §30.4's own required GitHub App plumbing:
// NARVI_GITHUB_APP_ID unset/non-positive-integer
// (*platform.InvalidGitHubAppIDError, or *platform.MissingRequiredEnvError
// when unset), NARVI_GITHUB_APP_PRIVATE_KEY unset/malformed
// (*platform.InvalidGitHubAppPrivateKeyError family), and both valid
// together (Load succeeds and threads the PARSED *rsa.PrivateKey through,
// never the raw base64/PEM string).
func TestLoadGitHubAppConfig(t *testing.T) {
	t.Run("app id unset", func(t *testing.T) {
		setRequiredEnv(t)
		t.Setenv("NARVI_GITHUB_APP_ID", "")

		_, err := platform.Load()
		var missErr *platform.MissingRequiredEnvError
		if !errors.As(err, &missErr) {
			t.Fatalf("Load() error = %v, want *platform.MissingRequiredEnvError", err)
		}
		if missErr.EnvVar != "NARVI_GITHUB_APP_ID" {
			t.Fatalf("MissingRequiredEnvError.EnvVar = %q, want %q", missErr.EnvVar, "NARVI_GITHUB_APP_ID")
		}
	})

	t.Run("app id not a positive integer", func(t *testing.T) {
		setRequiredEnv(t)
		t.Setenv("NARVI_GITHUB_APP_ID", "not-a-number")

		_, err := platform.Load()
		var idErr *platform.InvalidGitHubAppIDError
		if !errors.As(err, &idErr) {
			t.Fatalf("Load() error = %v, want *platform.InvalidGitHubAppIDError", err)
		}
	})

	t.Run("app id zero rejected", func(t *testing.T) {
		setRequiredEnv(t)
		t.Setenv("NARVI_GITHUB_APP_ID", "0")

		_, err := platform.Load()
		var idErr *platform.InvalidGitHubAppIDError
		if !errors.As(err, &idErr) {
			t.Fatalf("Load() error = %v, want *platform.InvalidGitHubAppIDError", err)
		}
	})

	t.Run("private key unset", func(t *testing.T) {
		setRequiredEnv(t)
		t.Setenv("NARVI_GITHUB_APP_PRIVATE_KEY", "")

		_, err := platform.Load()
		var missErr *platform.MissingRequiredEnvError
		if !errors.As(err, &missErr) {
			t.Fatalf("Load() error = %v, want *platform.MissingRequiredEnvError", err)
		}
		if missErr.EnvVar != "NARVI_GITHUB_APP_PRIVATE_KEY" {
			t.Fatalf("MissingRequiredEnvError.EnvVar = %q, want %q", missErr.EnvVar, "NARVI_GITHUB_APP_PRIVATE_KEY")
		}
	})

	t.Run("private key not valid base64", func(t *testing.T) {
		setRequiredEnv(t)
		t.Setenv("NARVI_GITHUB_APP_PRIVATE_KEY", "not-valid-base64!!!")

		_, err := platform.Load()
		var keyErr *platform.InvalidGitHubAppPrivateKeyError
		if !errors.As(err, &keyErr) {
			t.Fatalf("Load() error = %v, want *platform.InvalidGitHubAppPrivateKeyError", err)
		}
	})

	t.Run("private key valid base64 but not a PEM block", func(t *testing.T) {
		setRequiredEnv(t)
		// Valid base64 (of "just some bytes, not a PEM block"), so it clears
		// the first decode stage and must be rejected by the PEM-parse stage
		// instead.
		t.Setenv("NARVI_GITHUB_APP_PRIVATE_KEY", "anVzdCBzb21lIGJ5dGVzLCBub3QgYSBQRU0gYmxvY2s=")

		_, err := platform.Load()
		var keyErr *platform.InvalidGitHubAppPrivateKeyError
		if !errors.As(err, &keyErr) {
			t.Fatalf("Load() error = %v, want *platform.InvalidGitHubAppPrivateKeyError", err)
		}
	})

	t.Run("valid app id and private key succeed", func(t *testing.T) {
		setRequiredEnv(t)

		cfg, err := platform.Load()
		if err != nil {
			t.Fatalf("Load() error = %v, want nil", err)
		}
		if cfg.GitHubAppID != 123456 {
			t.Errorf("Load().GitHubAppID = %d, want 123456", cfg.GitHubAppID)
		}
		if cfg.GitHubAppPrivateKey == nil {
			t.Fatal("Load().GitHubAppPrivateKey = nil, want a parsed *rsa.PrivateKey")
		}
		if err := cfg.GitHubAppPrivateKey.Validate(); err != nil {
			t.Errorf("Load().GitHubAppPrivateKey.Validate() error = %v, want nil (a well-formed key)", err)
		}
	})
}

// TestLoadAllowlist proves Load fails fast with *platform.EmptyAllowlistError
// when all three allowlist env vars are empty, and otherwise parses each
// comma-separated var (trimmed, empty entries dropped) independently.
func TestLoadAllowlist(t *testing.T) {
	t.Run("all three empty fails fast", func(t *testing.T) {
		setRequiredEnv(t)
		t.Setenv("NARVI_ALLOWED_EMAIL_DOMAINS", "")
		t.Setenv("NARVI_ALLOWED_GITHUB_ORGS", "")
		t.Setenv("NARVI_ALLOWED_EMAILS", "")

		cfg, err := platform.Load()
		if err == nil {
			t.Fatal("Load() error = nil, want error when all 3 allowlist mechanisms are empty")
		}
		var allowErr *platform.EmptyAllowlistError
		if !errors.As(err, &allowErr) {
			t.Fatalf("Load() error = %v, want *platform.EmptyAllowlistError", err)
		}
		if cfg != nil {
			t.Fatalf("Load() cfg = %+v, want nil on error", cfg)
		}
	})

	t.Run("only github orgs set succeeds", func(t *testing.T) {
		setRequiredEnv(t)
		t.Setenv("NARVI_ALLOWED_EMAIL_DOMAINS", "")
		t.Setenv("NARVI_ALLOWED_GITHUB_ORGS", "my-org")
		t.Setenv("NARVI_ALLOWED_EMAILS", "")

		cfg, err := platform.Load()
		if err != nil {
			t.Fatalf("Load() error = %v, want nil", err)
		}
		if len(cfg.AllowedEmailDomains) != 0 {
			t.Errorf("Load().AllowedEmailDomains = %v, want empty", cfg.AllowedEmailDomains)
		}
		if want := []string{"my-org"}; !slices.Equal(cfg.AllowedGitHubOrgs, want) {
			t.Errorf("Load().AllowedGitHubOrgs = %v, want %v", cfg.AllowedGitHubOrgs, want)
		}
	})

	t.Run("comma-separated list is trimmed and drops empty entries", func(t *testing.T) {
		setRequiredEnv(t)
		t.Setenv("NARVI_ALLOWED_EMAIL_DOMAINS", " example.com ,, other.com ,")
		t.Setenv("NARVI_ALLOWED_GITHUB_ORGS", "")
		t.Setenv("NARVI_ALLOWED_EMAILS", "")

		cfg, err := platform.Load()
		if err != nil {
			t.Fatalf("Load() error = %v, want nil", err)
		}
		want := []string{"example.com", "other.com"}
		if !slices.Equal(cfg.AllowedEmailDomains, want) {
			t.Errorf("Load().AllowedEmailDomains = %v, want %v", cfg.AllowedEmailDomains, want)
		}
	})
}

// TestLoadInitialAdminEmails proves NARVI_INITIAL_ADMIN_EMAILS is optional
// (Load succeeds when unset, with a nil/empty result) and parsed the same
// comma-separated way as the allowlist vars when set.
func TestLoadInitialAdminEmails(t *testing.T) {
	t.Run("unset", func(t *testing.T) {
		setRequiredEnv(t)
		t.Setenv("NARVI_INITIAL_ADMIN_EMAILS", "")

		cfg, err := platform.Load()
		if err != nil {
			t.Fatalf("Load() error = %v, want nil", err)
		}
		if len(cfg.InitialAdminEmails) != 0 {
			t.Errorf("Load().InitialAdminEmails = %v, want empty", cfg.InitialAdminEmails)
		}
	})

	t.Run("set", func(t *testing.T) {
		setRequiredEnv(t)
		t.Setenv("NARVI_INITIAL_ADMIN_EMAILS", "admin1@example.com, admin2@example.com")

		cfg, err := platform.Load()
		if err != nil {
			t.Fatalf("Load() error = %v, want nil", err)
		}
		want := []string{"admin1@example.com", "admin2@example.com"}
		if !slices.Equal(cfg.InitialAdminEmails, want) {
			t.Errorf("Load().InitialAdminEmails = %v, want %v", cfg.InitialAdminEmails, want)
		}
	})
}

// TestLoadMakefileDevTargetValues is the concrete proof "make dev boots
// again": it sets EXACTLY the Makefile's own `dev:` target env vars (every
// one of them, verbatim -- not setRequiredEnv's own arbitrary test dummy
// values) and asserts Load() succeeds. Before this batch, the Makefile's
// dev target only ever exported 4 of the ~12 vars Load requires
// (NARVI_DATABASE_URL + the 3 HMAC secrets), so `go run ./cmd/control-plane
// serve` invoked via `make dev` failed fast at Load() with several distinct
// *platform.MissingRequiredEnvError/*platform.EmptyAllowlistError values --
// this test fails the exact same way if the Makefile ever regresses back to
// that state (or if any one of these dev-only placeholder values stops
// being individually valid, e.g. the encryption key no longer decoding to
// 32 bytes).
func TestLoadMakefileDevTargetValues(t *testing.T) {
	t.Setenv("NARVI_DATABASE_URL", "postgres://narvi:narvi@localhost:5432/narvi?sslmode=disable")
	t.Setenv("NARVI_HMAC_SANDBOX_SECRET", "dev-only-insecure-sandbox-secret")
	t.Setenv("NARVI_HMAC_BOTS_SECRET", "dev-only-insecure-bots-secret")
	t.Setenv("NARVI_HMAC_WEBHOOK_SECRET", "dev-only-insecure-webhook-secret")
	t.Setenv("NARVI_STAGE", "development")
	t.Setenv("NARVI_GITHUB_CLIENT_ID", "dev-github-client-id-placeholder")
	t.Setenv("NARVI_GITHUB_CLIENT_SECRET", "dev-github-client-secret-placeholder")
	t.Setenv("NARVI_GITHUB_WEBHOOK_SECRET", "dev-only-insecure-github-webhook-secret")
	t.Setenv("NARVI_GITHUB_BOT_HANDLE", "narvi-bot")
	t.Setenv("NARVI_GITHUB_BOT_TOKEN", "dev-github-bot-token-placeholder")
	t.Setenv("NARVI_PUBLIC_BASE_URL", "http://localhost:8080")
	t.Setenv("NARVI_TOKEN_ENCRYPTION_KEY", "X4x5GAK5D4bwFxg5fEzToXLfPfe2XwZp8U3CR/Pl1Z4=")
	t.Setenv("NARVI_ALLOWED_GITHUB_ORGS", "dev-org-placeholder")
	t.Setenv("NARVI_MODAL_BASE_URL", "http://localhost:9999")
	t.Setenv("NARVI_MODAL_AUTH_TOKEN", "dev-modal-token-placeholder")
	t.Setenv("NARVI_LINEAR_WEBHOOK_SECRET", "dev-linear-webhook-secret-placeholder")
	t.Setenv("NARVI_LINEAR_CLIENT_ID", "dev-linear-client-id-placeholder")
	t.Setenv("NARVI_LINEAR_CLIENT_SECRET", "dev-linear-client-secret-placeholder")
	t.Setenv("NARVI_LINEAR_DEFAULT_REPO_NAME", "narvi")
	t.Setenv("NARVI_LINEAR_DEFAULT_REPO_URL", "https://github.com/narvidev/narvi")
	t.Setenv("NARVI_SLACK_SIGNING_SECRET", "dev-slack-signing-secret-placeholder")
	t.Setenv("NARVI_SLACK_BOT_TOKEN", "dev-slack-bot-token-placeholder")
	t.Setenv("NARVI_ANTHROPIC_API_KEY", "dev-anthropic-api-key-placeholder")
	t.Setenv("NARVI_INTENT_CLASSIFIER_PROVIDER", "anthropic")
	t.Setenv("NARVI_INTENT_CLASSIFIER_MODEL", "claude-haiku-4-5")
	t.Setenv("NARVI_GITHUB_APP_ID", "999999")
	t.Setenv("NARVI_GITHUB_APP_PRIVATE_KEY", testGitHubAppPrivateKeyPEM)
	// Every other allowlist/optional var is deliberately left unset here,
	// matching the Makefile's dev target exactly (it never sets
	// NARVI_ALLOWED_EMAIL_DOMAINS, NARVI_ALLOWED_EMAILS,
	// NARVI_INITIAL_ADMIN_EMAILS, NARVI_MODAL_EGRESS_PROXY_URL,
	// NARVI_HTTP_ADDR, or NARVI_LOG_LEVEL).

	cfg, err := platform.Load()
	if err != nil {
		t.Fatalf("Load() error = %v, want nil (these are exactly the Makefile dev target's own env vars)", err)
	}
	if cfg == nil {
		t.Fatal("Load() cfg = nil, want non-nil on success")
	}
	if len(cfg.TokenEncryptionKey) != 32 {
		t.Errorf("len(Load().TokenEncryptionKey) = %d, want 32", len(cfg.TokenEncryptionKey))
	}
	if len(cfg.AllowedGitHubOrgs) == 0 {
		t.Error("Load().AllowedGitHubOrgs is empty, want the dev-org-placeholder allowlist entry")
	}
	if cfg.ModalBaseURL != "http://localhost:9999" {
		t.Errorf("Load().ModalBaseURL = %q, want %q", cfg.ModalBaseURL, "http://localhost:9999")
	}
}

// TestLoadIntentClassifierConfig covers §8.3's ("intent classifier",
// §8.3/§18) own required vars (AnthropicAPIKey/IntentClassifierProvider/
// IntentClassifierModel -- each individually required, never defaulted,
// matching every other secret/credential this file already reads) and the
// optional, comma-separated IntentClassifierActiveSurfaces (§18.5: unset
// means every surface defaults to shadow mode).
func TestLoadIntentClassifierConfig(t *testing.T) {
	tests := []struct {
		name   string
		envVar string
	}{
		{name: "anthropic api key missing", envVar: "NARVI_ANTHROPIC_API_KEY"},
		{name: "provider missing", envVar: "NARVI_INTENT_CLASSIFIER_PROVIDER"},
		{name: "model missing", envVar: "NARVI_INTENT_CLASSIFIER_MODEL"},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			setRequiredEnv(t)
			t.Setenv(tc.envVar, "")

			cfg, err := platform.Load()
			if err == nil {
				t.Fatalf("Load() error = nil, want error for %s=%q", tc.envVar, "")
			}
			var missErr *platform.MissingRequiredEnvError
			if !errors.As(err, &missErr) {
				t.Fatalf("Load() error = %v, want *platform.MissingRequiredEnvError", err)
			}
			if missErr.EnvVar != tc.envVar {
				t.Fatalf("MissingRequiredEnvError.EnvVar = %q, want %q", missErr.EnvVar, tc.envVar)
			}
			if cfg != nil {
				t.Fatalf("Load() cfg = %+v, want nil on error", cfg)
			}
		})
	}

	t.Run("all set, succeeds, active surfaces unset defaults to empty (every surface shadow)", func(t *testing.T) {
		setRequiredEnv(t)

		cfg, err := platform.Load()
		if err != nil {
			t.Fatalf("Load() error = %v, want nil", err)
		}
		if cfg.AnthropicAPIKey != "test-anthropic-api-key" {
			t.Errorf("Load().AnthropicAPIKey = %q, want %q", cfg.AnthropicAPIKey, "test-anthropic-api-key")
		}
		if cfg.IntentClassifierProvider != "anthropic" {
			t.Errorf("Load().IntentClassifierProvider = %q, want %q", cfg.IntentClassifierProvider, "anthropic")
		}
		if cfg.IntentClassifierModel != "claude-haiku-4-5" {
			t.Errorf("Load().IntentClassifierModel = %q, want %q", cfg.IntentClassifierModel, "claude-haiku-4-5")
		}
		if len(cfg.IntentClassifierActiveSurfaces) != 0 {
			t.Errorf("Load().IntentClassifierActiveSurfaces = %v, want empty", cfg.IntentClassifierActiveSurfaces)
		}
	})

	t.Run("explicit active surfaces parse as a comma-separated list", func(t *testing.T) {
		setRequiredEnv(t)
		t.Setenv("NARVI_INTENT_CLASSIFIER_ACTIVE_SURFACES", "github, slack")

		cfg, err := platform.Load()
		if err != nil {
			t.Fatalf("Load() error = %v, want nil", err)
		}
		want := []string{"github", "slack"}
		if !slices.Equal(cfg.IntentClassifierActiveSurfaces, want) {
			t.Errorf("Load().IntentClassifierActiveSurfaces = %v, want %v", cfg.IntentClassifierActiveSurfaces, want)
		}
	})
}

// TestLoadGitHubImageBuildToken covers §19.2's ("warm boot: refresh pump
// + hook policy", §19.2) own platform-level GitHub credential --
// DELIBERATELY OPTIONAL, unlike every other GitHub-flavored secret this
// file reads: Load must succeed with an empty GitHubImageBuildToken when
// the env var is unset (the freshness pump/claim-time SHA resolution
// degrade gracefully on its own absence, §19.2), and must carry the real
// value through when it is set.
func TestLoadGitHubImageBuildToken(t *testing.T) {
	t.Run("unset succeeds with an empty value", func(t *testing.T) {
		setRequiredEnv(t)
		t.Setenv("NARVI_GITHUB_IMAGE_BUILD_TOKEN", "")

		cfg, err := platform.Load()
		if err != nil {
			t.Fatalf("Load() error = %v, want nil (this credential is optional)", err)
		}
		if cfg.GitHubImageBuildToken != "" {
			t.Errorf("Load().GitHubImageBuildToken = %q, want empty when unset", cfg.GitHubImageBuildToken)
		}
	})

	t.Run("set carries the real value through", func(t *testing.T) {
		setRequiredEnv(t)
		t.Setenv("NARVI_GITHUB_IMAGE_BUILD_TOKEN", "test-github-image-build-token")

		cfg, err := platform.Load()
		if err != nil {
			t.Fatalf("Load() error = %v, want nil", err)
		}
		if cfg.GitHubImageBuildToken != "test-github-image-build-token" {
			t.Errorf("Load().GitHubImageBuildToken = %q, want %q", cfg.GitHubImageBuildToken, "test-github-image-build-token")
		}
	})
}

// NARVI_CACHE_VOLUME_EPOCH no longer exists as a config surface
// (§19.1's third iteration removes the rotation escape hatch attempt 2
// added -- domain/imagebuild.CacheVolumeKey's own doc comment has the
// full "why"). TestLoadCacheVolumeEpoch used to live here; deleted along
// with the field and env var it tested, not left behind pointing at
// nothing.

// TestLoadGitHubReReviewLabel covers §8.2's ("review sessions", §8.2)
// own optional NARVI_GITHUB_REREVIEW_LABEL -- mirrors
// TestLoadGitHubImageBuildToken's own "unset succeeds, set carries through"
// shape exactly, except an unset value here defaults to a non-empty,
// genuinely usable label name rather than an empty string (this field's
// own doc comment: a safe, product-level default exists, unlike a
// credential with no safe placeholder).
func TestLoadGitHubReReviewLabel(t *testing.T) {
	t.Run("unset defaults to run-review", func(t *testing.T) {
		setRequiredEnv(t)
		t.Setenv("NARVI_GITHUB_REREVIEW_LABEL", "")

		cfg, err := platform.Load()
		if err != nil {
			t.Fatalf("Load() error = %v, want nil (this label name is optional)", err)
		}
		if cfg.GitHubReReviewLabel != "run-review" {
			t.Errorf("Load().GitHubReReviewLabel = %q, want %q when unset", cfg.GitHubReReviewLabel, "run-review")
		}
	})

	t.Run("set carries the real value through", func(t *testing.T) {
		setRequiredEnv(t)
		t.Setenv("NARVI_GITHUB_REREVIEW_LABEL", "please-review-again")

		cfg, err := platform.Load()
		if err != nil {
			t.Fatalf("Load() error = %v, want nil", err)
		}
		if cfg.GitHubReReviewLabel != "please-review-again" {
			t.Errorf("Load().GitHubReReviewLabel = %q, want %q", cfg.GitHubReReviewLabel, "please-review-again")
		}
	})
}

// TestLoadEpistemicCheckDefault covers §20's ("builder epistemic
// pre-action check", §20.4) own platform-wide default -- mirrors
// TestLoadObjectStorageConfig's own NARVI_OBJECT_STORE_USE_PATH_STYLE
// subtests exactly, the cited precedent for "optional boolean env var,
// off by default, InvalidXError on an unparseable value" (test-wiring
// bundle, adversarial review): before this test existed, flipping
// EpistemicCheckDefault's own default false->true in Load shipped green
// (nothing asserted the default at all), and the invalid-value branch
// (errs = append(errs, &InvalidEpistemicCheckDefaultError{...})) was never
// even constructed by any test.
func TestLoadEpistemicCheckDefault(t *testing.T) {
	t.Run("unset defaults to false (§20.4: off by default)", func(t *testing.T) {
		setRequiredEnv(t)
		t.Setenv("NARVI_EPISTEMIC_CHECK_DEFAULT", "")

		cfg, err := platform.Load()
		if err != nil {
			t.Fatalf("Load() error = %v, want nil (this default is optional)", err)
		}
		if cfg.EpistemicCheckDefault {
			t.Errorf("Load().EpistemicCheckDefault = true, want false when unset")
		}
	})

	t.Run("set true carries the real value through", func(t *testing.T) {
		setRequiredEnv(t)
		t.Setenv("NARVI_EPISTEMIC_CHECK_DEFAULT", "true")

		cfg, err := platform.Load()
		if err != nil {
			t.Fatalf("Load() error = %v, want nil", err)
		}
		if !cfg.EpistemicCheckDefault {
			t.Errorf("Load().EpistemicCheckDefault = false, want true")
		}
	})

	t.Run("set false explicitly carries through", func(t *testing.T) {
		setRequiredEnv(t)
		t.Setenv("NARVI_EPISTEMIC_CHECK_DEFAULT", "false")

		cfg, err := platform.Load()
		if err != nil {
			t.Fatalf("Load() error = %v, want nil", err)
		}
		if cfg.EpistemicCheckDefault {
			t.Errorf("Load().EpistemicCheckDefault = true, want false")
		}
	})

	t.Run("invalid value fails", func(t *testing.T) {
		setRequiredEnv(t)
		t.Setenv("NARVI_EPISTEMIC_CHECK_DEFAULT", "not-a-bool")

		_, err := platform.Load()
		if err == nil {
			t.Fatal("Load() error = nil, want error")
		}
		var epistemicErr *platform.InvalidEpistemicCheckDefaultError
		if !errors.As(err, &epistemicErr) {
			t.Fatalf("Load() error = %v, want *platform.InvalidEpistemicCheckDefaultError", err)
		}
	})
}

// TestLoadShadowMode covers §30.8's own deployment-level master switch --
// mirrors TestLoadEpistemicCheckDefault's own shape exactly (optional
// boolean env var, off by default, InvalidXError on an unparseable
// value): before this test existed, flipping ShadowMode's own default
// false->true in Load, or breaking the invalid-value branch, would have
// shipped green.
func TestLoadShadowMode(t *testing.T) {
	t.Run("unset defaults to false (§30.8: dark until a deployment opts in)", func(t *testing.T) {
		setRequiredEnv(t)
		t.Setenv("NARVI_SHADOW_MODE", "")

		cfg, err := platform.Load()
		if err != nil {
			t.Fatalf("Load() error = %v, want nil (this switch is optional)", err)
		}
		if cfg.ShadowMode {
			t.Errorf("Load().ShadowMode = true, want false when unset")
		}
	})

	t.Run("set true carries the real value through", func(t *testing.T) {
		setRequiredEnv(t)
		t.Setenv("NARVI_SHADOW_MODE", "true")

		cfg, err := platform.Load()
		if err != nil {
			t.Fatalf("Load() error = %v, want nil", err)
		}
		if !cfg.ShadowMode {
			t.Errorf("Load().ShadowMode = false, want true")
		}
	})

	t.Run("set false explicitly carries through", func(t *testing.T) {
		setRequiredEnv(t)
		t.Setenv("NARVI_SHADOW_MODE", "false")

		cfg, err := platform.Load()
		if err != nil {
			t.Fatalf("Load() error = %v, want nil", err)
		}
		if cfg.ShadowMode {
			t.Errorf("Load().ShadowMode = true, want false")
		}
	})

	t.Run("invalid value fails", func(t *testing.T) {
		setRequiredEnv(t)
		t.Setenv("NARVI_SHADOW_MODE", "not-a-bool")

		_, err := platform.Load()
		if err == nil {
			t.Fatal("Load() error = nil, want error")
		}
		var shadowErr *platform.InvalidShadowModeError
		if !errors.As(err, &shadowErr) {
			t.Fatalf("Load() error = %v, want *platform.InvalidShadowModeError", err)
		}
	})
}

// TestLoadMCPEnabled covers technical plan §43's own MCP surface feature
// flag -- mirrors TestLoadShadowMode's own shape exactly
// (optional boolean env var, off by default, InvalidXError on an
// unparseable value): before this test existed, flipping MCPEnabled's own
// default false->true in Load, or breaking the invalid-value branch,
// would have shipped green.
func TestLoadMCPEnabled(t *testing.T) {
	t.Run("unset defaults to false (§43: disabled by default)", func(t *testing.T) {
		setRequiredEnv(t)
		t.Setenv("NARVI_MCP_ENABLED", "")

		cfg, err := platform.Load()
		if err != nil {
			t.Fatalf("Load() error = %v, want nil (this flag is optional)", err)
		}
		if cfg.MCPEnabled {
			t.Errorf("Load().MCPEnabled = true, want false when unset")
		}
	})

	t.Run("set true carries the real value through", func(t *testing.T) {
		setRequiredEnv(t)
		t.Setenv("NARVI_MCP_ENABLED", "true")

		cfg, err := platform.Load()
		if err != nil {
			t.Fatalf("Load() error = %v, want nil", err)
		}
		if !cfg.MCPEnabled {
			t.Errorf("Load().MCPEnabled = false, want true")
		}
	})

	t.Run("set false explicitly carries through", func(t *testing.T) {
		setRequiredEnv(t)
		t.Setenv("NARVI_MCP_ENABLED", "false")

		cfg, err := platform.Load()
		if err != nil {
			t.Fatalf("Load() error = %v, want nil", err)
		}
		if cfg.MCPEnabled {
			t.Errorf("Load().MCPEnabled = true, want false")
		}
	})

	t.Run("invalid value fails", func(t *testing.T) {
		setRequiredEnv(t)
		t.Setenv("NARVI_MCP_ENABLED", "not-a-bool")

		_, err := platform.Load()
		if err == nil {
			t.Fatal("Load() error = nil, want error")
		}
		var mcpErr *platform.InvalidMCPEnabledError
		if !errors.As(err, &mcpErr) {
			t.Fatalf("Load() error = %v, want *platform.InvalidMCPEnabledError", err)
		}
	})
}

// TestLoadMCPClientRegistrationFlags covers the MCP authorization server's
// two client-registration flags (technical plan §43.15): client ID
// metadata documents default ON, dynamic client registration defaults OFF,
// an explicit value carries through, and an unparseable one fails Load
// with the flag's own error type. Flipping either default, or losing an
// invalid-value branch, fails a row here.
func TestLoadMCPClientRegistrationFlags(t *testing.T) {
	cimd := func(c *platform.Config) bool { return c.MCPCIMDEnabled }
	dcr := func(c *platform.Config) bool { return c.MCPDCREnabled }
	isCIMDErr := func(err error) bool {
		var e *platform.InvalidMCPCIMDEnabledError
		return errors.As(err, &e)
	}
	isDCRErr := func(err error) bool {
		var e *platform.InvalidMCPDCREnabledError
		return errors.As(err, &e)
	}
	for _, tc := range []struct {
		name    string
		envVar  string
		value   string
		field   func(*platform.Config) bool
		want    bool
		wantErr func(error) bool
	}{
		{"CIMD unset defaults to true", "NARVI_MCP_CIMD_ENABLED", "", cimd, true, nil},
		{"CIMD false carries through", "NARVI_MCP_CIMD_ENABLED", "false", cimd, false, nil},
		{"CIMD true carries through", "NARVI_MCP_CIMD_ENABLED", "true", cimd, true, nil},
		{"CIMD invalid fails", "NARVI_MCP_CIMD_ENABLED", "sometimes", cimd, false, isCIMDErr},
		{"DCR unset defaults to false", "NARVI_MCP_DCR_ENABLED", "", dcr, false, nil},
		{"DCR true carries through", "NARVI_MCP_DCR_ENABLED", "true", dcr, true, nil},
		{"DCR false carries through", "NARVI_MCP_DCR_ENABLED", "false", dcr, false, nil},
		{"DCR invalid fails", "NARVI_MCP_DCR_ENABLED", "sometimes", dcr, false, isDCRErr},
	} {
		t.Run(tc.name, func(t *testing.T) {
			setRequiredEnv(t)
			t.Setenv("NARVI_MCP_CIMD_ENABLED", "")
			t.Setenv("NARVI_MCP_DCR_ENABLED", "")
			t.Setenv(tc.envVar, tc.value)

			cfg, err := platform.Load()
			if tc.wantErr != nil {
				if err == nil || !tc.wantErr(err) {
					t.Fatalf("Load() error = %v, want the flag's own invalid-value error", err)
				}
				return
			}
			if err != nil {
				t.Fatalf("Load() error = %v, want nil (the flag is optional)", err)
			}
			if got := tc.field(cfg); got != tc.want {
				t.Errorf("%s=%q: flag = %v, want %v", tc.envVar, tc.value, got, tc.want)
			}
		})
	}
}

// TestLoadRolloutMode covers §10's own master switch (§10 Phase 6,
// §32) -- mirrors TestLoadEpistemicCheckDefault's own shape exactly,
// with an explicit two-value enum in place of a boolean: unset defaults
// to rollout.ModeOpen (§32's own "byte-for-byte no-op" requirement, the
// reason this is NOT NARVI_STAGE's own "required, no default" shape),
// "open"/"cohort" both carry through verbatim, and anything else is a
// named, fail-fast InvalidRolloutModeError -- never a silent fallback to
// open, which would be indistinguishable from a deliberately-configured
// cohort deployment that simply mistyped its own env var.
func TestLoadRolloutMode(t *testing.T) {
	t.Run("unset defaults to open (§32: byte-for-byte no-op)", func(t *testing.T) {
		setRequiredEnv(t)
		t.Setenv("NARVI_ROLLOUT_MODE", "")

		cfg, err := platform.Load()
		if err != nil {
			t.Fatalf("Load() error = %v, want nil (this default is optional)", err)
		}
		if cfg.RolloutMode != rollout.ModeOpen {
			t.Errorf("Load().RolloutMode = %q, want %q when unset", cfg.RolloutMode, rollout.ModeOpen)
		}
	})

	t.Run("set open carries through", func(t *testing.T) {
		setRequiredEnv(t)
		t.Setenv("NARVI_ROLLOUT_MODE", "open")

		cfg, err := platform.Load()
		if err != nil {
			t.Fatalf("Load() error = %v, want nil", err)
		}
		if cfg.RolloutMode != rollout.ModeOpen {
			t.Errorf("Load().RolloutMode = %q, want %q", cfg.RolloutMode, rollout.ModeOpen)
		}
	})

	t.Run("set cohort carries through", func(t *testing.T) {
		setRequiredEnv(t)
		t.Setenv("NARVI_ROLLOUT_MODE", "cohort")

		cfg, err := platform.Load()
		if err != nil {
			t.Fatalf("Load() error = %v, want nil", err)
		}
		if cfg.RolloutMode != rollout.ModeCohort {
			t.Errorf("Load().RolloutMode = %q, want %q", cfg.RolloutMode, rollout.ModeCohort)
		}
	})

	t.Run("invalid value fails, and does not silently fall back to open", func(t *testing.T) {
		setRequiredEnv(t)
		t.Setenv("NARVI_ROLLOUT_MODE", "not-a-mode")

		_, err := platform.Load()
		if err == nil {
			t.Fatal("Load() error = nil, want error")
		}
		var rolloutErr *platform.InvalidRolloutModeError
		if !errors.As(err, &rolloutErr) {
			t.Fatalf("Load() error = %v, want *platform.InvalidRolloutModeError", err)
		}
	})
}

// TestLoadObjectStorageConfig covers §8.6's ("uploads, blob storage &
// the in-sandbox download_file tool", §28.7) object-storage block --
// feature-flagged on NARVI_OBJECT_STORE_ENDPOINT alone, with Region/Bucket
// becoming required only once an endpoint is set, and every other
// NARVI_OBJECT_STORE_* var left unvalidated entirely while the feature is
// off.
func TestLoadObjectStorageConfig(t *testing.T) {
	t.Run("unset endpoint leaves the feature off, no error", func(t *testing.T) {
		setRequiredEnv(t)
		t.Setenv("NARVI_OBJECT_STORE_ENDPOINT", "")
		// Deliberately leave a stray, otherwise-invalid override set --
		// proves it is never even inspected while the feature is off.
		t.Setenv("NARVI_OBJECT_STORE_MAX_UPLOAD_BYTES", "not-a-number")

		cfg, err := platform.Load()
		if err != nil {
			t.Fatalf("Load() error = %v, want nil (uploads are optional; a stray override must not be validated while the endpoint is unset)", err)
		}
		if cfg.ObjectStorage != nil {
			t.Errorf("Load().ObjectStorage = %+v, want nil when NARVI_OBJECT_STORE_ENDPOINT is unset", cfg.ObjectStorage)
		}
	})

	t.Run("endpoint set without region fails", func(t *testing.T) {
		setRequiredEnv(t)
		t.Setenv("NARVI_OBJECT_STORE_ENDPOINT", "http://localhost:9000")
		t.Setenv("NARVI_OBJECT_STORE_REGION", "")
		t.Setenv("NARVI_OBJECT_STORE_BUCKET", "narvi-uploads")

		cfg, err := platform.Load()
		if err == nil {
			t.Fatal("Load() error = nil, want error (region required once endpoint is set)")
		}
		var missErr *platform.MissingRequiredEnvError
		if !errors.As(err, &missErr) {
			t.Fatalf("Load() error = %v, want *platform.MissingRequiredEnvError", err)
		}
		if missErr.EnvVar != "NARVI_OBJECT_STORE_REGION" {
			t.Errorf("MissingRequiredEnvError.EnvVar = %q, want %q", missErr.EnvVar, "NARVI_OBJECT_STORE_REGION")
		}
		if cfg != nil {
			t.Fatalf("Load() cfg = %+v, want nil on error", cfg)
		}
	})

	t.Run("endpoint set without bucket fails", func(t *testing.T) {
		setRequiredEnv(t)
		t.Setenv("NARVI_OBJECT_STORE_ENDPOINT", "http://localhost:9000")
		t.Setenv("NARVI_OBJECT_STORE_REGION", "us-east-1")
		t.Setenv("NARVI_OBJECT_STORE_BUCKET", "")

		_, err := platform.Load()
		if err == nil {
			t.Fatal("Load() error = nil, want error (bucket required once endpoint is set)")
		}
		var missErr *platform.MissingRequiredEnvError
		if !errors.As(err, &missErr) {
			t.Fatalf("Load() error = %v, want *platform.MissingRequiredEnvError", err)
		}
		if missErr.EnvVar != "NARVI_OBJECT_STORE_BUCKET" {
			t.Errorf("MissingRequiredEnvError.EnvVar = %q, want %q", missErr.EnvVar, "NARVI_OBJECT_STORE_BUCKET")
		}
	})

	t.Run("endpoint, region, bucket set, no credentials selects ambient IAM", func(t *testing.T) {
		setRequiredEnv(t)
		t.Setenv("NARVI_OBJECT_STORE_ENDPOINT", "http://localhost:9000")
		t.Setenv("NARVI_OBJECT_STORE_REGION", "us-east-1")
		t.Setenv("NARVI_OBJECT_STORE_BUCKET", "narvi-uploads")
		t.Setenv("NARVI_OBJECT_STORE_ACCESS_KEY_ID", "")
		t.Setenv("NARVI_OBJECT_STORE_SECRET_ACCESS_KEY", "")

		cfg, err := platform.Load()
		if err != nil {
			t.Fatalf("Load() error = %v, want nil (both credentials empty selects ambient IAM, §28.7)", err)
		}
		if cfg.ObjectStorage == nil {
			t.Fatal("Load().ObjectStorage = nil, want non-nil once endpoint/region/bucket are set")
		}
		if cfg.ObjectStorage.AccessKeyID != "" || cfg.ObjectStorage.SecretAccessKey != "" {
			t.Errorf("Load().ObjectStorage credentials = (%q, %q), want both empty", cfg.ObjectStorage.AccessKeyID, cfg.ObjectStorage.SecretAccessKey)
		}
		if cfg.ObjectStorage.MaxUploadBytes != 100*1024*1024 {
			t.Errorf("Load().ObjectStorage.MaxUploadBytes = %d, want the 100 MiB default", cfg.ObjectStorage.MaxUploadBytes)
		}
		if cfg.ObjectStorage.MaxSessionUploadBytes != 1024*1024*1024 {
			t.Errorf("Load().ObjectStorage.MaxSessionUploadBytes = %d, want the 1 GiB default", cfg.ObjectStorage.MaxSessionUploadBytes)
		}
		if cfg.ObjectStorage.UsePathStyle {
			t.Errorf("Load().ObjectStorage.UsePathStyle = true, want false (default)")
		}
	})

	t.Run("exactly one of access key / secret set fails", func(t *testing.T) {
		setRequiredEnv(t)
		t.Setenv("NARVI_OBJECT_STORE_ENDPOINT", "http://localhost:9000")
		t.Setenv("NARVI_OBJECT_STORE_REGION", "us-east-1")
		t.Setenv("NARVI_OBJECT_STORE_BUCKET", "narvi-uploads")
		t.Setenv("NARVI_OBJECT_STORE_ACCESS_KEY_ID", "only-the-id")
		t.Setenv("NARVI_OBJECT_STORE_SECRET_ACCESS_KEY", "")

		_, err := platform.Load()
		if err == nil {
			t.Fatal("Load() error = nil, want error (exactly one of access key/secret set is a misconfiguration)")
		}
		var credErr *platform.InvalidObjectStoreCredentialsError
		if !errors.As(err, &credErr) {
			t.Fatalf("Load() error = %v, want *platform.InvalidObjectStoreCredentialsError", err)
		}
	})

	t.Run("full static credentials, public endpoint, path style, and byte overrides all carry through", func(t *testing.T) {
		setRequiredEnv(t)
		t.Setenv("NARVI_OBJECT_STORE_ENDPOINT", "http://minio.internal:9000")
		t.Setenv("NARVI_OBJECT_STORE_PUBLIC_ENDPOINT", "https://uploads.example.test")
		t.Setenv("NARVI_OBJECT_STORE_REGION", "us-east-1")
		t.Setenv("NARVI_OBJECT_STORE_BUCKET", "narvi-uploads")
		t.Setenv("NARVI_OBJECT_STORE_ACCESS_KEY_ID", "test-access-key")
		t.Setenv("NARVI_OBJECT_STORE_SECRET_ACCESS_KEY", "test-secret-key")
		t.Setenv("NARVI_OBJECT_STORE_USE_PATH_STYLE", "true")
		t.Setenv("NARVI_OBJECT_STORE_MAX_UPLOAD_BYTES", "12345")
		t.Setenv("NARVI_OBJECT_STORE_MAX_SESSION_UPLOAD_BYTES", "67890")

		cfg, err := platform.Load()
		if err != nil {
			t.Fatalf("Load() error = %v, want nil", err)
		}
		want := &platform.ObjectStorageConfig{
			Endpoint:              "http://minio.internal:9000",
			PublicEndpoint:        "https://uploads.example.test",
			Region:                "us-east-1",
			Bucket:                "narvi-uploads",
			AccessKeyID:           "test-access-key",
			SecretAccessKey:       "test-secret-key",
			UsePathStyle:          true,
			MaxUploadBytes:        12345,
			MaxSessionUploadBytes: 67890,
		}
		if *cfg.ObjectStorage != *want {
			t.Errorf("Load().ObjectStorage = %+v, want %+v", cfg.ObjectStorage, want)
		}
	})

	t.Run("invalid use-path-style value fails", func(t *testing.T) {
		setRequiredEnv(t)
		t.Setenv("NARVI_OBJECT_STORE_ENDPOINT", "http://localhost:9000")
		t.Setenv("NARVI_OBJECT_STORE_REGION", "us-east-1")
		t.Setenv("NARVI_OBJECT_STORE_BUCKET", "narvi-uploads")
		t.Setenv("NARVI_OBJECT_STORE_USE_PATH_STYLE", "not-a-bool")

		_, err := platform.Load()
		if err == nil {
			t.Fatal("Load() error = nil, want error")
		}
		var pathErr *platform.InvalidObjectStoreUsePathStyleError
		if !errors.As(err, &pathErr) {
			t.Fatalf("Load() error = %v, want *platform.InvalidObjectStoreUsePathStyleError", err)
		}
	})

	t.Run("invalid max bytes overrides fail, both reported", func(t *testing.T) {
		setRequiredEnv(t)
		t.Setenv("NARVI_OBJECT_STORE_ENDPOINT", "http://localhost:9000")
		t.Setenv("NARVI_OBJECT_STORE_REGION", "us-east-1")
		t.Setenv("NARVI_OBJECT_STORE_BUCKET", "narvi-uploads")
		t.Setenv("NARVI_OBJECT_STORE_MAX_UPLOAD_BYTES", "0")
		t.Setenv("NARVI_OBJECT_STORE_MAX_SESSION_UPLOAD_BYTES", "-5")

		_, err := platform.Load()
		if err == nil {
			t.Fatal("Load() error = nil, want error")
		}
		var maxErr *platform.InvalidObjectStoreMaxBytesError
		count := 0
		for _, e := range flattenJoinedErrors(err) {
			if errors.As(e, &maxErr) {
				count++
			}
		}
		if count != 2 {
			t.Errorf("got %d *InvalidObjectStoreMaxBytesError, want 2 (one per bad override)", count)
		}
	})
}

// flattenJoinedErrors recursively unwraps an errors.Join tree into a flat
// slice, so a test can count how many of a specific error type appear
// anywhere in it regardless of join nesting.
func flattenJoinedErrors(err error) []error {
	if err == nil {
		return nil
	}
	joined, ok := err.(interface{ Unwrap() []error })
	if !ok {
		return []error{err}
	}
	var out []error
	for _, e := range joined.Unwrap() {
		out = append(out, flattenJoinedErrors(e)...)
	}
	return out
}

// TestLoadCloudIdentityIssuerURL covers §27.3's ("cloud identity: OIDC
// issuer", §27.3) own NARVI_CLOUD_IDENTITY_ISSUER_URL -- DELIBERATELY
// optional (unset means the whole cloud-identity capability is off,
// fail-closed -- see Config.CloudIdentityIssuerURL's own doc comment),
// unlike GitHubImageBuildToken/GitHubReReviewLabel above which are
// optional but never VALIDATED when present -- this field is, since a
// malformed value here breaks federation silently, cloud-side (see
// cloudIdentityIssuerURLEnvVarName's own doc comment).
func TestLoadCloudIdentityIssuerURL(t *testing.T) {
	t.Run("unset succeeds with an empty value (capability off)", func(t *testing.T) {
		setRequiredEnv(t)
		t.Setenv("NARVI_CLOUD_IDENTITY_ISSUER_URL", "")

		cfg, err := platform.Load()
		if err != nil {
			t.Fatalf("Load() error = %v, want nil (this field is optional)", err)
		}
		if cfg.CloudIdentityIssuerURL != "" {
			t.Errorf("Load().CloudIdentityIssuerURL = %q, want empty when unset", cfg.CloudIdentityIssuerURL)
		}
	})

	t.Run("a well-formed https URL with no path carries through", func(t *testing.T) {
		setRequiredEnv(t)
		t.Setenv("NARVI_CLOUD_IDENTITY_ISSUER_URL", "https://issuer.narvi.example.test")

		cfg, err := platform.Load()
		if err != nil {
			t.Fatalf("Load() error = %v, want nil", err)
		}
		if cfg.CloudIdentityIssuerURL != "https://issuer.narvi.example.test" {
			t.Errorf("Load().CloudIdentityIssuerURL = %q, want %q", cfg.CloudIdentityIssuerURL, "https://issuer.narvi.example.test")
		}
	})

	invalidCases := []struct {
		name string
		val  string
	}{
		{"not a URL at all", "://not a url"},
		{"missing scheme", "issuer.narvi.example.test"},
		{"non-http(s) scheme", "ftp://issuer.narvi.example.test"},
		{"missing host", "https:///.well-known"},
		// Same port-only hole as the OTLP endpoint's own table below, and
		// sharper here: an issuer naming no host is published in the
		// discovery document and becomes the `iss` claim customer clouds
		// match on.
		{"port-only authority names no host", "https://:8443"},
		{"carries a path", "https://issuer.narvi.example.test/tenant-a"},
		{"carries a query string", "https://issuer.narvi.example.test?x=1"},
		{"carries a fragment", "https://issuer.narvi.example.test#frag"},
		// A bare trailing slash is a REAL path (url.Parse's own Path ==
		// "/") that doubles up against the fixed "/.well-known/..."
		// suffix httpapi/oidcdiscovery.go appends by plain string
		// concatenation -- see canonicalCloudIdentityIssuerURL's own doc
		// comment. This case pins the mutation the adversarial review
		// caught: restoring the old "&& parsed.Path != \"/\"" exemption
		// makes THIS subtest fail (Load() would return nil error instead
		// of *InvalidCloudIdentityIssuerURLError).
		{"a bare trailing slash doubles up against the fixed jwks_uri suffix", "http://localhost:8080/"},
	}
	for _, tc := range invalidCases {
		t.Run(tc.name, func(t *testing.T) {
			setRequiredEnv(t)
			t.Setenv("NARVI_CLOUD_IDENTITY_ISSUER_URL", tc.val)

			_, err := platform.Load()
			if err == nil {
				t.Fatalf("Load() error = nil, want *platform.InvalidCloudIdentityIssuerURLError for %q", tc.val)
			}
			var urlErr *platform.InvalidCloudIdentityIssuerURLError
			if !errors.As(err, &urlErr) {
				t.Fatalf("Load() error = %v, want *platform.InvalidCloudIdentityIssuerURLError", err)
			}
		})
	}
}

// TestLoadOTLPEndpoint covers §33's ("control-plane OTLP export")
// NARVI_OTLP_ENDPOINT -- DELIBERATELY OPTIONAL (unset means SetupOTel keeps
// building the stdouttrace/stdoutmetric exporters it always has, byte-
// identical to every deployment before §33), mirroring
// objectStoreEndpointEnvVarName's own "absent = feature off" precedent one
// field instead of a whole typed sub-config -- but a non-empty value gets
// real URL-shape validation, exactly like TestLoadCloudIdentityIssuerURL
// immediately above, since a malformed collector address should refuse to
// boot loudly rather than surface as silent, permanent export failure.
//
// This is also this Step's own required mutation test for "make a
// malformed endpoint boot successfully": weakening/removing
// canonicalOTLPEndpointURL's own validation makes every subtest in
// invalidCases below fail (Load() would return nil error instead of
// *platform.InvalidOTLPEndpointError).
func TestLoadOTLPEndpoint(t *testing.T) {
	t.Run("unset succeeds with an empty value (capability off)", func(t *testing.T) {
		setRequiredEnv(t)
		t.Setenv("NARVI_OTLP_ENDPOINT", "")

		cfg, err := platform.Load()
		if err != nil {
			t.Fatalf("Load() error = %v, want nil (this field is optional)", err)
		}
		if cfg.OTLPEndpoint != "" {
			t.Errorf("Load().OTLPEndpoint = %q, want empty when unset", cfg.OTLPEndpoint)
		}
	})

	t.Run("a well-formed http URL with no path carries through", func(t *testing.T) {
		setRequiredEnv(t)
		t.Setenv("NARVI_OTLP_ENDPOINT", "http://otel-collector.narvi.example.test:4318")

		cfg, err := platform.Load()
		if err != nil {
			t.Fatalf("Load() error = %v, want nil", err)
		}
		if cfg.OTLPEndpoint != "http://otel-collector.narvi.example.test:4318" {
			t.Errorf("Load().OTLPEndpoint = %q, want %q", cfg.OTLPEndpoint, "http://otel-collector.narvi.example.test:4318")
		}
	})

	invalidCases := []struct {
		name string
		val  string
	}{
		{"not a URL at all", "://not a url"},
		{"missing scheme", "otel-collector.narvi.example.test:4318"},
		{"non-http(s) scheme", "grpc://otel-collector.narvi.example.test:4317"},
		{"missing host", "https:///v1/traces"},
		// A port-only authority: url.Parse gives Host==":4318" with an EMPTY
		// Hostname(), so the old parsed.Host=="" check accepted it, and
		// WithEndpointURL then exported to the LOCAL machine rather than any
		// collector -- verified by binding a listener and watching both the
		// trace and metric streams arrive there. Pins the Hostname() fix:
		// restoring parsed.Host=="" makes this subtest fail.
		{"port-only authority names no host", "http://:4318"},
		{"carries a path", "https://otel-collector.narvi.example.test/custom-prefix"},
		{"carries a query string", "https://otel-collector.narvi.example.test?x=1"},
		{"carries a fragment", "https://otel-collector.narvi.example.test#frag"},
		// A bare trailing slash is a REAL path (url.Parse's own Path ==
		// "/"), refused so the canonical value stays the one
		// "scheme://host" form SetupOTel joins each signal's route onto --
		// see canonicalOTLPEndpointURL's own doc comment.
		{"a bare trailing slash is a path", "http://localhost:4318/"},
	}
	for _, tc := range invalidCases {
		t.Run(tc.name, func(t *testing.T) {
			setRequiredEnv(t)
			t.Setenv("NARVI_OTLP_ENDPOINT", tc.val)

			_, err := platform.Load()
			if err == nil {
				t.Fatalf("Load() error = nil, want *platform.InvalidOTLPEndpointError for %q", tc.val)
			}
			var urlErr *platform.InvalidOTLPEndpointError
			if !errors.As(err, &urlErr) {
				t.Fatalf("Load() error = %v, want *platform.InvalidOTLPEndpointError", err)
			}
		})
	}
}

// TestLoadOIDCIssuerURL covers §41.3's own NARVI_OIDC_ISSUER shape
// validation (canonicalOIDCIssuerURL) -- all-or-none with
// NARVI_OIDC_CLIENT_ID/NARVI_OIDC_CLIENT_SECRET (see
// oidcIssuerEnvVarName's own doc comment), a well-formed absolute URL
// naming a host, no userinfo/query/fragment, https outside development.
//
// The "trailing slash preserved" subtest is this Step's own review-round-1
// regression test (finding O3/O4/O10): an earlier version of
// canonicalOIDCIssuerURL trimmed a trailing slash on the mistaken belief
// that go-oidc.NewProvider "trims it too" -- it only does so to build the
// discovery request URL, then requires the discovery document's own
// `issuer` field to equal the CONFIGURED string exactly
// (*oidc.IssuerMismatchError otherwise). Real IdPs that publish a
// trailing-slash issuer (Auth0: "https://TENANT.auth0.com/") could
// therefore never be configured at all -- restoring the old
// strings.TrimSuffix(parsed.String(), "/") call makes this subtest fail
// (Load().OIDCIssuer would come back without the trailing slash the
// operator configured).
func TestLoadOIDCIssuerURL(t *testing.T) {
	t.Run("unset succeeds with an empty value (second sign-in provider off)", func(t *testing.T) {
		setRequiredEnv(t)
		t.Setenv("NARVI_OIDC_ISSUER", "")
		t.Setenv("NARVI_OIDC_CLIENT_ID", "")
		t.Setenv("NARVI_OIDC_CLIENT_SECRET", "")

		cfg, err := platform.Load()
		if err != nil {
			t.Fatalf("Load() error = %v, want nil (all three unset is a valid, off configuration)", err)
		}
		if cfg.OIDCIssuer != "" {
			t.Errorf("Load().OIDCIssuer = %q, want empty when unset", cfg.OIDCIssuer)
		}
	})

	t.Run("only some of the three set is refused", func(t *testing.T) {
		setRequiredEnv(t)
		t.Setenv("NARVI_OIDC_ISSUER", "https://idp.example.test")
		t.Setenv("NARVI_OIDC_CLIENT_ID", "")
		t.Setenv("NARVI_OIDC_CLIENT_SECRET", "")

		_, err := platform.Load()
		if err == nil {
			t.Fatal("Load() error = nil, want *platform.InvalidOIDCConfigError for a partially-set OIDC config")
		}
		var cfgErr *platform.InvalidOIDCConfigError
		if !errors.As(err, &cfgErr) {
			t.Fatalf("Load() error = %v, want *platform.InvalidOIDCConfigError", err)
		}
	})

	t.Run("a well-formed https URL with no trailing slash carries through unchanged", func(t *testing.T) {
		setRequiredEnv(t)
		t.Setenv("NARVI_OIDC_ISSUER", "https://idp.example.test")
		t.Setenv("NARVI_OIDC_CLIENT_ID", "test-oidc-client-id")
		t.Setenv("NARVI_OIDC_CLIENT_SECRET", "test-oidc-client-secret")

		cfg, err := platform.Load()
		if err != nil {
			t.Fatalf("Load() error = %v, want nil", err)
		}
		if cfg.OIDCIssuer != "https://idp.example.test" {
			t.Errorf("Load().OIDCIssuer = %q, want %q", cfg.OIDCIssuer, "https://idp.example.test")
		}
	})

	t.Run("a trailing slash is PRESERVED, never stripped (Auth0-shaped issuer)", func(t *testing.T) {
		setRequiredEnv(t)
		t.Setenv("NARVI_OIDC_ISSUER", "https://tenant.eu.auth0.com/")
		t.Setenv("NARVI_OIDC_CLIENT_ID", "test-oidc-client-id")
		t.Setenv("NARVI_OIDC_CLIENT_SECRET", "test-oidc-client-secret")

		cfg, err := platform.Load()
		if err != nil {
			t.Fatalf("Load() error = %v, want nil", err)
		}
		if cfg.OIDCIssuer != "https://tenant.eu.auth0.com/" {
			t.Errorf("Load().OIDCIssuer = %q, want %q (trailing slash must survive verbatim)", cfg.OIDCIssuer, "https://tenant.eu.auth0.com/")
		}
	})

	t.Run("a bare http issuer is accepted in development", func(t *testing.T) {
		setRequiredEnv(t) // NARVI_STAGE=development
		t.Setenv("NARVI_OIDC_ISSUER", "http://127.0.0.1:9999/")
		t.Setenv("NARVI_OIDC_CLIENT_ID", "test-oidc-client-id")
		t.Setenv("NARVI_OIDC_CLIENT_SECRET", "test-oidc-client-secret")

		cfg, err := platform.Load()
		if err != nil {
			t.Fatalf("Load() error = %v, want nil (plain http is tolerated in development)", err)
		}
		if cfg.OIDCIssuer != "http://127.0.0.1:9999/" {
			t.Errorf("Load().OIDCIssuer = %q, want %q", cfg.OIDCIssuer, "http://127.0.0.1:9999/")
		}
	})

	invalidCases := []struct {
		name string
		val  string
	}{
		{"not a URL at all", "://not a url"},
		{"missing scheme", "idp.example.test"},
		{"non-http(s) scheme", "ftp://idp.example.test"},
		{"missing host", "https:///.well-known"},
		{"port-only authority names no host", "https://:8443"},
		{"carries userinfo", "https://user:pass@idp.example.test"},
		{"carries a query string", "https://idp.example.test?x=1"},
		{"carries a fragment", "https://idp.example.test#frag"},
	}
	for _, tc := range invalidCases {
		t.Run(tc.name, func(t *testing.T) {
			setRequiredEnv(t)
			t.Setenv("NARVI_OIDC_ISSUER", tc.val)
			t.Setenv("NARVI_OIDC_CLIENT_ID", "test-oidc-client-id")
			t.Setenv("NARVI_OIDC_CLIENT_SECRET", "test-oidc-client-secret")

			_, err := platform.Load()
			if err == nil {
				t.Fatalf("Load() error = nil, want *platform.InvalidOIDCIssuerURLError for %q", tc.val)
			}
			var urlErr *platform.InvalidOIDCIssuerURLError
			if !errors.As(err, &urlErr) {
				t.Fatalf("Load() error = %v, want *platform.InvalidOIDCIssuerURLError", err)
			}
		})
	}

	t.Run("http outside development is refused", func(t *testing.T) {
		setRequiredEnv(t)
		t.Setenv("NARVI_STAGE", "production")
		// TestLoad's own note: production also requires a Secure-cookie-
		// affecting set of prod-only env vars in some codepaths, but
		// canonicalOIDCIssuerURL's own scheme check runs before anything
		// downstream would need those -- if this subtest starts failing for
		// an unrelated missing-env reason, see setRequiredEnv's own doc
		// comment for what a production stage additionally requires.
		t.Setenv("NARVI_OIDC_ISSUER", "http://idp.example.test")
		t.Setenv("NARVI_OIDC_CLIENT_ID", "test-oidc-client-id")
		t.Setenv("NARVI_OIDC_CLIENT_SECRET", "test-oidc-client-secret")

		_, err := platform.Load()
		if err == nil {
			t.Fatal("Load() error = nil, want *platform.InvalidOIDCIssuerURLError (http is refused outside development)")
		}
		var urlErr *platform.InvalidOIDCIssuerURLError
		if !errors.As(err, &urlErr) {
			t.Fatalf("Load() error = %v, want *platform.InvalidOIDCIssuerURLError", err)
		}
	})
}

// TestLoadGitHubAPIBaseURL covers NARVI_GITHUB_API_BASE_URL (§41.1 review
// round 1, finding P2; narrowed by round 2, findings Q2/Q7/Q10/Q11): this
// value feeds ONLY the GitHub App client (githubapp/githubapi, plus
// verifyGitHubAppScopeAtBoot) -- never OAuth login or any user-token API
// call, both of which stay hard-coded to api.github.com regardless of
// this setting (controlplane/serve.go's own githubUserTokenAPIBaseURL).
// It exists solely so this repository's own verify-control-plane-image
// Makefile target can point the packaged image's GitHub App client at
// tools/ghappstub, so it may ONLY be set when Stage is StageDevelopment;
// Load refuses to boot with a named validation error otherwise. This is
// this Step's own required mutation test (§41.1 review round 2, findings
// Q7/Q10): weakening/removing either the stage gate or
// canonicalGitHubAPIBaseURL's own shape checks makes the corresponding
// subtest below fail.
func TestLoadGitHubAPIBaseURL(t *testing.T) {
	t.Run("unset defaults to https://api.github.com in every stage", func(t *testing.T) {
		for _, stage := range []string{"development", "staging", "production"} {
			t.Run(stage, func(t *testing.T) {
				setRequiredEnv(t)
				t.Setenv("NARVI_STAGE", stage)
				t.Setenv("NARVI_GITHUB_API_BASE_URL", "")

				cfg, err := platform.Load()
				if err != nil {
					t.Fatalf("Load() error = %v, want nil (this field is optional)", err)
				}
				if cfg.GitHubAPIBaseURL != "https://api.github.com" {
					t.Errorf("Load().GitHubAPIBaseURL = %q, want %q", cfg.GitHubAPIBaseURL, "https://api.github.com")
				}
			})
		}
	})

	t.Run("set in development is accepted and canonicalized", func(t *testing.T) {
		cases := []struct {
			name string
			val  string
			want string
		}{
			{"no trailing slash carries through unchanged", "http://localhost:18081", "http://localhost:18081"},
			{"a trailing slash is trimmed", "http://localhost:18081/", "http://localhost:18081"},
			{"a GHES-shaped path is preserved (trailing slash aside)", "https://ghes.corp/api/v3/", "https://ghes.corp/api/v3"},
			{"plain http is accepted in development", "http://host.docker.internal:18081", "http://host.docker.internal:18081"},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				setRequiredEnv(t) // sets NARVI_STAGE=development
				t.Setenv("NARVI_GITHUB_API_BASE_URL", tc.val)

				cfg, err := platform.Load()
				if err != nil {
					t.Fatalf("Load() error = %v, want nil", err)
				}
				if cfg.GitHubAPIBaseURL != tc.want {
					t.Errorf("Load().GitHubAPIBaseURL = %q, want %q", cfg.GitHubAPIBaseURL, tc.want)
				}
			})
		}
	})

	t.Run("set outside development is refused regardless of shape", func(t *testing.T) {
		for _, stage := range []string{"staging", "production"} {
			t.Run(stage, func(t *testing.T) {
				setRequiredEnv(t)
				t.Setenv("NARVI_STAGE", stage)
				// A perfectly well-formed https URL -- this must still be
				// refused: the gate is on Stage, not on URL shape (§41.1
				// review round 2, findings Q2/Q11 -- this is NOT GitHub
				// Enterprise Server support).
				t.Setenv("NARVI_GITHUB_API_BASE_URL", "https://ghes.corp/api/v3")

				_, err := platform.Load()
				if err == nil {
					t.Fatalf("Load() error = nil, want *platform.InvalidGitHubAPIBaseURLError when set outside development")
				}
				var urlErr *platform.InvalidGitHubAPIBaseURLError
				if !errors.As(err, &urlErr) {
					t.Fatalf("Load() error = %v, want *platform.InvalidGitHubAPIBaseURLError", err)
				}
			})
		}
	})

	t.Run("malformed, relative, or userinfo-bearing values are refused in development", func(t *testing.T) {
		invalidCases := []struct {
			name string
			val  string
		}{
			{"not a URL at all", "://not a url"},
			{"missing scheme (a relative path)", "/api/v3"},
			{"non-http(s) scheme", "ftp://ghes.corp/api/v3"},
			{"missing host", "https:///api/v3"},
			{"port-only authority names no host", "https://:8443"},
			{"carries userinfo", "https://user:pass@ghes.corp/api/v3"},
			{"carries a query string", "https://ghes.corp/api/v3?x=1"},
			{"carries a fragment", "https://ghes.corp/api/v3#frag"},
		}
		for _, tc := range invalidCases {
			t.Run(tc.name, func(t *testing.T) {
				setRequiredEnv(t) // sets NARVI_STAGE=development
				t.Setenv("NARVI_GITHUB_API_BASE_URL", tc.val)

				_, err := platform.Load()
				if err == nil {
					t.Fatalf("Load() error = nil, want *platform.InvalidGitHubAPIBaseURLError for %q", tc.val)
				}
				var urlErr *platform.InvalidGitHubAPIBaseURLError
				if !errors.As(err, &urlErr) {
					t.Fatalf("Load() error = %v, want *platform.InvalidGitHubAPIBaseURLError", err)
				}
			})
		}
	})
}

// TestLoadStoresTheBotTokenOnlyInGitHubOutbound is the structural half of
// §12.5's outbound axis that a guard over other packages cannot see: Load
// keeps the bot token in *GitHubOutboundConfig and NOWHERE else in Config
// -- no string field a consumer could read around the typed config (the
// shape Config.GitHubBotToken had) -- and, with GitHub outbound off, does
// not keep it at all (rule R5), even when the variable is set. Walks every
// field of the loaded Config by reflection, unexported ones included,
// skipping only the one place the token belongs.
func TestLoadStoresTheBotTokenOnlyInGitHubOutbound(t *testing.T) {
	const token = "gho_only-in-the-outbound-config"
	tests := []struct {
		name         string
		ingress      *string
		outbound     *string
		wantOutbound bool
	}{
		{name: "outbound on by default", wantOutbound: true},
		{name: "outbound off with the token set", ingress: ptr("slack,linear"), outbound: ptr("")},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			setRequiredEnv(t)
			setOrUnsetEnv(t, "NARVI_INGRESS_ENABLED", tc.ingress)
			setOrUnsetEnv(t, "NARVI_OUTBOUND_ENABLED", tc.outbound)
			t.Setenv("NARVI_GITHUB_BOT_TOKEN", token)
			if tc.ingress != nil {
				t.Setenv("NARVI_GITHUB_WEBHOOK_SECRET", "")
				t.Setenv("NARVI_GITHUB_BOT_HANDLE", "")
			}

			cfg, err := platform.Load()
			if err != nil {
				t.Fatalf("Load() error = %v, want nil", err)
			}
			if got := cfg.GitHubOutbound != nil; got != tc.wantOutbound {
				t.Fatalf("Load().GitHubOutbound != nil = %v, want %v", got, tc.wantOutbound)
			}

			var holders []string
			collectStringsHolding(reflect.ValueOf(*cfg), "Config", token, 0, &holders)
			if len(holders) > 0 {
				t.Errorf("the bot token is stored outside Config.GitHubOutbound, at %v -- consumers must receive it only as *platform.GitHubOutboundConfig", holders)
			}
		})
	}
}

// collectStringsHolding appends to holders the path of every string within v
// that contains needle, descending through structs, pointers, slices, arrays,
// maps and interfaces -- but never into a *platform.GitHubOutboundConfig, the
// one place the bot token is allowed to live.
func collectStringsHolding(v reflect.Value, path, needle string, depth int, holders *[]string) {
	if depth > 12 || !v.IsValid() {
		return
	}
	switch v.Kind() {
	case reflect.String:
		if strings.Contains(v.String(), needle) {
			*holders = append(*holders, path)
		}
	case reflect.Pointer, reflect.Interface:
		if v.IsNil() || v.Type() == reflect.TypeOf((*platform.GitHubOutboundConfig)(nil)) {
			return
		}
		collectStringsHolding(v.Elem(), path, needle, depth+1, holders)
	case reflect.Struct:
		for i := 0; i < v.NumField(); i++ {
			collectStringsHolding(v.Field(i), path+"."+v.Type().Field(i).Name, needle, depth+1, holders)
		}
	case reflect.Slice, reflect.Array:
		for i := 0; i < v.Len(); i++ {
			collectStringsHolding(v.Index(i), fmt.Sprintf("%s[%d]", path, i), needle, depth+1, holders)
		}
	case reflect.Map:
		iter := v.MapRange()
		for iter.Next() {
			collectStringsHolding(iter.Key(), path+"{key}", needle, depth+1, holders)
			collectStringsHolding(iter.Value(), path+"{value}", needle, depth+1, holders)
		}
	}
}

// TestLoadReviewSizeExcludedPaths covers §26.3's size-rule patterns:
// unset is the built-in default, set replaces it, set to empty excludes
// nothing, and an entry that cannot mean what it says refuses to boot.
func TestLoadReviewSizeExcludedPaths(t *testing.T) {
	str := func(s string) *string { return &s }
	tests := []struct {
		name      string
		value     *string
		want      []string
		wantError string
	}{
		{name: "unset is the built-in default", value: nil, want: reviewtriage.DefaultSizeExclusions()},
		{name: "set replaces the default", value: str(" *_test.go , **/fixtures/** ,, vendor/**, my dir/*.md"), want: []string{"*_test.go", "**/fixtures/**", "vendor/**", "my dir/*.md"}},
		{name: "set to empty excludes nothing", value: str(""), want: []string{}},
		{name: "a negated entry refuses to boot", value: str("*_test.go,!docs/keep.md"), wantError: `invalid entry "!docs/keep.md" in NARVI_REVIEW_SIZE_EXCLUDED_PATHS: the pattern dialect has no negation`},
		{name: "a character class refuses to boot", value: str("[Tt]est/**"), wantError: `invalid entry "[Tt]est/**" in NARVI_REVIEW_SIZE_EXCLUDED_PATHS: the pattern dialect has no character class`},
		{name: "a brace list refuses to boot", value: str("*.{md,rst}"), wantError: `invalid entry "*.{md" in NARVI_REVIEW_SIZE_EXCLUDED_PATHS: the pattern dialect has no brace list`},
		{name: "an escape refuses to boot", value: str(`docs\*.md`), wantError: `the pattern dialect has no escape`},
		{name: "a comment refuses to boot", value: str("#generated"), wantError: `the pattern dialect has no comment`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			setRequiredEnv(t)
			setOrUnsetEnv(t, "NARVI_REVIEW_SIZE_EXCLUDED_PATHS", tt.value)

			cfg, err := platform.Load()
			if tt.wantError != "" {
				var target *platform.InvalidReviewSizeExcludedPathError
				if !errors.As(err, &target) || !strings.Contains(err.Error(), tt.wantError) {
					t.Fatalf("Load() error = %v, want an InvalidReviewSizeExcludedPathError containing %q", err, tt.wantError)
				}
				return
			}
			if err != nil {
				t.Fatalf("Load() error = %v, want nil", err)
			}
			if !reflect.DeepEqual(cfg.ReviewSizeExcludedPaths, tt.want) {
				t.Errorf("ReviewSizeExcludedPaths = %q, want %q", cfg.ReviewSizeExcludedPaths, tt.want)
			}
		})
	}
}

// TestConfig_RuntimeOffer: OpenCode is always offered, picking its own
// model; pi only while a pi default model is set, with it as its default;
// each with the table's declaration; the default is AgentRuntimeDefault,
// OpenCode when unset; a pi default with no pi default model, which Load
// refuses, cannot be built either.
func TestConfig_RuntimeOffer(t *testing.T) {
	t.Parallel()
	const model = "anthropic/claude-haiku-4-5"
	for _, tc := range []struct {
		name    string
		cfg     platform.Config
		def     agentruntime.Name
		piModel string // "" when pi is not offered
		wantErr error
	}{
		{name: "nothing configured", def: agentruntime.OpenCode},
		{name: "a pi default model, opencode the default", cfg: platform.Config{AgentRuntimeDefault: agentruntime.OpenCode, PiDefaultModel: model}, def: agentruntime.OpenCode, piModel: model},
		{name: "pi the default", cfg: platform.Config{AgentRuntimeDefault: agentruntime.Pi, PiDefaultModel: model}, def: agentruntime.Pi, piModel: model},
		{name: "pi the default with no model", cfg: platform.Config{AgentRuntimeDefault: agentruntime.Pi}, wantErr: agentruntime.ErrRuntimeNotOffered},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			offer, err := tc.cfg.RuntimeOffer()
			if !errors.Is(err, tc.wantErr) {
				t.Fatalf("RuntimeOffer() error = %v, want %v", err, tc.wantErr)
			}
			if err != nil {
				return
			}
			if offer.Default() != tc.def {
				t.Errorf("Default() = %q, want %q", offer.Default(), tc.def)
			}
			openCode, ok := offer.Lookup(agentruntime.OpenCode)
			want, _ := agentruntime.Declared(agentruntime.OpenCode)
			if !ok || openCode.DefaultModel != "" || !reflect.DeepEqual(openCode.Capabilities, want) {
				t.Errorf("Lookup(opencode) = %+v, %v; want the table's row, picking its own model", openCode, ok)
			}
			pi, ok := offer.Lookup(agentruntime.Pi)
			if ok != (tc.piModel != "") {
				t.Fatalf("pi offered = %v, want %v", ok, tc.piModel != "")
			}
			want, _ = agentruntime.Declared(agentruntime.Pi)
			if ok && (pi.DefaultModel != tc.piModel || !reflect.DeepEqual(pi.Capabilities, want)) {
				t.Errorf("Lookup(pi) = %+v, want the table's row with default model %q", pi, tc.piModel)
			}
		})
	}
}
