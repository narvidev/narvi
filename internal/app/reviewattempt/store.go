package reviewattempt

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"sync"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/metric"

	"github.com/narvidev/narvi/contracts/gen/go/restdtos"
	"github.com/narvidev/narvi/internal/adapters/outbound/postgres"
	"github.com/narvidev/narvi/internal/adapters/outbound/postgres/sqlcgen"
	"github.com/narvidev/narvi/internal/app/credentialscope"
	appreviewtriage "github.com/narvidev/narvi/internal/app/reviewtriage"
	"github.com/narvidev/narvi/internal/domain/agentruntime"
	"github.com/narvidev/narvi/internal/domain/providercredential"
	"github.com/narvidev/narvi/internal/domain/review"
	"github.com/narvidev/narvi/internal/domain/reviewtriage"
	"github.com/narvidev/narvi/internal/platform"
)

// Slot stands for an attempt's prompt while the lane that creates its turn
// wraps it: a workflow step's template, the plan instruction. What the
// wrapping leaves around the slot is the turn's Envelope, so the prompt can
// be rendered from the bundle when the turn is sent, long after a template
// may have changed.
type Slot string

// NewSlot is a slot no wrapping's own text can hold.
func NewSlot() Slot { return Slot("narvi-review-attempt-" + uuid.NewString()) }

// Envelope splits wrapped, what the wrapping made of s, where s is.
func (s Slot) Envelope(wrapped string) Envelope { return strings.Split(wrapped, string(s)) }

// Envelope is a turn's text around its attempt's prompt, split where that
// prompt goes.
type Envelope []string

// Around is the turn's text with prompt in place: once for each time the
// wrapping named it, and never read again for another slot.
func (e Envelope) Around(prompt string) string { return strings.Join(e, prompt) }

// Refusal is why an attempt's turn has no bundle
// (review_attempt_bundles.refused). Such a review runs all the same, on the
// text its turn stores.
type Refusal string

const (
	// RefusedNoHead is a pull request that was not read: a bundle names the
	// commit it reviews.
	RefusedNoHead Refusal = "no_head"
	// RefusedConventions is conventions files that could not be read:
	// "none" and "not read" must not look alike to a reviewer.
	RefusedConventions Refusal = "conventions_unreadable"
	// RefusedModel is a review whose model nothing names: neither the turn
	// nor the deployment (NARVI_PI_DEFAULT_MODEL). OpenCode picks its own,
	// and the engine, which runs on pi, could not.
	RefusedModel Refusal = "model_unknown"
	// RefusedInvalid is a bundle verdictwire.ValidateBundle refuses.
	RefusedInvalid Refusal = "invalid"
)

// Store writes a's bundle beside turn, the one just created for it, in tx,
// that creation's own transaction, or why it has none. offer is what the
// deployment offers, session the turn's, and envelope the text the turn's
// prompt has around a's.
//
// The models are fixed here, the first place the turn's own model is known:
// a workflow step may name another than the depth's. The attempt is counted
// here, before tx commits: a creation rolled back after it counts too.
func (a Attempt) Store(ctx context.Context, tx pgx.Tx, offer agentruntime.Offer, session sqlcgen.Session, turn sqlcgen.Turn, envelope Envelope) error {
	logger := platform.Logger(ctx).With("repo_full_name", a.Request.RepoFullName, "pr_number", a.Request.PRNumber, "turn_id", turn.ID.String())
	row := sqlcgen.InsertReviewAttemptBundleParams{TurnID: turn.ID}
	if !a.Cuts.none() {
		row.Cuts = encode(logger, "what was cut", a.Cuts)
	}
	bundle, refused, err := a.encoded(ctx, logger, tx, offer, session, turn)
	if refused != "" {
		// err names a field and a bound, never a value (ErrBundleInvalid),
		// or is what the code host answered for the conventions.
		logger.Warn("reviewattempt: the review has no bundle, its turn runs on the text it stores", "reason", string(refused), "error", err)
		row.Refused = (*string)(&refused)
	} else {
		sum := digest(bundle)
		row.Envelope, row.Bundle, row.Sha256 = envelope, bundle, &sum
	}
	if err := postgres.NewReviewAttemptBundleStore(tx).Insert(ctx, row); err != nil {
		return fmt.Errorf("reviewattempt: store the attempt's bundle: %w", err)
	}
	if refused != "" {
		count(ctx, "refused", string(refused))
	} else {
		count(ctx, "stored", "none")
	}
	return nil
}

// encoded is a's bundle as stored, or why there is none.
func (a Attempt) encoded(ctx context.Context, logger *slog.Logger, tx pgx.Tx, offer agentruntime.Offer, session sqlcgen.Session, turn sqlcgen.Turn) ([]byte, Refusal, error) {
	if a.Context.HeadSHA == "" {
		return nil, RefusedNoHead, nil
	}
	if a.Request.ConventionsErr != nil {
		return nil, RefusedConventions, a.Request.ConventionsErr
	}
	models := Models{Effort: turn.Effort}
	if turn.ModelID != nil {
		models.Primary = *turn.ModelID
	}
	if models.Primary = offer.EffectiveModel(agentruntime.Pi, models.Primary); models.Primary == "" {
		return nil, RefusedModel, nil
	}
	models.CounterReviewer = a.counterReviewer(ctx, logger, tx, offer, session, models.Primary)
	b, err := a.Bundle(models, a.Request.Conventions)
	if err != nil {
		return nil, RefusedInvalid, err
	}
	raw, err := json.Marshal(b)
	if err != nil {
		return nil, RefusedInvalid, err
	}
	return raw, "", nil
}

// counterReviewer is the model a deep review's counter-review runs on, among
// those pi runs with the credentials session resolves: one of another family
// than the model that wrote the pull request, or primary when there is none.
// It is nil on the light path, when no known model wrote the pull request,
// and, logged, when the credentials cannot be read: the counter-review then
// runs on primary too, and nothing is said of its family.
func (a Attempt) counterReviewer(ctx context.Context, logger *slog.Logger, tx pgx.Tx, offer agentruntime.Offer, session sqlcgen.Session, primary string) *CounterReviewer {
	if a.Depth != string(reviewtriage.DepthDeep) || a.AuthoringModel == "" {
		return nil
	}
	resolved, err := a.credentials(ctx, tx, session)
	if err != nil {
		logger.Warn("reviewattempt: the session's credentials could not be read, the bundle names no counter-reviewer", "error", err)
		return nil
	}
	have, _ := agentruntime.Declared(agentruntime.Pi)
	if offered, ok := offer.Lookup(agentruntime.Pi); ok {
		have = offered.Capabilities
	}
	model, pin := appreviewtriage.ResolveCounterReviewerModel(a.AuthoringModel,
		appreviewtriage.NewCounterCandidates(appreviewtriage.RuntimeCatalogue(agentruntime.Pi), have, resolved))
	switch pin {
	case review.CounterReviewPinOpposed:
		return &CounterReviewer{Model: model, Pin: pin}
	case review.CounterReviewPinSameFamily:
		return &CounterReviewer{Model: primary, Pin: pin}
	default:
		return nil
	}
}

// credentials is, for each provider, the kind of the credential session
// resolves to, read in a savepoint so that a failure costs this read alone.
func (a Attempt) credentials(ctx context.Context, tx pgx.Tx, session sqlcgen.Session) (map[providercredential.Provider]providercredential.Kind, error) {
	sp, err := tx.Begin(ctx)
	if err != nil {
		return nil, err
	}
	defer func() { _ = sp.Rollback(ctx) }()
	scope, err := credentialscope.Load(ctx, claim{postgres.NewGitHubPRSessionStore(sp), a.Request}, session)
	if err != nil {
		return nil, err
	}
	resolved, _, err := scope.Providers(ctx, postgres.NewProviderCredentialStore(sp))
	if err != nil {
		return nil, err
	}
	return resolved, sp.Commit(ctx)
}

// claim reads the pull request's claim by the pull request, not by its
// session: the first turn of a session is created before the claim names
// it, and the session would then resolve its requester's personal link,
// which a review never uses (credentialscope.Load).
type claim struct {
	claims  *postgres.GitHubPRSessionStore
	request Request
}

func (c claim) GetBySessionID(ctx context.Context, _ pgtype.UUID) (sqlcgen.GithubPrSession, error) {
	return c.claims.GetByRepoAndPRNumber(ctx, c.request.RepoFullName, c.request.PRNumber)
}

// ErrStoredBundle is a stored bundle that cannot be used: altered, or not
// what this release decodes. Its message carries no value of the bundle.
var ErrStoredBundle = errors.New("reviewattempt: unusable stored bundle")

// StoredText is the text of the turn row belongs to: the prompt its bundle
// renders to, in its envelope.
func StoredText(row sqlcgen.ReviewAttemptBundle) (string, error) {
	if row.Sha256 == nil || digest(row.Bundle) != *row.Sha256 {
		return "", fmt.Errorf("%w: not the bytes that were stored", ErrStoredBundle)
	}
	var b restdtos.ReviewEngineBundle
	if err := json.Unmarshal(row.Bundle, &b); err != nil {
		// The decoder's error can quote a value.
		return "", fmt.Errorf("%w: the contract's decoder refuses it", ErrStoredBundle)
	}
	return Envelope(row.Envelope).Around(RenderBundle(b)), nil
}

// Text is the text turn is sent, read in the transaction that sends it, and
// whether its bundle rendered it: what that bundle renders to, or what the
// turn stores when it has none -- it is no review attempt, an earlier binary
// created it, or its bundle was refused. A stored bundle that cannot be used
// counts, is logged, and the stored text is sent too.
func Text(ctx context.Context, tx pgx.Tx, turn sqlcgen.Turn) (text *string, rendered bool, err error) {
	if !turn.IsReviewAttempt {
		return turn.Prompt, false, nil
	}
	row, err := postgres.NewReviewAttemptBundleStore(tx).Get(ctx, turn.ID)
	if errors.Is(err, pgx.ErrNoRows) || (err == nil && row.Refused != nil) {
		return turn.Prompt, false, nil
	}
	if err != nil {
		return nil, false, fmt.Errorf("reviewattempt: read the attempt's bundle: %w", err)
	}
	prompt, err := StoredText(row)
	if err != nil {
		platform.Logger(ctx).Error("reviewattempt: a review's stored bundle cannot be used, the turn is sent the text it stores", "turn_id", turn.ID.String(), "error", err)
		count(ctx, "unusable", "none")
		return turn.Prompt, false, nil
	}
	return &prompt, true, nil
}

// digest is raw's sha256, in hexadecimal.
func digest(raw []byte) string {
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:])
}

var bundles = sync.OnceValue(func() metric.Int64Counter {
	c, err := otel.Meter("narvi/reviewattempt").Int64Counter("review_bundle_total",
		metric.WithDescription("Review attempts created, by outcome: stored with the review engine's bundle, or refused one, with the reason (no_head, conventions_unreadable, model_unknown, invalid); and unusable, a stored bundle that could not be read back when its turn was sent."),
		metric.WithUnit("{attempt}"))
	if err != nil {
		return nil
	}
	return c
})

func count(ctx context.Context, outcome, reason string) {
	if c := bundles(); c != nil {
		c.Add(ctx, 1, metric.WithAttributes(attribute.String("outcome", outcome), attribute.String("reason", reason)))
	}
}
