// This file (channel.go) names, for every ports.NotificationKind, the
// channel its delivery goes out on: the attribute outbox_lag_seconds,
// outbox_due_backlog_count and outbox_dead_letter_total carry (technical
// plan §51.4), so an alert on one says which remote end is failing.
//
// It is not surface.go's table: a platform switch holds the preview's build
// dispatch with GitHub's kinds, and the object storage has no switch, but
// each fails on its own. classificationsource_test.go checks the table
// against every kind ports/notifier.go declares.

package outboxworker

import (
	"time"

	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/metric"

	"github.com/narvidev/narvi/internal/adapters/outbound/postgres/sqlcgen"
	"github.com/narvidev/narvi/internal/app/ports"
)

// The channel attribute's values.
const (
	channelSlack   = "slack"
	channelLinear  = "linear"
	channelGitHub  = "github"
	channelRWX     = "rwx"
	channelStorage = "storage"
	// channelUnknown is a row whose kind this release does not declare,
	// written by a newer one.
	channelUnknown = "unknown"
)

// outboxChannels is every channel, each recorded on both gauges at every
// tick: a gauge keeps its last value, so a channel left out once its rows
// are delivered would read stuck forever.
var outboxChannels = []string{channelSlack, channelLinear, channelGitHub, channelRWX, channelStorage, channelUnknown}

// notificationKindChannel is the channel of every declared kind.
var notificationKindChannel = map[ports.NotificationKind]string{
	ports.NotificationKindSlack:                 channelSlack,
	ports.NotificationKindSlackPlanApproval:     channelSlack,
	ports.NotificationKindSlackPlanDecided:      channelSlack,
	ports.NotificationKindSlackWorkflowDecision: channelSlack,
	ports.NotificationKindSlackSessionGuard:     channelSlack,
	ports.NotificationKindSlackDigest:           channelSlack,

	ports.NotificationKindLinear:                 channelLinear,
	ports.NotificationKindLinearProgress:         channelLinear,
	ports.NotificationKindLinearWorkflowDecision: channelLinear,
	ports.NotificationKindLinearSessionGuard:     channelLinear,
	ports.NotificationKindLinearDigest:           channelLinear,

	ports.NotificationKindGitHub:                   channelGitHub,
	ports.NotificationKindGitHubWorkflowDecision:   channelGitHub,
	ports.NotificationKindGitHubSessionGuard:       channelGitHub,
	ports.NotificationKindGitHubVerdict:            channelGitHub,
	ports.NotificationKindHandoffSentinel:          channelGitHub,
	ports.NotificationKindReleaseManifest:          channelGitHub,
	ports.NotificationKindGitHubReviewCheck:        channelGitHub,
	ports.NotificationKindSentinelAutoFix:          channelGitHub,
	ports.NotificationKindGitHubDescriptionAutofix: channelGitHub,
	ports.NotificationKindGitHubPreviewLink:        channelGitHub,

	ports.NotificationKindRWXPreviewDispatch: channelRWX,
	ports.NotificationKindBlobDelete:         channelStorage,
}

// channelOf is the channel of a row of kind.
func channelOf(kind string) string {
	if channel, ok := notificationKindChannel[ports.NotificationKind(kind)]; ok {
		return channel
	}
	return channelUnknown
}

// channelAttr is channel as the three instruments carry it.
func channelAttr(channel string) metric.MeasurementOption {
	return metric.WithAttributes(attribute.String("channel", channel))
}

// lagByChannel is lagSeconds for each channel, zero for one with nothing
// due.
func lagByChannel(claimed []sqlcgen.Outbox, held map[string]bool, now time.Time) map[string]int64 {
	rows := map[string][]sqlcgen.Outbox{}
	for _, row := range claimed {
		channel := channelOf(row.Kind)
		rows[channel] = append(rows[channel], row)
	}
	lag := make(map[string]int64, len(outboxChannels))
	for _, channel := range outboxChannels {
		lag[channel] = lagSeconds(rows[channel], held, now)
	}
	return lag
}

// backlogByChannel sums byKind, the pending rows of each kind, for each
// channel, zero for one with none.
func backlogByChannel(byKind map[string]int64) map[string]int64 {
	backlog := make(map[string]int64, len(outboxChannels))
	for _, channel := range outboxChannels {
		backlog[channel] = 0
	}
	for kind, pending := range byKind {
		backlog[channelOf(kind)] += pending
	}
	return backlog
}
