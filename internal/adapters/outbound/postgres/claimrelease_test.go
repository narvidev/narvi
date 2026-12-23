package postgres

import (
	"context"
	"testing"
	"time"

	"github.com/narvidev/narvi/internal/platform"
)

func TestClaimReleaseContext(t *testing.T) {
	t.Parallel()
	type key struct{}
	parent, cancel := context.WithCancel(context.WithValue(context.Background(), key{}, "kept"))
	cancel()

	before := time.Now()
	ctx, done := claimReleaseContext(parent)
	defer done()
	if err := ctx.Err(); err != nil {
		t.Errorf("the release's context is already done: %v", err)
	}
	if ctx.Value(key{}) != "kept" {
		t.Error("the request's values are lost")
	}
	limit := platform.DefaultTimeouts().WebhookClaimReleaseTimeout
	if deadline, ok := ctx.Deadline(); !ok || deadline.Before(before.Add(limit)) || deadline.After(time.Now().Add(limit)) {
		t.Errorf("deadline = %v (%v), want %v from now", deadline, ok, limit)
	}
}
