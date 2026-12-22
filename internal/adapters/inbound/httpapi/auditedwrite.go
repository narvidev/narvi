package httpapi

import (
	"net/http"
	"net/url"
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

// auditURLUnparsed stands in an audit row for the part of a URL auditURL
// cannot read safely: '<' and '>' appear in no URL, so it reads as no host.
const auditURLUnparsed = "<unparsed>"

// auditURL is a URL as an audit row records it: the scheme, host, port and
// path url.Parse reads in it, never its user information, query or
// fragment, which can carry a credential. A URL url.Parse rejects, one with
// a scheme but no authority, or one holding an '@' past its authority is
// recorded by the scheme it opens with and auditURLUnparsed alone: such an
// '@' can end user information whose password holds a '/', '?' or '#',
// which url.Parse takes for the end of the host ("https://admin:12/pw@host"
// parses as host "admin:12" and path "/pw@host"), and an opaque URL's
// scheme can be a user name ("admin:pw@host"). No piece of the text is cut
// by hand. A preview endpoint template, a host label such as "pr-{pr}",
// parses as a path and is kept as written.
func auditURL(raw string) string {
	u, err := url.Parse(raw)
	if err != nil || (u.Scheme != "" && u.Host == "") || strings.Contains(u.Path+u.RawQuery+u.Fragment, "@") {
		if scheme := auditURLScheme(raw); scheme != "" {
			return scheme + "://" + auditURLUnparsed
		}
		return auditURLUnparsed
	}
	var b strings.Builder
	if u.Scheme != "" {
		b.WriteString(u.Scheme + ":")
	}
	if u.Host != "" || u.User != nil {
		b.WriteString("//" + u.Host)
	}
	b.WriteString(u.Path)
	return b.String()
}

// auditURLScheme is the scheme raw opens with, lower-cased, when "://"
// follows it (RFC 3986: a letter, then letters, digits, '+', '-' or '.'),
// and "" otherwise: a word before a lone ':' can be a user name.
func auditURLScheme(raw string) string {
	scheme, _, ok := strings.Cut(raw, "://")
	if !ok {
		return ""
	}
	for i, c := range scheme {
		switch {
		case 'a' <= c && c <= 'z', 'A' <= c && c <= 'Z':
		case i > 0 && ('0' <= c && c <= '9' || c == '+' || c == '-' || c == '.'):
		default:
			return ""
		}
	}
	return strings.ToLower(scheme)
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
