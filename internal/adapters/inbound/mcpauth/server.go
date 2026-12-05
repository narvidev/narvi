package mcpauth

import (
	"context"
	"embed"
	"encoding/json"
	"errors"
	"fmt"
	"html/template"
	"strconv"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/narvidev/narvi/internal/adapters/outbound/cimdfetch"
	"github.com/narvidev/narvi/internal/adapters/outbound/postgres"
	"github.com/narvidev/narvi/internal/adapters/outbound/postgres/sqlcgen"
	"github.com/narvidev/narvi/internal/domain/mcpclient"
	"github.com/narvidev/narvi/internal/domain/mcpscope"
	"github.com/narvidev/narvi/internal/domain/platformswitch"
	"github.com/narvidev/narvi/internal/platform"
)

//go:embed templates/*.html
var templatesFS embed.FS

// Config is New's own configuration.
type Config struct {
	// PublicBaseURL is platform.Config.PublicBaseURL; every identifier
	// the server advertises derives from it (DeriveIdentifiers).
	PublicBaseURL string
	// Enabled is platform.Config.MCPEnabled. The routes are mounted
	// either way (behind the 503 enabled-gate); Enabled only decides
	// whether New insists that PublicBaseURL is a bare origin, so a
	// deployment that never turns the surface on is never refused boot
	// over it.
	Enabled bool
	// Scopes is every scope this build advertises -- exactly what the
	// MCP tool table requires (internal/adapters/inbound/mcp's
	// AdvertisedScopes). The authorization endpoint refuses anything
	// else.
	Scopes []mcpscope.Scope
	// Timeouts supplies the MCP lifetimes (technical plan §43.16) and the
	// metadata-document cache ceiling (§43.15).
	Timeouts platform.Timeouts
	// Mechanisms is which client-registration mechanisms this deployment
	// accepts beside pre-registration (platform.Config.MCPCIMDEnabled,
	// MCPDCREnabled; technical plan §43.15). A client registered through a
	// mechanism that is off is refused everywhere, like a disabled one.
	Mechanisms mcpclient.Mechanisms
	// Switches narrows Mechanisms by the runtime offs (technical plan
	// §40.2's amendment): every place that reads a mechanism reads it
	// through Switches on that request, so a mechanism an administrator
	// turns off refuses its clients on the next request and comes back
	// when the off is cleared, never beyond Mechanisms.
	// *platformswitch.Reader (internal/app) in production; nil reads
	// Mechanisms as configured, with no runtime switch (tests only).
	Switches MechanismSwitches
}

// MechanismSwitches is how the authorization server and the bearer gate
// read the client-registration mechanisms at runtime: env, cleared of each
// mechanism turned off at runtime, and of both when the runtime switches
// cannot be read.
type MechanismSwitches interface {
	MCPMechanisms(ctx context.Context, env mcpclient.Mechanisms) (on mcpclient.Mechanisms, read bool)
	// RefuseClient counts one request refused because a client's
	// mechanism is off at runtime; called once per refused request.
	RefuseClient(ctx context.Context, kind mcpclient.Kind, read bool, site platformswitch.Site)
}

// MetadataFetcher fetches one client ID metadata document --
// *cimdfetch.Fetcher in production, the only implementation that may ever
// reach the network (its SSRF guard is the reason it exists); tests serve
// documents from memory through the same interface.
type MetadataFetcher interface {
	Fetch(ctx context.Context, clientIDURL string) (cimdfetch.Result, error)
}

// Deps are the stores the authorization server reads and writes.
type Deps struct {
	Pool         *pgxpool.Pool
	Clients      *postgres.MCPOAuthClientStore
	Grants       *postgres.MCPOAuthGrantStore
	UserSessions *postgres.UserSessionStore
	Users        *postgres.UserStore
	AuditLog     *postgres.AuditLogStore
	// Metadata fetches client ID metadata documents. Required while
	// Config.Mechanisms.MetadataDocuments is on, unused otherwise.
	Metadata MetadataFetcher
}

// Server is the MCP authorization server's HTTP surface (technical plan
// §43.13-§43.16). Every exported method is one route's handler.
type Server struct {
	cfg     Config
	deps    Deps
	ids     Identifiers
	scopes  []mcpscope.Scope
	prmJSON []byte
	// asmJSON is the authorization server metadata for each set of
	// mechanisms a runtime off can narrow Mechanisms to, so the document a
	// request is served names exactly the mechanisms on for it.
	asmJSON map[mcpclient.Mechanisms][]byte
	// metadataCacheControl is both discovery documents' Cache-Control,
	// from platform.Timeouts.MCPDiscoveryCacheMaxAge.
	metadataCacheControl string
	consentTpl           *template.Template
	errorTmpl            *template.Template
}

// New builds a Server. It fails for a PublicBaseURL that is not an
// absolute URL, for one that is not a bare origin while Enabled
// (ValidatePublicBaseURL), and for a scope outside mcpscope's vocabulary
// (a wiring defect).
func New(cfg Config, deps Deps) (*Server, error) {
	ids, err := DeriveIdentifiers(cfg.PublicBaseURL)
	if err != nil {
		return nil, err
	}
	if cfg.Enabled {
		if err := ValidatePublicBaseURL(cfg.PublicBaseURL); err != nil {
			return nil, err
		}
	}
	if cfg.Mechanisms.MetadataDocuments && deps.Metadata == nil {
		return nil, errors.New("mcpauth: client ID metadata documents are enabled but no metadata fetcher is wired")
	}
	scopes := make([]mcpscope.Scope, 0, len(cfg.Scopes))
	for _, sc := range cfg.Scopes {
		if !mcpscope.Known(sc) {
			return nil, fmt.Errorf("mcpauth: advertised scope %q is not in mcpscope.Vocabulary", sc)
		}
		scopes = append(scopes, sc)
	}
	consentTpl, err := template.ParseFS(templatesFS, "templates/consent.html")
	if err != nil {
		return nil, fmt.Errorf("mcpauth: parse consent template: %w", err)
	}
	errorTmpl, err := template.ParseFS(templatesFS, "templates/error.html")
	if err != nil {
		return nil, fmt.Errorf("mcpauth: parse error template: %w", err)
	}
	s := &Server{cfg: cfg, deps: deps, ids: ids, scopes: scopes, consentTpl: consentTpl, errorTmpl: errorTmpl}
	s.metadataCacheControl = "public, max-age=" + strconv.Itoa(int(platform.DurationToSeconds(cfg.Timeouts.MCPDiscoveryCacheMaxAge)))
	if s.prmJSON, err = json.Marshal(s.protectedResourceMetadata()); err != nil {
		return nil, fmt.Errorf("mcpauth: encode protected resource metadata: %w", err)
	}
	s.asmJSON = make(map[mcpclient.Mechanisms][]byte, 4)
	for _, md := range []bool{false, cfg.Mechanisms.MetadataDocuments} {
		for _, dr := range []bool{false, cfg.Mechanisms.DynamicRegistration} {
			m := mcpclient.Mechanisms{MetadataDocuments: md, DynamicRegistration: dr}
			if s.asmJSON[m], err = json.Marshal(s.authorizationServerMetadata(m)); err != nil {
				return nil, fmt.Errorf("mcpauth: encode authorization server metadata: %w", err)
			}
		}
	}
	return s, nil
}

// Identifiers returns the identifiers this server advertises.
func (s *Server) Identifiers() Identifiers { return s.ids }

// clientUsable reports whether client may take part in an authorization
// right now: not disabled by an operator, and registered through a
// mechanism this deployment accepts on this request (mcpclient.Mechanisms.
// Accepts, through mechanisms). Every
// place that lets a client act -- the authorization endpoint, both consent
// routes, the token endpoint -- asks this one question, and
// auth.RequireMCPBearer asks the same of every /mcp call; only RFC 7009
// revocation does not, since giving access back is always allowed.
func (s *Server) clientUsable(ctx context.Context, client sqlcgen.McpOauthClient) bool {
	if client.DisabledAt.Valid {
		return false
	}
	kind := mcpclient.Kind(client.Kind)
	on, read := s.mechanisms(ctx)
	if on.Accepts(kind) {
		return true
	}
	// Refused because the runtime turned the mechanism off, not the
	// environment: counted once, here, where the request is refused.
	if s.cfg.Switches != nil && s.cfg.Mechanisms.Accepts(kind) {
		s.cfg.Switches.RefuseClient(ctx, kind, read, platformswitch.SiteMCPAuthorization)
	}
	return false
}

// mechanisms returns the client-registration mechanisms on for this
// request: Config.Mechanisms narrowed by the runtime offs, read now.
func (s *Server) mechanisms(ctx context.Context) (on mcpclient.Mechanisms, read bool) {
	if s.cfg.Switches == nil {
		return s.cfg.Mechanisms, true
	}
	return s.cfg.Switches.MCPMechanisms(ctx, s.cfg.Mechanisms)
}

// scopeDescriptions is what the consent page says each scope allows. Every
// scope in mcpscope.Vocabulary must have one (TestScopeDescriptions_Cover
// Vocabulary): the page never shows a user a scope it cannot explain.
var scopeDescriptions = map[mcpscope.Scope]string{
	mcpscope.Read:  "Read the model catalog and this deployment's sessions, with exactly the visibility your own account has.",
	mcpscope.Write: "Start sessions, send prompts, approve or reject plans, request revisions and stop sessions as you. This can run code in your repositories and spend on models, within what your own role allows.",
}

// errNoDescription is returned by describeScope for a scope with no
// consent-page description.
var errNoDescription = errors.New("mcpauth: scope has no consent description")

func describeScope(sc mcpscope.Scope) (string, error) {
	d, ok := scopeDescriptions[sc]
	if !ok {
		return "", fmt.Errorf("%w: %q", errNoDescription, sc)
	}
	return d, nil
}
