// This file (uploadtoolprompt.go) extends §8.2's verdict-tool placeholder
// substitution (internal/sandboxagent/reviewtools, reviewverdicttoolprompt.go,
// whose top doc comment gives the full rationale) to a second tool, never
// a second substitution scheme: §8.6 ("uploads, blob storage & the
// in-sandbox download_file tool", §28.5). internal/domain/upload's own
// BaseURLPlaceholder/BearerPlaceholder/GenPlaceholder (rendered into a
// build turn's own attachment block and upload-tool note by
// internal/adapters/inbound/httpapi's createTurnLocked, at turn-creation
// time, for the identical "no live sandbox/gen yet" reason review's own
// placeholders exist) are resolved by renderUploadToolPromptText below,
// via the SAME reviewtools.ControlPlaneHTTPBase derivation
// reviewtools.ReviewVerdictToolURL itself is built on -- BaseURLPlaceholder
// deliberately expands to scheme://host ONLY (no path): unlike the verdict
// tool's one fixed path, an attachment block can name an arbitrary number
// of per-attachment paths, each already baked into the rendered text
// verbatim (sessionID/uploadID are non-secret, already-known
// server-generated UUIDs at render time -- see
// internal/domain/upload/prompt.go's own doc comment).
//
// It stayed here when the verdict tool's substitution moved to
// reviewtools: an upload is not a review tool, and nothing but this
// binary substitutes it. Like that substitution it is unconditional: a
// prompt with none of the upload placeholders is returned byte-for-byte
// unchanged.

package main

import (
	"log/slog"
	"strconv"
	"strings"

	"github.com/narvidev/narvi/contracts/gen/go/sessionconfig"
	domainupload "github.com/narvidev/narvi/internal/domain/upload"
	"github.com/narvidev/narvi/internal/sandboxagent/reviewtools"
)

// renderUploadToolPromptText substitutes internal/domain/upload's own
// BaseURLPlaceholder/BearerPlaceholder/GenPlaceholder with this sandbox's
// OWN, live, current-gen values -- see this file's own top doc comment
// for the full rationale, and internal/domain/upload/prompt.go's own doc
// comment for why BaseURLPlaceholder is scheme://host ONLY, no path.
// Mirrors reviewtools.RenderVerdictToolPromptText's own structure and
// error handling exactly (nil cfg / malformed ControlPlaneWsUrl both
// degrade to "leave placeholders unresolved", never turn-fatal).
func renderUploadToolPromptText(text string, cfg *sessionconfig.SessionConfig) string {
	if cfg == nil {
		return text
	}
	if !strings.Contains(text, domainupload.BaseURLPlaceholder) &&
		!strings.Contains(text, domainupload.BearerPlaceholder) &&
		!strings.Contains(text, domainupload.GenPlaceholder) {
		// The common case (a turn with no attachments -- RenderUploadToolNote
		// is unconditional, so this branch is actually rarer than the
		// verdict tool's own identical fast path, but kept for symmetry and
		// to skip the URL derivation below whenever genuinely nothing needs
		// it, e.g. a plain string field neither renderer ever touches).
		return text
	}

	base, err := reviewtools.ControlPlaneHTTPBase(cfg.ControlPlaneWsUrl)
	if err != nil {
		slog.Warn("sandbox-agent: derive upload-tool base URL failed; leaving prompt placeholders unresolved", "error", err)
		return text
	}

	text = strings.ReplaceAll(text, domainupload.BaseURLPlaceholder, base)
	text = strings.ReplaceAll(text, domainupload.BearerPlaceholder, cfg.SandboxToken)
	text = strings.ReplaceAll(text, domainupload.GenPlaceholder, strconv.Itoa(cfg.Gen))
	return text
}
