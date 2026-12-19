package reviewverdict

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"reflect"
	"sync"
	"testing"
	"time"

	"github.com/narvidev/narvi/internal/app/ports"
	"github.com/narvidev/narvi/internal/domain/reviewpost"
)

// fakeCodeHost serves a blob per path@ref, records each read, and fails
// the refs in fail.
type fakeCodeHost struct {
	mu    sync.Mutex
	blobs map[string]string
	fail  map[string]bool
	reads map[string]int
	token string
}

func (f *fakeCodeHost) GetFileContent(_ context.Context, spec ports.GetFileContentSpec) (string, string, bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	key := spec.Path + "@" + spec.Ref
	if f.reads == nil {
		f.reads = map[string]int{}
	}
	f.reads[key]++
	f.token = spec.Token
	if f.fail[spec.Ref] {
		return "", "", false, errors.New("the code host is down")
	}
	sha, ok := f.blobs[key]
	return "", sha, ok, nil
}

// TestReadCodeChanges pins the reads before the verdict's transaction
// (§22.1.2's amendment): only a finding the verdict stated fixed, in a
// status that can be confirmed, is read, at the verdict's head and at each
// baseline, each file at each head once, with the bot token; a baseline not
// recorded, a failed read, no head, no token or no reader reads unread
// without a read; each result carries the status and the baselines it was
// judged for.
func TestReadCodeChanges(t *testing.T) {
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	fixed := func(hashes ...string) []reviewpost.MatchedOutcome {
		out := make([]reviewpost.MatchedOutcome, len(hashes))
		for i, h := range hashes {
			out[i] = reviewpost.MatchedOutcome{IdentityHash: h, Outcome: reviewpost.OutcomeFixed}
		}
		return out
	}
	finding := func(hash, path string, status reviewpost.FindingStatus, lastSeen, rebutted string) reviewpost.StoredFinding {
		return reviewpost.StoredFinding{Finding: reviewpost.Finding{IdentityHash: hash, FilePath: path}, Status: status, LastSeenHeadSHA: lastSeen, RebuttedHeadSHA: rebutted}
	}
	stored := []reviewpost.StoredFinding{
		finding("changed", "a.go", reviewpost.FindingStatusOpen, "sha-1", ""),
		finding("same-file", "a.go", reviewpost.FindingStatusFixRecorded, "sha-1", ""),
		finding("unchanged", "b.go", reviewpost.FindingStatusOpen, "sha-1", ""),
		finding("rebutted", "c.go", reviewpost.FindingStatusRebutted, "sha-1", "sha-r"),
		finding("rebutted-no-head", "c.go", reviewpost.FindingStatusRebutted, "sha-1", ""),
		finding("no-last-seen", "d.go", reviewpost.FindingStatusOpen, "", ""),
		finding("pending", "e.go", reviewpost.FindingStatusFixPending, "sha-1", ""),
		finding("silent", "f.go", reviewpost.FindingStatusOpen, "sha-1", ""),
	}
	host := &fakeCodeHost{blobs: map[string]string{
		"a.go@sha-1": "a1", "a.go@sha-2": "a2",
		"b.go@sha-1": "b1", "b.go@sha-2": "b1",
		"c.go@sha-1": "c1", "c.go@sha-r": "cr", "c.go@sha-2": "c2",
	}}
	got := ReadCodeChanges(context.Background(), logger, host, time.Second, "acme", "app", "bot-token", "sha-2", stored,
		fixed("changed", "same-file", "unchanged", "rebutted", "rebutted-no-head", "no-last-seen", "pending"))
	want := map[string]CodeRead{
		"changed":          {Change: reviewpost.CodeChanged, Status: reviewpost.FindingStatusOpen, Baselines: []string{"sha-1"}},
		"same-file":        {Change: reviewpost.CodeChanged, Status: reviewpost.FindingStatusFixRecorded, Baselines: []string{"sha-1"}},
		"unchanged":        {Change: reviewpost.CodeUnchanged, Status: reviewpost.FindingStatusOpen, Baselines: []string{"sha-1"}},
		"rebutted":         {Change: reviewpost.CodeChanged, Status: reviewpost.FindingStatusRebutted, Baselines: []string{"sha-1", "sha-r"}},
		"rebutted-no-head": {Change: reviewpost.CodeChangeUnread, Status: reviewpost.FindingStatusRebutted, Baselines: []string{"sha-1", ""}},
		"no-last-seen":     {Change: reviewpost.CodeChangeUnread, Status: reviewpost.FindingStatusOpen, Baselines: []string{""}},
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("ReadCodeChanges =\n%+v\nwant\n%+v", got, want)
	}
	wantReads := map[string]int{"a.go@sha-1": 1, "a.go@sha-2": 1, "b.go@sha-1": 1, "b.go@sha-2": 1, "c.go@sha-1": 1, "c.go@sha-r": 1, "c.go@sha-2": 1}
	if !reflect.DeepEqual(host.reads, wantReads) || host.token != "bot-token" {
		t.Errorf("reads = %v with token %q, want %v with the bot token", host.reads, host.token, wantReads)
	}

	for _, tc := range []struct {
		name   string
		reader FileContentReader
		token  string
		head   string
	}{
		{"a failed read", &fakeCodeHost{blobs: host.blobs, fail: map[string]bool{"sha-2": true}}, "bot-token", "sha-2"},
		{"no head", &fakeCodeHost{blobs: host.blobs}, "bot-token", ""},
		{"no token", &fakeCodeHost{blobs: host.blobs}, "", "sha-2"},
		{"no reader", nil, "bot-token", "sha-2"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := ReadCodeChanges(context.Background(), logger, tc.reader, time.Second, "acme", "app", tc.token, tc.head, stored, fixed("changed"))
			if got["changed"].Change != reviewpost.CodeChangeUnread {
				t.Errorf("the change = %q, want unread", got["changed"].Change)
			}
		})
	}
	if got := ReadCodeChanges(context.Background(), logger, host, time.Second, "acme", "app", "bot-token", "sha-2", stored, nil); got != nil {
		t.Errorf("with no outcome stated, ReadCodeChanges = %v, want nil", got)
	}
}
