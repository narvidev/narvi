package reviewverdict

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"reflect"
	"strings"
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
// baseline (every head where it was stated, the head where it was last
// raised, its rebuttal's head), each file at each head once, with the bot
// token; code back to that of any stated head reads unchanged; a baseline
// not recorded, more baselines than the bound, a failed read, no head, no
// token or no reader reads unread without a read; each result carries the
// status and the baselines it was judged for, sorted. A finding past the
// bound is logged.
func TestReadCodeChanges(t *testing.T) {
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	var logs bytes.Buffer
	logged := slog.New(slog.NewTextHandler(&logs, nil))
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
		finding("reverted", "g.go", reviewpost.FindingStatusOpen, "sha-1", ""),
		finding("changed-everywhere", "h.go", reviewpost.FindingStatusOpen, "sha-1", ""),
		finding("stated-too-often", "i.go", reviewpost.FindingStatusOpen, "sha-1", ""),
	}
	stated := map[string][]string{
		"changed":            {"sha-1"},
		"reverted":           {"sha-0", "sha-1"},
		"changed-everywhere": {"sha-0", "sha-1"},
		"stated-too-often":   {"s1", "s2", "s3", "s4", "s5", "s6", "s7", "s8"},
	}
	host := &fakeCodeHost{blobs: map[string]string{
		"a.go@sha-1": "a1", "a.go@sha-2": "a2",
		"b.go@sha-1": "b1", "b.go@sha-2": "b1",
		"c.go@sha-1": "c1", "c.go@sha-r": "cr", "c.go@sha-2": "c2",
		// A new commit at sha-2 brings back g.go as it was at sha-0.
		"g.go@sha-0": "g0", "g.go@sha-1": "g1", "g.go@sha-2": "g0",
		"h.go@sha-0": "h0", "h.go@sha-1": "h1", "h.go@sha-2": "h2",
	}}
	got := ReadCodeChanges(context.Background(), logged, host, time.Second, "acme", "app", "bot-token", "sha-2", stored, stated,
		fixed("changed", "same-file", "unchanged", "rebutted", "rebutted-no-head", "no-last-seen", "pending", "reverted", "changed-everywhere", "stated-too-often"))
	want := map[string]CodeRead{
		"changed":            {Change: reviewpost.CodeChanged, Status: reviewpost.FindingStatusOpen, Baselines: []string{"sha-1"}},
		"same-file":          {Change: reviewpost.CodeChanged, Status: reviewpost.FindingStatusFixRecorded, Baselines: []string{"sha-1"}},
		"unchanged":          {Change: reviewpost.CodeUnchanged, Status: reviewpost.FindingStatusOpen, Baselines: []string{"sha-1"}},
		"rebutted":           {Change: reviewpost.CodeChanged, Status: reviewpost.FindingStatusRebutted, Baselines: []string{"sha-1", "sha-r"}},
		"rebutted-no-head":   {Change: reviewpost.CodeChangeUnread, Status: reviewpost.FindingStatusRebutted, Baselines: []string{"", "sha-1"}},
		"no-last-seen":       {Change: reviewpost.CodeChangeUnread, Status: reviewpost.FindingStatusOpen, Baselines: []string{""}},
		"reverted":           {Change: reviewpost.CodeUnchanged, Status: reviewpost.FindingStatusOpen, Baselines: []string{"sha-0", "sha-1"}},
		"changed-everywhere": {Change: reviewpost.CodeChanged, Status: reviewpost.FindingStatusOpen, Baselines: []string{"sha-0", "sha-1"}},
		"stated-too-often":   {Change: reviewpost.CodeChangeUnread, Status: reviewpost.FindingStatusOpen, Baselines: []string{"s1", "s2", "s3", "s4", "s5", "s6", "s7", "s8", "sha-1"}},
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("ReadCodeChanges =\n%+v\nwant\n%+v", got, want)
	}
	if !strings.Contains(logs.String(), "stated at more heads than are compared") || !strings.Contains(logs.String(), "path=i.go heads=9 bound=8") {
		t.Errorf("the finding past the bound is not logged:\n%s", logs.String())
	}
	wantReads := map[string]int{"a.go@sha-1": 1, "a.go@sha-2": 1, "b.go@sha-1": 1, "b.go@sha-2": 1, "c.go@sha-1": 1, "c.go@sha-r": 1, "c.go@sha-2": 1,
		"g.go@sha-0": 1, "g.go@sha-1": 1, "g.go@sha-2": 1, "h.go@sha-0": 1, "h.go@sha-1": 1, "h.go@sha-2": 1}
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
			got := ReadCodeChanges(context.Background(), logger, tc.reader, time.Second, "acme", "app", tc.token, tc.head, stored, stated, fixed("changed"))
			if got["changed"].Change != reviewpost.CodeChangeUnread {
				t.Errorf("the change = %q, want unread", got["changed"].Change)
			}
		})
	}
	if got := ReadCodeChanges(context.Background(), logger, host, time.Second, "acme", "app", "bot-token", "sha-2", stored, stated, nil); got != nil {
		t.Errorf("with no outcome stated, ReadCodeChanges = %v, want nil", got)
	}
}

// TestReadCodeChanges_ReadBudget: one verdict post makes at most
// maxCodeReads code-host reads; a finding whose reads would pass the budget
// reads unread, which never confirms, and its file is not read.
func TestReadCodeChanges_ReadBudget(t *testing.T) {
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	host := &fakeCodeHost{blobs: map[string]string{}}
	var stored []reviewpost.StoredFinding
	var matched []reviewpost.MatchedOutcome
	// Two reads per finding (its head and where it was raised): the budget
	// holds maxCodeReads/2 of them, and one more is past it.
	for i := range maxCodeReads/2 + 1 {
		hash, path := fmt.Sprintf("f%03d", i), fmt.Sprintf("file%03d.go", i)
		stored = append(stored, reviewpost.StoredFinding{Finding: reviewpost.Finding{IdentityHash: hash, FilePath: path}, Status: reviewpost.FindingStatusOpen, LastSeenHeadSHA: "sha-1"})
		matched = append(matched, reviewpost.MatchedOutcome{IdentityHash: hash, Outcome: reviewpost.OutcomeFixed})
		host.blobs[path+"@sha-1"], host.blobs[path+"@sha-2"] = "old", "new"
	}
	got := ReadCodeChanges(context.Background(), logger, host, time.Second, "acme", "app", "bot-token", "sha-2", stored, nil, matched)
	last := stored[len(stored)-1]
	if got[last.IdentityHash].Change != reviewpost.CodeChangeUnread || host.reads[last.FilePath+"@sha-2"] != 0 {
		t.Errorf("the finding past the budget = %+v, read %d times; want unread, never read", got[last.IdentityHash], host.reads[last.FilePath+"@sha-2"])
	}
	if got[stored[0].IdentityHash].Change != reviewpost.CodeChanged || len(host.reads) != maxCodeReads {
		t.Errorf("the first finding = %+v after %d reads; want changed, %d reads", got[stored[0].IdentityHash], len(host.reads), maxCodeReads)
	}
}

// slowCodeHost holds every read until more than limit are in flight or
// hold has passed, and records the most in flight at once and whether each
// read's context carried a deadline no later than its start plus within.
type slowCodeHost struct {
	limit  int
	hold   time.Duration
	within time.Duration
	block  bool

	mu          sync.Mutex
	inFlight    int
	maxInFlight int
	unbounded   int
}

func (h *slowCodeHost) GetFileContent(ctx context.Context, spec ports.GetFileContentSpec) (string, string, bool, error) {
	start := time.Now()
	if deadline, ok := ctx.Deadline(); !ok || deadline.After(start.Add(h.within)) {
		h.mu.Lock()
		h.unbounded++
		h.mu.Unlock()
	}
	h.mu.Lock()
	h.inFlight++
	h.maxInFlight = max(h.maxInFlight, h.inFlight)
	h.mu.Unlock()
	defer func() {
		h.mu.Lock()
		h.inFlight--
		h.mu.Unlock()
	}()
	if h.block {
		<-ctx.Done()
		return "", "", false, ctx.Err()
	}
	timer := time.NewTimer(h.hold)
	defer timer.Stop()
	for {
		h.mu.Lock()
		over := h.inFlight > h.limit
		h.mu.Unlock()
		if over {
			return "", spec.Ref, true, nil
		}
		select {
		case <-timer.C:
			return "", spec.Ref, true, nil
		case <-ctx.Done():
			return "", "", false, ctx.Err()
		case <-time.After(time.Millisecond):
		}
	}
}

// TestReadCodeChanges_Bounds: the reads run at most codeReadConcurrency at
// once, each under its own deadline, and a read the code host never
// answers reads unread once its deadline passes, without holding the
// verdict any longer.
func TestReadCodeChanges_Bounds(t *testing.T) {
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	var stored []reviewpost.StoredFinding
	var matched []reviewpost.MatchedOutcome
	for i := range 2 * codeReadConcurrency {
		hash := fmt.Sprintf("f%d", i)
		stored = append(stored, reviewpost.StoredFinding{Finding: reviewpost.Finding{IdentityHash: hash, FilePath: hash + ".go"}, Status: reviewpost.FindingStatusOpen, LastSeenHeadSHA: "sha-1"})
		matched = append(matched, reviewpost.MatchedOutcome{IdentityHash: hash, Outcome: reviewpost.OutcomeFixed})
	}

	t.Run("at most codeReadConcurrency at once, each with its deadline", func(t *testing.T) {
		const timeout = 5 * time.Second
		host := &slowCodeHost{limit: codeReadConcurrency, hold: 20 * time.Millisecond, within: timeout}
		got := ReadCodeChanges(context.Background(), logger, host, timeout, "acme", "app", "bot-token", "sha-2", stored, nil, matched)
		if host.maxInFlight > codeReadConcurrency {
			t.Errorf("%d reads in flight at once, want at most %d", host.maxInFlight, codeReadConcurrency)
		}
		if host.unbounded != 0 {
			t.Errorf("%d reads ran without a deadline within %v", host.unbounded, timeout)
		}
		if got["f0"].Change != reviewpost.CodeChanged {
			t.Errorf("f0 = %+v, want changed", got["f0"])
		}
	})

	t.Run("a read never answered reads unread at its deadline", func(t *testing.T) {
		const timeout = 50 * time.Millisecond
		host := &slowCodeHost{limit: codeReadConcurrency, within: timeout, block: true}
		ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
		defer cancel()
		start := time.Now()
		got := ReadCodeChanges(ctx, logger, host, timeout, "acme", "app", "bot-token", "sha-2", stored[:1], nil, matched[:1])
		if elapsed := time.Since(start); elapsed > 10*time.Second {
			t.Errorf("the reads held the verdict %v, want about %v", elapsed, timeout)
		}
		if got["f0"].Change != reviewpost.CodeChangeUnread || host.unbounded != 0 {
			t.Errorf("f0 = %+v with %d reads unbounded; want unread, every read bounded", got["f0"], host.unbounded)
		}
	})
}
