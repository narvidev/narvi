// Package runtimereferences is the report of every stored model and
// effort pi cannot run (technical plan §45.3, docs/DECISIONS.md): what the
// control plane's runtime-references subcommand prints before pi becomes
// the default runtime and before OpenCode is removed. Each reference a
// deployment stores (a pending turn, a session's build model, a workflow
// step, an automation) and each it configures (pi's default model, the
// deep review path) is checked through agentruntime.CheckModel against pi
// as the deployment offers it, read through modelcatalog.Resolver as the
// dispatch gate reads it: a model pi's catalogue does not list, a model
// added in Settings that is not active, or an effort the model does not
// serve, after translation, so an OpenCode name pi serves under another
// name passes. The credential a session resolves is not read: it is no
// stored reference, and the dispatch gate reads it at use. The report
// decides nothing; the gate and the entries refuse the same references,
// naming them, to whoever meets them.
package runtimereferences

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"strings"

	"github.com/narvidev/narvi/internal/app/modelcatalog"
	"github.com/narvidev/narvi/internal/domain/agentruntime"
	"github.com/narvidev/narvi/internal/domain/reviewtriage"
)

// The roles an Owner names.
const (
	// OwnerSessionCreator is the creator of the session a pending turn or
	// a build model belongs to.
	OwnerSessionCreator = "session creator"
	// OwnerAutomationOwner is the user an automation's runs act for.
	OwnerAutomationOwner = "automation owner"
	// OwnerMaintainers is who edits a workflow definition, which records
	// no creator.
	OwnerMaintainers = "maintainers"
	// OwnerBuiltIn is a built-in workflow definition, which nobody edits.
	OwnerBuiltIn = "built in"
	// OwnerOperator is whoever configures the deployment.
	OwnerOperator = "operator"
)

// ConfigurationTable is Reference.Table for a reference the deployment's
// configuration holds, whose ID is the environment variable's name.
const ConfigurationTable = "configuration"

// The environment variables a configured reference is read from.
const (
	PiDefaultModelVariable  = "NARVI_PI_DEFAULT_MODEL"
	ReviewModelDeepVariable = "NARVI_REVIEW_MODEL_DEEP"
)

// Owner is who a reference belongs to: Role, and the user when the row
// records one (UserID "" when it records none).
type Owner struct {
	Role   string `json:"role"`
	UserID string `json:"userId,omitempty"`
	Email  string `json:"email,omitempty"`
	Name   string `json:"name,omitempty"`
}

// Reference is one stored or configured model and effort a turn on pi
// would run on.
type Reference struct {
	// Table is where it is stored: a table's name, or ConfigurationTable.
	Table string
	// ID is the row's id, or the environment variable's name.
	ID string
	// About says in words what the reference is.
	About string
	Owner Owner
	// Model is the "provider/model" stored; nil (or "") when none is, so
	// the turn runs on pi's default model.
	Model *string
	// Effort is the effort stored; nil when none is, which is the model's
	// default level, always served.
	Effort *string
}

// Refused is a reference pi cannot run, and why.
type Refused struct {
	Table string `json:"table"`
	ID    string `json:"id"`
	About string `json:"about"`
	Owner Owner  `json:"owner"`
	// Model is the model checked: the stored one, or pi's default model
	// when none is stored.
	Model string `json:"model"`
	// StoredModel and Effort are as stored; null when none is.
	StoredModel *string `json:"storedModel"`
	Effort      *string `json:"effort"`
	// Reason is CheckModel's refusal, and Why says it in words.
	Reason agentruntime.ModelRefusalReason `json:"reason"`
	Why    string                          `json:"why"`
}

// Report is every reference checked against pi.
type Report struct {
	Runtime agentruntime.Name `json:"runtime"`
	// RuntimeVersion is the pi version this binary pins, at which a model
	// added in Settings is read active or not.
	RuntimeVersion string `json:"runtimeVersion"`
	// DefaultModel is pi's default model, "" when NARVI_PI_DEFAULT_MODEL
	// is unset.
	DefaultModel string `json:"defaultModel"`
	// Checked counts the references checked, and NotChecked those naming
	// no model while pi has no default model, which nothing can check.
	Checked    int `json:"checked"`
	NotChecked int `json:"notChecked"`
	// Refused is every checked reference pi cannot run, in the order read.
	Refused []Refused `json:"refused"`
}

// PiAsOffered is pi as offer offers it: its declaration and its default
// model; pi's declaration with no default model when offer does not offer
// pi (NARVI_PI_DEFAULT_MODEL unset), so the report still checks every
// reference that names a model.
func PiAsOffered(offer agentruntime.Offer) agentruntime.Offered {
	if offered, ok := offer.Lookup(agentruntime.Pi); ok {
		return offered
	}
	declared, _ := agentruntime.Declared(agentruntime.Pi)
	return agentruntime.Offered{Capabilities: declared}
}

// Configured is the references the configuration holds: pi's default
// model, when set, and the deep review path's model and effort, as
// reviewtriage.ModelAndEffort gives them (its model pi's default when
// NARVI_REVIEW_MODEL_DEEP is unset).
func Configured(piDefaultModel, reviewModelDeep string) []Reference {
	operator := Owner{Role: OwnerOperator}
	var refs []Reference
	if piDefaultModel != "" {
		model := piDefaultModel
		refs = append(refs, Reference{Table: ConfigurationTable, ID: PiDefaultModelVariable, About: "pi's default model", Owner: operator, Model: &model})
	}
	model, effort := reviewtriage.ModelAndEffort(reviewtriage.DepthDeep, reviewModelDeep)
	return append(refs, Reference{Table: ConfigurationTable, ID: ReviewModelDeepVariable, About: "a deep review's model and effort", Owner: operator, Model: model, Effort: effort})
}

// Check checks every reference in refs against pi: its model, or pi's
// default model when it stores none, read through resolver (a model added
// in Settings through added), and its effort, through
// agentruntime.CheckModel. A read that fails is returned, never taken as
// a verdict.
func Check(ctx context.Context, refs []Reference, pi agentruntime.Offered, resolver modelcatalog.Resolver, added modelcatalog.AddedReader) (Report, error) {
	report := Report{Runtime: agentruntime.Pi, RuntimeVersion: resolver.Pin, DefaultModel: pi.DefaultModel, Refused: []Refused{}}
	for _, ref := range refs {
		model := pi.DefaultModel
		if ref.Model != nil && *ref.Model != "" {
			model = *ref.Model
		}
		if model == "" {
			report.NotChecked++
			continue
		}
		facts, err := resolver.Facts(ctx, added, agentruntime.Pi, model)
		if err != nil {
			return Report{}, fmt.Errorf("runtimereferences: %s %s: %w", ref.Table, ref.ID, err)
		}
		facts.Effort = ref.Effort
		report.Checked++
		refusal, refused := agentruntime.CheckModel(pi.Capabilities, facts)
		if !refused {
			continue
		}
		report.Refused = append(report.Refused, Refused{
			Table: ref.Table, ID: ref.ID, About: ref.About, Owner: ref.Owner,
			Model: model, StoredModel: ref.Model, Effort: ref.Effort,
			Reason: refusal.Reason, Why: refusal.Why(agentruntime.Pi, pi.Capabilities),
		})
	}
	return report, nil
}

// WriteJSON writes r as one indented JSON document.
func (r Report) WriteJSON(w io.Writer) error {
	enc := json.NewEncoder(w)
	enc.SetIndent("", "  ")
	if err := enc.Encode(r); err != nil {
		return fmt.Errorf("runtimereferences: write the report: %w", err)
	}
	return nil
}

// WriteText writes r for a person: a summary line, then one line per
// refused reference naming where it is stored, its owner, its model and
// effort, and why pi cannot run it.
func (r Report) WriteText(w io.Writer) error {
	var b strings.Builder
	defaultModel := r.DefaultModel
	if defaultModel == "" {
		defaultModel = "none (" + PiDefaultModelVariable + " is unset)"
	}
	fmt.Fprintf(&b, "%s %s, default model %s: %d of %d references checked cannot run on %s", r.Runtime, r.RuntimeVersion, defaultModel, len(r.Refused), r.Checked, r.Runtime)
	if r.NotChecked > 0 {
		fmt.Fprintf(&b, "; %d name no model and were not checked, %s naming no default model", r.NotChecked, r.Runtime)
	}
	b.WriteString(".\n")
	for _, ref := range r.Refused {
		fmt.Fprintf(&b, "%s %s (%s), owner %s: model %s", ref.Table, ref.ID, ref.About, ref.Owner.text(), ref.Model)
		if ref.StoredModel == nil || *ref.StoredModel == "" {
			fmt.Fprintf(&b, " (%s's default)", r.Runtime)
		}
		if ref.Effort != nil {
			fmt.Fprintf(&b, " at effort %q", *ref.Effort)
		}
		fmt.Fprintf(&b, ": %s [%s]\n", ref.Why, ref.Reason)
	}
	if _, err := io.WriteString(w, b.String()); err != nil {
		return fmt.Errorf("runtimereferences: write the report: %w", err)
	}
	return nil
}

// text is o as the text report names it: its role, then the user, or
// that the row records none.
func (o Owner) text() string {
	switch {
	case o.UserID == "" && (o.Role == OwnerSessionCreator || o.Role == OwnerAutomationOwner):
		return o.Role + " (none recorded)"
	case o.UserID == "":
		return o.Role
	case o.Name != "" && o.Email != "":
		return o.Role + " " + o.Name + " <" + o.Email + ">"
	case o.Email != "":
		return o.Role + " <" + o.Email + ">"
	default:
		return o.Role + " " + o.UserID
	}
}
