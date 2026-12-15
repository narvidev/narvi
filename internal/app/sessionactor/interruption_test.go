package sessionactor

import (
	"encoding/json"
	"io"
	"log/slog"
	"strings"
	"testing"

	"github.com/narvidev/narvi/contracts/gen/go/sandboxws"
	"github.com/narvidev/narvi/internal/adapters/outbound/postgres/sqlcgen"
	"github.com/narvidev/narvi/internal/domain/continuity"
	"github.com/narvidev/narvi/internal/domain/turn"
	"github.com/narvidev/narvi/internal/platform"
)

func promptTextOf(t *testing.T, raw json.RawMessage) string {
	t.Helper()
	var got sandboxws.Prompt
	if err := json.Unmarshal(raw, &got); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	return got.Text
}

// TestBuildPromptPayload_InterruptedTurn_ContextThenPrompt: a turn its
// sandbox's stop interrupted (technical plan §35.4) is sent with the
// interrupted-turn context for its recorded reason ahead of its prompt --
// a reason this release does not know reading as sandbox_stopped -- and a
// recap built for the gen opens both: recap, context, prompt.
func TestBuildPromptPayload_InterruptedTurn_ContextThenPrompt(t *testing.T) {
	t.Parallel()
	request := "carry on with the migration"
	recap := continuity.LineHeader + "\n" + continuity.LineClosing
	str := func(s string) *string { return &s }
	tests := []struct {
		name   string
		reason *string
		recap  *string
		want   string
	}{
		{"sandbox_lifetime", str("sandbox_lifetime"), nil, turn.PromptWithInterruptionContext(request, turn.InterruptionReasonSandboxLifetime)},
		{"sandbox_stopped", str("sandbox_stopped"), nil, turn.PromptWithInterruptionContext(request, turn.InterruptionReasonSandboxStopped)},
		{"a reason this release does not know", str("sandbox_evicted"), nil, turn.PromptWithInterruptionContext(request, turn.InterruptionReasonSandboxStopped)},
		{"no reason recorded", nil, nil, turn.PromptWithInterruptionContext(request, turn.InterruptionReasonSandboxStopped)},
		{"with a recap for the gen", str("sandbox_lifetime"), &recap,
			recap + continuity.Separator + turn.PromptWithInterruptionContext(request, turn.InterruptionReasonSandboxLifetime)},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			target := sqlcgen.Turn{Prompt: &request, InterruptedGen: int32Ptr(2), InterruptionReason: tc.reason}
			if tc.recap != nil {
				target.ContinuityRecap, target.ContinuityRecapGen = tc.recap, int32Ptr(3)
			}
			raw, err := BuildPromptPayload("session-1", sqlcgen.Session{}, sqlcgen.Sandbox{Gen: 3}, target, "msg-1", false)
			if err != nil {
				t.Fatalf("BuildPromptPayload: %v", err)
			}
			if got := promptTextOf(t, raw); got != tc.want {
				t.Fatalf("Text = %q, want %q", got, tc.want)
			}
			if !strings.HasSuffix(promptTextOf(t, raw), turn.InterruptionContextSeparator+request) {
				t.Fatal("the prompt does not follow the context byte for byte")
			}
		})
	}
}

// TestBuildPromptPayload_UninterruptedTurn_ByteIdentical: a turn never
// interrupted is sent byte for byte as before -- its request alone --
// whatever a reason column holds without a gen.
func TestBuildPromptPayload_UninterruptedTurn_ByteIdentical(t *testing.T) {
	t.Parallel()
	request := "carry on with the migration"
	reason := "sandbox_lifetime"
	plain, err := BuildPromptPayload("session-1", sqlcgen.Session{}, sqlcgen.Sandbox{Gen: 3}, sqlcgen.Turn{Prompt: &request}, "msg-1", false)
	if err != nil {
		t.Fatal(err)
	}
	want, err := json.Marshal(sandboxws.Prompt{Type: "prompt", MessageId: "msg-1", SessionId: "session-1", Gen: 3, Text: request,
		ScmName: scmCommitName, ScmEmail: scmCommitEmail})
	if err != nil {
		t.Fatal(err)
	}
	if string(plain) != string(want) {
		t.Fatalf("payload\n%s\nwant\n%s", plain, want)
	}
	withReason, err := BuildPromptPayload("session-1", sqlcgen.Session{}, sqlcgen.Sandbox{Gen: 3}, sqlcgen.Turn{Prompt: &request, InterruptionReason: &reason}, "msg-1", false)
	if err != nil {
		t.Fatal(err)
	}
	if string(withReason) != string(plain) {
		t.Fatalf("a reason without a gen changed the payload:\n%s\n%s", withReason, plain)
	}
}

// TestResendPromptPayload_ContextDroppedOnlyWhenItWouldNotFit: the context
// is dropped exactly when the frame with it would exceed the gen's own
// prompt bound and the frame without it would not -- decided against that
// bound, never by length alone: the same prompt keeps its context on a gen
// that reads more, and a frame over the bound either way keeps it too, the
// context being no reason for the refusal that follows.
func TestResendPromptPayload_ContextDroppedOnlyWhenItWouldNotFit(t *testing.T) {
	t.Parallel()
	a := &Actor{logger: slog.New(slog.NewTextHandler(io.Discard, nil))}
	small := sqlcgen.Sandbox{Gen: 2}
	large := sqlcgen.Sandbox{Gen: 2, AgentMaxFrameBytes: int32Ptr(platform.DefaultFrameReadLimitBytes * 2), AgentMaxFrameBytesGen: int32Ptr(2)}
	smallBound := promptFrameBound(small)
	reason := string(turn.InterruptionReasonSandboxLifetime)
	interrupted := func(prompt string) sqlcgen.Turn {
		return sqlcgen.Turn{Prompt: &prompt, InterruptedGen: int32Ptr(1), InterruptionReason: &reason}
	}
	base, err := BuildPromptPayload(a.sessionID.String(), sqlcgen.Session{}, small, sqlcgen.Turn{Prompt: new(string)}, "msg-1", false)
	if err != nil {
		t.Fatal(err)
	}
	// fits is the longest prompt of 'a's whose frame, with no context,
	// is exactly the small gen's bound.
	fits := strings.Repeat("a", smallBound-len(base))
	withContext := turn.PromptWithInterruptionContext(fits, turn.InterruptionReasonSandboxLifetime)
	tests := []struct {
		name    string
		row     sqlcgen.Sandbox
		target  sqlcgen.Turn
		want    string
		maxSize int
	}{
		{"a small prompt keeps the context", small, interrupted("go on"), turn.PromptWithInterruptionContext("go on", turn.InterruptionReasonSandboxLifetime), smallBound},
		{"fits only without the context: dropped", small, interrupted(fits), fits, smallBound},
		{"the same prompt on a gen that reads more: kept", large, interrupted(fits), withContext, promptFrameBound(large)},
		{"over the bound either way: kept", small, interrupted(fits + "a"), turn.PromptWithInterruptionContext(fits+"a", turn.InterruptionReasonSandboxLifetime), -1},
		{"never interrupted: as it is", small, sqlcgen.Turn{Prompt: &fits}, fits, smallBound},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			raw, err := a.resendPromptPayload(sqlcgen.Session{}, tc.row, tc.target, "msg-1", false, declaredModels{})
			if err != nil {
				t.Fatal(err)
			}
			if got := promptTextOf(t, raw); got != tc.want {
				t.Fatalf("Text (%d bytes) = %.80q..., want %d bytes %.80q...", len(got), got, len(tc.want), tc.want)
			}
			if tc.maxSize > 0 && len(raw) > tc.maxSize {
				t.Fatalf("frame of %d bytes over the bound %d", len(raw), tc.maxSize)
			}
		})
	}
}
