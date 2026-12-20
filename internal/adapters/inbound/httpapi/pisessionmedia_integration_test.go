//go:build integration

package httpapi_test

import (
	"context"
	"fmt"
	"net/http"
	"testing"

	"github.com/jackc/pgx/v5/pgtype"
)

// asPiSession records sessionID as a session that runs on pi, as a
// session created naming pi is recorded (technical plan §45.3).
func asPiSession(ctx context.Context, t *testing.T, r testRig, sessionID pgtype.UUID) {
	t.Helper()
	if _, err := r.pool.Exec(ctx, `UPDATE sessions SET agent_runtime = 'pi' WHERE id = $1`, sessionID); err != nil {
		t.Fatalf("record the session's runtime as pi: %v", err)
	}
}

// TestPiSession_ForgedOrForeignMediaKeyRefused: a runtime bump must not
// route around server-side key construction and bounded reads, one of the
// criteria it must keep, asserted on pi: on sessions that run on pi, an
// upload id no session minted, or another session's ready upload, is
// refused on every route that takes one -- the sandbox's content and
// confirm routes answer 404, and a turn naming either as an attachment is
// refused 400 and created nowhere -- while the session's own upload is
// served.
func TestPiSession_ForgedOrForeignMediaKeyRefused(t *testing.T) {
	rig := newTestRig(t)
	ctx := context.Background()

	ownerA, _ := rig.createAuthenticatedUser(ctx, t)
	sessionA := createSessionForUser(ctx, t, rig, ownerA.ID, nil)
	asPiSession(ctx, t, rig, sessionA.ID)
	createSandboxWithToken(ctx, t, rig, sessionA.ID, "sandbox-bearer-token-a")
	ownerB, tokenB := rig.createAuthenticatedUser(ctx, t)
	sessionB := createSessionForUser(ctx, t, rig, ownerB.ID, nil)
	asPiSession(ctx, t, rig, sessionB.ID)
	createSandboxWithToken(ctx, t, rig, sessionB.ID, "sandbox-bearer-token-b")

	// Session A's own ready upload, minted and confirmed by its sandbox.
	content := []byte("session A's own file")
	mintBody := []byte(fmt.Sprintf(`{"filename":"a.txt","contentType":"text/plain","sizeBytes":%d}`, len(content)))
	var mint sandboxMintResponse
	if status := postSandboxUpload(t, rig, "/sessions/"+sessionA.ID.String()+"/uploads", "sandbox-bearer-token-a", "1", mintBody, &mint); status != http.StatusCreated {
		t.Fatalf("mint status = %d, want %d", status, http.StatusCreated)
	}
	putBytes(t, mint.PutURL, mint.Headers, content)
	var confirm sandboxConfirmResponse
	if status := postSandboxUpload(t, rig, "/sessions/"+sessionA.ID.String()+"/uploads/"+mint.UploadID+"/complete", "sandbox-bearer-token-a", "1", nil, &confirm); status != http.StatusOK || confirm.Status != "ready" {
		t.Fatalf("confirm = (status %d, body %+v), want 200/ready", status, confirm)
	}
	if status, _ := getSandboxUploadRedirect(t, rig, "/sessions/"+sessionA.ID.String()+"/uploads/"+mint.UploadID+"/content", "sandbox-bearer-token-a", "1"); status != http.StatusFound && status != http.StatusSeeOther && status != http.StatusTemporaryRedirect {
		t.Fatalf("session A's own content status = %d, want a redirect to its object", status)
	}

	const forged = "7d3f0c1e-2a4b-4c5d-8e6f-9a0b1c2d3e4f"
	sandboxRoutes := []struct {
		name, route, uploadID string
	}{
		{"content, a forged upload id", "content", forged},
		{"content, another session's upload", "content", mint.UploadID},
		{"confirm, a forged upload id", "complete", forged},
		{"confirm, another session's upload", "complete", mint.UploadID},
	}
	for _, tc := range sandboxRoutes {
		t.Run("sandbox "+tc.name, func(t *testing.T) {
			path := "/sessions/" + sessionB.ID.String() + "/uploads/" + tc.uploadID + "/" + tc.route
			var status int
			if tc.route == "content" {
				status, _ = getSandboxUploadRedirect(t, rig, path, "sandbox-bearer-token-b", "1")
			} else {
				status = postSandboxUpload(t, rig, path, "sandbox-bearer-token-b", "1", nil, nil)
			}
			if status != http.StatusNotFound {
				t.Errorf("status = %d, want %d: session B reads only what it minted", status, http.StatusNotFound)
			}
		})
	}

	attachments := []struct {
		name, uploadID string
	}{
		{"a forged upload id", forged},
		{"another session's upload", mint.UploadID},
	}
	for _, tc := range attachments {
		t.Run("turn attachment, "+tc.name, func(t *testing.T) {
			body := []byte(fmt.Sprintf(`{"prompt":"use it","modelId":null,"effort":null,"planMode":false,"attachmentIds":[%q]}`, tc.uploadID))
			var errBody map[string]any
			if status := rig.doJSON(t, http.MethodPost, "/api/sessions/"+sessionB.ID.String()+"/turns", body, &errBody, tokenB); status != http.StatusBadRequest {
				t.Fatalf("create turn status = %d (%+v), want %d", status, errBody, http.StatusBadRequest)
			}
			turns, err := rig.turns.ListForSession(ctx, sessionB.ID)
			if err != nil {
				t.Fatal(err)
			}
			if len(turns) != 0 {
				t.Errorf("session B holds %d turns after the refusal, want none", len(turns))
			}
		})
	}
}
