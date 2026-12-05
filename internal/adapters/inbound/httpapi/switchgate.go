package httpapi

import (
	"context"
	"net/http"

	"github.com/narvidev/narvi/internal/domain/platformswitch"
)

// SwitchReader is how a route gate reads a platform switch (technical plan
// §40.2's amendment): *platformswitch.Reader (internal/app) in production,
// which reads the runtime offs on every call, with no cache, and reads a
// switch as off when they cannot be read.
type SwitchReader interface {
	On(ctx context.Context, s platformswitch.Switch, configured bool, site platformswitch.Site, attrs ...any) bool
}

// RequireSwitchOn returns chi middleware that answers with refuse whenever
// s is off at runtime -- turned off, implied off, or unreadable -- and
// passes the request on otherwise. It wraps an ingress route that is
// mounted only while the environment has s on, so configured is true by
// construction; a route the environment has off stays unmounted, as
// before.
//
// It runs before the handler, so before any signature check or body read:
// with refuse = http.NotFound the answer is byte for byte the one an
// unmounted route gives a POST, the environment's own off. One read of the
// runtime offs per request, before authentication -- a scan of a table of
// at most seven rows, beside the dedupe insert every webhook already makes.
func RequireSwitchOn(switches SwitchReader, s platformswitch.Switch, refuse http.HandlerFunc) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if !switches.On(r.Context(), s, true, platformswitch.SiteWebhook, "path", r.URL.Path) {
				refuse(w, r)
				return
			}
			next.ServeHTTP(w, r)
		})
	}
}
