package httpapi

import (
	"net/http"
	"strings"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/narvidev/narvi/internal/adapters/outbound/postgres"
	"github.com/narvidev/narvi/internal/app/auditlog"
	"github.com/narvidev/narvi/internal/platform"
)

// This file holds the two steps every audited write of technical plan §51.2
// shares: the write's transaction begins with beginAuditedWrite, and
// commitAuditedWrite records the write's one audit_log row on that
// transaction and commits it, so the change and its row land together or
// not at all (§13.3). A row names the scope, the target and what changed;
// a secret, a credential or a configuration document is named by its scope
// and its name, never by its value, a hash, a prefix or a length.
//
// The control plane's register of writing routes (internal/ops,
// RouteAudits) binds each route to the action its handler records here.

// beginAuditedWrite begins the write's transaction on pool, answering 500
// and returning false when it cannot. The caller defers the rollback.
func beginAuditedWrite(w http.ResponseWriter, r *http.Request, pool *pgxpool.Pool, what string) (pgx.Tx, bool) {
	tx, err := pool.Begin(r.Context())
	if err != nil {
		platform.Logger(r.Context()).Error("httpapi: "+what+": begin tx failed", "error", err)
		writeError(w, http.StatusInternalServerError, "internal error")
		return nil, false
	}
	return tx, true
}

// commitAuditedWrite records the write's audit row on tx, by actor, and
// commits tx. It answers 500 and returns false when either fails, the
// caller's deferred rollback then undoing the write.
func commitAuditedWrite(w http.ResponseWriter, r *http.Request, tx pgx.Tx, auditLog *postgres.AuditLogStore, actor pgtype.UUID, action, resourceType, resourceID string, detail map[string]any) bool {
	ctx := r.Context()
	logger := platform.Logger(ctx)
	if err := auditlog.Record(ctx, auditLog.WithTx(tx), actor, action, resourceType, resourceID, detail); err != nil {
		logger.Error("httpapi: record audit log failed", "error", err, "action", action, "resource_type", resourceType, "resource_id", resourceID)
		writeError(w, http.StatusInternalServerError, "internal error")
		return false
	}
	if err := tx.Commit(ctx); err != nil {
		logger.Error("httpapi: commit audited write failed", "error", err, "action", action, "resource_type", resourceType, "resource_id", resourceID)
		writeError(w, http.StatusInternalServerError, "internal error")
		return false
	}
	return true
}

// auditURL is a URL as an audit row records it: its scheme, host, port and
// path, never its user information, query or fragment, which can carry a
// credential. It cuts the text rather than parse it, so a URL template's
// placeholders, braces in the host included, are kept as written.
func auditURL(raw string) string {
	s := raw
	if i := strings.IndexAny(s, "?#"); i >= 0 {
		s = s[:i]
	}
	prefix, rest := "", s
	switch {
	case strings.Contains(s, "://"):
		i := strings.Index(s, "://") + len("://")
		prefix, rest = s[:i], s[i:]
	case strings.HasPrefix(s, "//"):
		prefix, rest = "//", s[len("//"):]
	}
	authority, path := rest, ""
	if i := strings.IndexByte(rest, '/'); i >= 0 {
		authority, path = rest[:i], rest[i:]
	}
	if i := strings.LastIndexByte(authority, '@'); i >= 0 {
		authority = authority[i+1:]
	}
	return prefix + authority + path
}

// scopeTargetDetail adds "scope" and, when the scope has one, "scope_target"
// (a repository's full name or an environment's id) to detail.
func scopeTargetDetail(detail map[string]any, scope string, scopeTargetID *string) map[string]any {
	detail["scope"] = scope
	if scopeTargetID != nil {
		detail["scope_target"] = *scopeTargetID
	}
	return detail
}
