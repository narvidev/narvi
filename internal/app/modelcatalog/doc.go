// Package modelcatalog is §8.8's own "Catalog" deliverable
// (§8.8; §8 item 8; §29; §25.2's own "GET
// /provider catalog is the source of truth for providers/models/variants/
// cost" framing).
//
// # Two catalogues until OpenCode's removal (§45.3)
//
// snapshot.json is pi's catalogue, served by PiCatalog. `make pi-catalog`
// generates it, with no network, from the bundled model data of the pi-ai
// package pinned in piruntime/package-lock.json
// (piruntime/catalog/generate.mjs): the providers pi runs a model of (the
// three, openai-codex, and the providers opened on 2026-12-18, which pi
// declares only once Narvi's credential table holds them), chat models
// only, each model's thinking levels and default level computed by pi-ai's
// own functions, base prices plus tiers, and a model pi prices at 0 left
// unpriced (a nil Cost), never free. CI regenerates it and fails on any
// difference, so it is never edited by hand.
//
// opencode_snapshot.json is OpenCode's catalogue, described below, kept by
// hand until OpenCode's removal. Catalog serves it byte for byte: GET
// /api/models and the counter-reviewer pick (internal/app/reviewtriage)
// read it, and sessions on pi will read PiCatalog once they run.
//
// # Structural decision (named here, since §29 leaves it open)
//
// opencode_snapshot.json is a control-plane-embedded SNAPSHOT of
// OpenCode's own live GET /provider catalog for the 3 providers §25.1
// already wires credential injection for (google/anthropic/openai) --
// live-verified against the pinned OpenCode 1.17.15 binary during this
// Step's own implementation research (a clean-config instance; the same
// discipline §25.2's own Gemini finding used), NOT a live per-sandbox
// proxy.
//
// Why a snapshot, not a live call: the control-plane image does not ship
// the OpenCode binary (§29.9's own identical reasoning for why the
// ChatGPT device-flow client is a direct CP-side adapter rather than
// brokered through a spawned sandbox) -- there is no running OpenCode
// server this package could query even if it wanted to. This mirrors the
// SAME "pinned known-good set" convention §7 already established for the
// sandbox-side per-turn fallback (internal/adapters/outbound/opencode's
// own resolveProviderModel/fallbackModel) -- applied here as the control
// plane's ONLY source rather than a fallback of last resort. Refreshed
// by hand whenever the pinned OpenCode version bumps, exactly like that
// fallback constant already is.
//
// Every model id is the exact catalog id OpenCode itself recognizes,
// usable verbatim as the "<providerId>/<modelId>" string modelId/
// buildModelId/effort/buildEffort already accept end to end (§25.1's own
// "no Narvi-side allowlist" passthrough, unchanged by this catalog's
// existence -- it is a discovery aid, never a validating allowlist: an
// unlisted "provider/model" string still works exactly as it does today,
// resolved live by the sandbox-side adapter at dispatch time).
//
// A live per-sandbox catalog proxy (a new wire command surfacing THIS
// session's exact sandbox's own live catalog) is a natural future
// extension once Phase 7's composer actually needs it, but is
// deliberately NOT built here -- REST is additive, so adding one later
// costs nothing today.
package modelcatalog
