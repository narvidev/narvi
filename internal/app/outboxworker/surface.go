// This file (surface.go) names, for every ports.NotificationKind, the
// platform switch whose runtime off holds its delivery (technical plan
// §40.2's amendment), or none.
//
// A delivery reaches a surface's outbound API, and a surface's outbound
// can be turned off at runtime: GitHub's through GitHub outbound, Slack's
// and Linear's through their ingress, since their outbound rides on it
// (their notifiers are registered only under ingress). While its surface's
// switch is off -- turned off, implied off, or unreadable -- a row is held
// as the freeze holds its kinds: in a lane of its own (lanes), out of the
// lag gauge, its attempt given back, due again AutonomyFreezeRecheckInterval
// later, never dead-lettered (Builder.attempt). A surface the environment
// has off has no notifier, and its rows dead-letter as before: a runtime
// off holds, the environment's off does not.
//
// The table is exhaustive by the same discipline as freeze.go's: NewBuilder
// refuses a registered kind with no entry here, and
// classificationsource_test.go checks the table against every kind
// ports/notifier.go declares, so a new kind must name its surface, or none,
// before it can ship.

package outboxworker

import (
	"fmt"
	"slices"

	"github.com/narvidev/narvi/internal/app/ports"
	"github.com/narvidev/narvi/internal/domain/platformswitch"
)

// surfaceNone marks a kind no platform switch gates.
const surfaceNone platformswitch.Switch = ""

// notificationKindSurface names the switch of all 23 ports.NotificationKind
// constants:
//   - the six Slack kinds, Slack ingress;
//   - the five Linear kinds, Linear ingress;
//   - the ten GitHub kinds (controlplane's githubOutboundKinds), GitHub
//     outbound, and RWX preview dispatch with them, since platform.Load
//     refuses RWX previews without GitHub outbound;
//   - blob_delete, none: it is object-storage hygiene, which no platform
//     switch gates.
var notificationKindSurface = map[ports.NotificationKind]platformswitch.Switch{
	ports.NotificationKindSlack:                 platformswitch.IngressSlack,
	ports.NotificationKindSlackPlanApproval:     platformswitch.IngressSlack,
	ports.NotificationKindSlackPlanDecided:      platformswitch.IngressSlack,
	ports.NotificationKindSlackWorkflowDecision: platformswitch.IngressSlack,
	ports.NotificationKindSlackSessionGuard:     platformswitch.IngressSlack,
	ports.NotificationKindSlackDigest:           platformswitch.IngressSlack,

	ports.NotificationKindLinear:                 platformswitch.IngressLinear,
	ports.NotificationKindLinearProgress:         platformswitch.IngressLinear,
	ports.NotificationKindLinearWorkflowDecision: platformswitch.IngressLinear,
	ports.NotificationKindLinearSessionGuard:     platformswitch.IngressLinear,
	ports.NotificationKindLinearDigest:           platformswitch.IngressLinear,

	ports.NotificationKindGitHub:                   platformswitch.OutboundGitHub,
	ports.NotificationKindGitHubWorkflowDecision:   platformswitch.OutboundGitHub,
	ports.NotificationKindGitHubSessionGuard:       platformswitch.OutboundGitHub,
	ports.NotificationKindGitHubVerdict:            platformswitch.OutboundGitHub,
	ports.NotificationKindHandoffSentinel:          platformswitch.OutboundGitHub,
	ports.NotificationKindReleaseManifest:          platformswitch.OutboundGitHub,
	ports.NotificationKindGitHubReviewCheck:        platformswitch.OutboundGitHub,
	ports.NotificationKindSentinelAutoFix:          platformswitch.OutboundGitHub,
	ports.NotificationKindGitHubDescriptionAutofix: platformswitch.OutboundGitHub,
	ports.NotificationKindGitHubPreviewLink:        platformswitch.OutboundGitHub,
	ports.NotificationKindRWXPreviewDispatch:       platformswitch.OutboundGitHub,

	ports.NotificationKindBlobDelete: surfaceNone,
}

// SurfaceOf returns the platform switch whose runtime off holds kind's
// delivery, and false for a kind no switch gates or one the table does not
// carry -- for the composition root's tests, which check the table against
// the kinds each surface registers.
func SurfaceOf(kind ports.NotificationKind) (platformswitch.Switch, bool) {
	s := notificationKindSurface[kind]
	return s, s != surfaceNone
}

// classifySurface refuses a notifiers map carrying a kind the table above
// does not name a surface for, naming every one -- the same seam, and the
// same reason, as classifyFreeze.
func classifySurface(notifiers map[ports.NotificationKind]ports.Notifier) error {
	var missing []ports.NotificationKind
	for kind := range notifiers {
		if _, ok := notificationKindSurface[kind]; !ok {
			missing = append(missing, kind)
		}
	}
	if len(missing) == 0 {
		return nil
	}
	slices.Sort(missing)
	return fmt.Errorf("outboxworker: refusing to start: %d notification kind(s) name no platform switch surface: %v", len(missing), missing)
}

// tickLanes is one tick's partition of the kinds it claims (D5 of the
// platform switches): the rows a platform switch holds, then the rows the
// autonomy freeze holds, then the rows that deliver. A kind sits in at most
// one lane, and the switch beats the freeze.
type tickLanes struct {
	// switchHeld is every registered kind whose surface's switch is off --
	// turned off, implied off, or unreadable.
	switchHeld []string
	// freezeHeld is every kind the freeze holds (FreezeHolds), while it
	// holds, but for switchHeld's.
	freezeHeld []string
	// delivering is every declared kind in neither held lane.
	delivering []string
}

// single reports whether nothing is held this tick, so the tick claims one
// batch of every kind, the path a tick takes with no switch off and no
// freeze.
func (l tickLanes) single() bool {
	return len(l.switchHeld) == 0 && len(l.freezeHeld) == 0
}

// held returns the set of kinds either held lane names: the rows
// outbox_lag_seconds leaves out.
func (l tickLanes) held() map[string]bool {
	out := make(map[string]bool, len(l.switchHeld)+len(l.freezeHeld))
	for _, k := range l.switchHeld {
		out[k] = true
	}
	for _, k := range l.freezeHeld {
		out[k] = true
	}
	return out
}

// lanes partitions one tick's kinds. registered is every kind with a
// notifier: a kind with none is the environment's off, never held, and
// dead-letters as before. holdFreeze is whether the freeze holds this tick
// (frozen, or unreadable); offs and offsRead are the runtime switches as
// the tick read them, and a read that failed holds every registered kind
// with a surface. A registered kind's surface is configured by
// construction: its notifier is registered only under its surface's
// environment value. Every lane is sorted, so each is an equality list the
// outbox's (kind, next_attempt_at) index can seek on. Pure: whether each
// held row is held is decided again at its own attempt.
func lanes(registered map[ports.NotificationKind]ports.Notifier, holdFreeze bool, offs platformswitch.Offs, offsRead bool) tickLanes {
	var l tickLanes
	switchHeld := make(map[string]bool)
	for kind := range registered {
		s, gated := SurfaceOf(kind)
		if gated && !platformswitch.Effective(s, true, offs, offsRead) {
			switchHeld[string(kind)] = true
			l.switchHeld = append(l.switchHeld, string(kind))
		}
	}
	slices.Sort(l.switchHeld)
	freezeHeld := make(map[string]bool)
	if holdFreeze {
		for _, kind := range heldKinds() {
			if !switchHeld[kind] {
				freezeHeld[kind] = true
				l.freezeHeld = append(l.freezeHeld, kind)
			}
		}
	}
	for kind := range notificationKindFreeze {
		if !switchHeld[string(kind)] && !freezeHeld[string(kind)] {
			l.delivering = append(l.delivering, string(kind))
		}
	}
	slices.Sort(l.delivering)
	return l
}
