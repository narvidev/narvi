// Package platformswitch is how a gate reads the platform switches turned
// off at runtime (technical plan §40.2's amendment): Reader reads
// platform_switch_off on every call, with no cache, folds it with the
// environment's value (internal/domain/platformswitch.Effective), and
// counts each refusal.
//
// Reader keeps no state. That is why a process that has not read the
// switches yet cannot read one as on: there is no cache to be empty, and a
// read that fails reads every switch as off.
package platformswitch

import (
	"context"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5/pgxpool"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/metric"

	"github.com/narvidev/narvi/internal/adapters/outbound/postgres"
	"github.com/narvidev/narvi/internal/domain/integrations"
	"github.com/narvidev/narvi/internal/domain/mcpclient"
	domain "github.com/narvidev/narvi/internal/domain/platformswitch"
	"github.com/narvidev/narvi/internal/platform"
)

// meterName is this package's OTel meter name, on the "narvi/<package>"
// convention.
const meterName = "narvi/platformswitch"

// The refusal counter's reason label.
const (
	reasonOff        = "off"
	reasonUnreadable = "unreadable"
)

// source is the read Reader makes: the names of the switches turned off at
// runtime. *postgres.PlatformSettingsStore in production.
type source interface {
	PlatformSwitchOffs(ctx context.Context) ([]string, error)
}

// Reader reads the platform switches for the gates and counts what they
// refuse. Every component that holds a gate shares the one Reader the
// composition root builds, or builds its own from its pool (NewReader);
// they share one counter, since the meter provider returns the same
// instrument for the same name.
type Reader struct {
	src     source
	refused metric.Int64Counter
}

// NewReader builds a Reader that reads the switches on pool. It fails only
// if the refusal counter cannot be built.
func NewReader(pool *pgxpool.Pool) (*Reader, error) {
	return newReader(postgres.NewPlatformSettingsStore(pool))
}

func newReader(src source) (*Reader, error) {
	refused, err := otel.Meter(meterName).Int64Counter(
		"platform_switch_refused_total",
		metric.WithDescription("Requests, deliveries and client-registration mechanisms a gate refused because a platform switch is off at runtime (reason off) or the runtime switches could not be read (reason unreadable) -- technical plan §40.2's amendment. A switch the environment has off is not counted: that is configuration, not a runtime refusal."),
		metric.WithUnit("{refusal}"),
	)
	if err != nil {
		return nil, fmt.Errorf("platformswitch: construct platform_switch_refused_total counter: %w", err)
	}
	return &Reader{src: src, refused: refused}, nil
}

// Offs reads the switches turned off at runtime. An error is the read's
// own: the caller reads every switch as off.
func (r *Reader) Offs(ctx context.Context) (domain.Offs, error) {
	names, err := r.src.PlatformSwitchOffs(ctx)
	if err != nil {
		return nil, fmt.Errorf("platformswitch: read the runtime switches: %w", err)
	}
	return domain.OffsOf(names), nil
}

// On reports whether s is on for site: configured by the environment, and
// neither turned off at runtime nor implied off, the runtime switches read
// now. A switch the environment has off answers false with no read. A
// runtime refusal is counted, with attrs -- slog key-value pairs naming
// the request or delivery -- on its log line; a read that fails is a
// refusal, never a pass.
func (r *Reader) On(ctx context.Context, s domain.Switch, configured bool, site domain.Site, attrs ...any) bool {
	if !configured {
		return false
	}
	offs, err := r.Offs(ctx)
	if domain.Effective(s, configured, offs, err == nil) {
		return true
	}
	r.refuse(ctx, s, site, err, attrs...)
	return false
}

// refuse counts and logs one runtime refusal of s at site: unreadable when
// err is set, off otherwise.
func (r *Reader) refuse(ctx context.Context, s domain.Switch, site domain.Site, err error, attrs ...any) {
	reason := reasonOff
	logger := platform.Logger(ctx).With(attrs...)
	if err != nil {
		reason = reasonUnreadable
		logger.Warn("platformswitch: the runtime switches could not be read; the switch reads as off",
			"switch", string(s), "site", string(site), "error", err)
	} else {
		logger.Debug("platformswitch: refused: the switch is off at runtime", "switch", string(s), "site", string(site))
	}
	r.refused.Add(ctx, 1, metric.WithAttributes(
		attribute.String("switch", string(s)),
		attribute.String("site", string(site)),
		attribute.String("reason", reason),
	))
}

// MCPMechanisms returns env, the client-registration mechanisms the
// environment accepts, with each one turned off at runtime cleared, and
// both cleared when the runtime switches cannot be read; read reports
// whether they could be. Pre-registration is not a switch:
// mcpclient.Mechanisms.Accepts always accepts it. With both mechanisms off
// in the environment there is nothing to narrow, and nothing is read.
//
// It counts nothing: narrowing the mechanisms refuses no request by
// itself, since the request's client may be pre-registered. The caller
// counts the request it does refuse, once, through RefuseClient.
func (r *Reader) MCPMechanisms(ctx context.Context, env mcpclient.Mechanisms) (on mcpclient.Mechanisms, read bool) {
	if !env.MetadataDocuments && !env.DynamicRegistration {
		return env, true
	}
	offs, err := r.Offs(ctx)
	if err != nil {
		platform.Logger(ctx).Warn("platformswitch: the runtime switches could not be read; every client-registration mechanism reads as off", "error", err)
	}
	read = err == nil
	return mcpclient.Mechanisms{
		MetadataDocuments:   domain.Effective(domain.MCPCIMD, env.MetadataDocuments, offs, read),
		DynamicRegistration: domain.Effective(domain.MCPDCR, env.DynamicRegistration, offs, read),
	}, read
}

// RefuseClient counts one request refused at site because the
// registration mechanism of a client of kind is off at runtime -- turned
// off, or unreadable when read is false (MCPMechanisms' read). The caller
// calls it once per request it refuses for that reason, and only when the
// environment accepts kind: a mechanism the environment has off is
// configuration, not a runtime refusal. A kind no switch gates counts
// nothing.
func (r *Reader) RefuseClient(ctx context.Context, kind mcpclient.Kind, read bool, site domain.Site) {
	var s domain.Switch
	switch kind {
	case mcpclient.KindMetadataDocument:
		s = domain.MCPCIMD
	case mcpclient.KindDynamic:
		s = domain.MCPDCR
	default:
		return
	}
	var err error
	if !read {
		err = errMechanismsUnread
	}
	r.refuse(ctx, s, site, err, "client_kind", string(kind))
}

// errMechanismsUnread marks a RefuseClient whose mechanisms read failed:
// the failure itself was logged where it happened.
var errMechanismsUnread = errors.New("platformswitch: the runtime switches could not be read")

// GitHubOutbound returns boot, the environment's GitHub outbound
// configuration, while GitHub outbound is on, and nil -- the environment's
// own "off" -- when boot is nil (no read), when it is off at runtime, or
// when the runtime switches cannot be read. A bot-call site swaps its boot
// pointer for this, and so takes its existing nil branch.
func (r *Reader) GitHubOutbound(ctx context.Context, boot *platform.GitHubOutboundConfig, site domain.Site) *platform.GitHubOutboundConfig {
	if boot == nil || !r.On(ctx, domain.OutboundGitHub, true, site) {
		return nil
	}
	return boot
}

// SwitchOn is how a worker reads a switch once per tick: *Reader in
// production.
type SwitchOn interface {
	On(ctx context.Context, s domain.Switch, configured bool, site domain.Site, attrs ...any) bool
}

// GitHubOutboundSwitch is how a request-time bot-call site reads GitHub
// outbound: *Reader in production.
type GitHubOutboundSwitch interface {
	GitHubOutbound(ctx context.Context, boot *platform.GitHubOutboundConfig, site domain.Site) *platform.GitHubOutboundConfig
}

// GitHubOutbound returns boot as switches reads it now, for site: boot
// while GitHub outbound is on, nil while it is off at runtime or the
// switches cannot be read. A nil switches reads boot as configured, with
// no runtime switch (tests only: the composition root hands every site
// its Reader). A request-time bot-call site calls this once per request
// and takes its existing nil branch on nil (internal/ops'
// GitHubOutboundSites registers each one).
func GitHubOutbound(ctx context.Context, switches GitHubOutboundSwitch, boot *platform.GitHubOutboundConfig, site domain.Site) *platform.GitHubOutboundConfig {
	if switches == nil {
		return boot
	}
	return switches.GitHubOutbound(ctx, boot, site)
}

// Configured returns each switch's environment value from cfg: the value
// a runtime off narrows and a clear returns to.
func Configured(cfg *platform.Config) map[domain.Switch]bool {
	return map[domain.Switch]bool{
		domain.IngressSlack:   cfg.IngressEnabled[integrations.ProviderSlack],
		domain.IngressLinear:  cfg.IngressEnabled[integrations.ProviderLinear],
		domain.IngressGitHub:  cfg.IngressEnabled[integrations.ProviderGitHub],
		domain.OutboundGitHub: cfg.GitHubOutbound != nil,
		domain.MCP:            cfg.MCPEnabled,
		domain.MCPCIMD:        cfg.MCPCIMDEnabled,
		domain.MCPDCR:         cfg.MCPDCREnabled,
	}
}
