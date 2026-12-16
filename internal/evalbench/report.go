package evalbench

import (
	"fmt"
	"sort"
	"strings"

	"github.com/narvidev/narvi/internal/domain/evallive"
	"github.com/narvidev/narvi/internal/domain/evalscore"
)

// Markdown renders the result as one Markdown report. The output depends
// only on the result, so the same files render the same report.
func (r Result) Markdown() string {
	var b strings.Builder
	s := r.Summary

	switch {
	case r.Executed && r.SetDir != "":
		b.WriteString("# Review bench: live run\n\n")
		fmt.Fprintf(&b, "Each case ran live, one at a time in case-id order, under a spend ceiling. The set the run wrote, `%s`, is replayed below through the verdict endpoint's own parsing path.\n\n", r.SetDir)
	case r.Executed:
		b.WriteString("# Review bench: live run\n\n")
		b.WriteString("Each case ran live, one at a time in case-id order, under a spend ceiling. No workflow run was named, so no set was written: a local run produces nothing a person could commit as live. Its outputs are replayed below through the verdict endpoint's own parsing path.\n\n")
	default:
		b.WriteString("# Review bench: recorded run\n\n")
		fmt.Fprintf(&b, "Recorded set `%s` (source: %s), replayed through the verdict endpoint's own parsing path. No model was called.\n\n", r.SetDir, r.SetSource)
	}
	if r.Live != nil {
		writeLiveSection(&b, *r.Live, r.Executed, r.LiveNotes)
	}

	b.WriteString("## Stamp\n\n")
	b.WriteString("| Field | Recorded set | Current |\n|---|---|---|\n")
	for _, f := range stampFields(r.SetStamp, r.CurrentStamp) {
		fmt.Fprintf(&b, "| %s | %s | %s |\n", f.name, cell(f.set), cell(f.cur))
	}
	b.WriteString("\n")
	if len(r.NotMeasured) > 0 {
		fmt.Fprintf(&b, "**Quality not measured.** %s, so every case it ran reads \"not measured\": this run proves the harness, not the review. Only a live run under the current stamp measures it.\n\n", sentence(r.NotMeasured))
	} else {
		b.WriteString("The recorded set comes from a live run and its stamp matches the current values: the numbers below measure this code, except for any case that changed since the run.\n\n")
	}

	b.WriteString("## Population\n\n")
	b.WriteString("| | Cases |\n|---|---|\n")
	fmt.Fprintf(&b, "| In the bench | %d (%d review, %d clean), %d defects |\n", s.Cases, s.ReviewCases, s.CleanCases, s.Defects)
	fmt.Fprintf(&b, "| Measured | %d |\n", s.Measured)
	fmt.Fprintf(&b, "| Measured, payload accepted | %d |\n", s.Accepted)
	fmt.Fprintf(&b, "| Measured, payload refused | %d |\n", s.Refused)
	fmt.Fprintf(&b, "| Measured, no verdict posted | %d |\n", s.NoVerdict)
	fmt.Fprintf(&b, "| Not measured, stamp differs | %d |\n", s.StampDiffers)
	fmt.Fprintf(&b, "| Not measured, case changed since the run | %d |\n", s.CaseChanged)
	fmt.Fprintf(&b, "| Not measured, triage now gives another depth | %d |\n", s.DepthChanged)
	fmt.Fprintf(&b, "| Not measured, not run | %d |\n", s.NotRun)
	b.WriteString("\n")
	accepted, refused, none := 0, 0, 0
	for _, rp := range r.Replays {
		switch rp.Payload {
		case PayloadAccepted:
			accepted++
		case PayloadRefused:
			refused++
		case PayloadNone:
			none++
		}
	}
	fmt.Fprintf(&b, "Payloads read by the parsing path, whatever the stamp: %d accepted, %d refused, %d with no verdict.\n\n", accepted, refused, none)

	b.WriteString("## Quality\n\n")
	fmt.Fprintf(&b, "- Recall, defects found over defects in the measured review cases: %s.\n", s.Recall.String("defects"))
	fmt.Fprintf(&b, "- Precision, findings the matching kept (one per defect found, duplicates left out) over findings in the measured review and clean cases: %s.\n", s.Precision.String("findings"))
	fmt.Fprintf(&b, "- Clean cases passed, a payload accepted with no finding (a refusal or no verdict fails), over the measured clean cases: %s.\n\n", s.CleanPass.String("clean cases"))

	b.WriteString("## Cases\n\n")
	b.WriteString("| Case | Kind | Defects | Payload | Outcome | Defects found | Findings matching |\n|---|---|---|---|---|---|---|\n")
	replays := make(map[string]CaseReplay, len(r.Replays))
	for _, rp := range r.Replays {
		replays[rp.CaseID] = rp
	}
	kinds := make(map[string]string, len(r.Cases))
	for _, c := range r.Cases {
		kinds[c.ID] = c.Kind
	}
	for _, cs := range s.PerCase {
		payload := "not run"
		if rp, ok := replays[cs.CaseID]; ok {
			payload = rp.Payload
		}
		found, matching := "—", "—"
		if cs.Measured() {
			found = fmt.Sprintf("%d/%d", len(cs.Found), cs.Defects)
			matching = fmt.Sprintf("%d/%d", cs.MatchingFindings, cs.Findings)
		}
		fmt.Fprintf(&b, "| `%s` | %s | %d | %s | %s | %s | %s |\n", cs.CaseID, kinds[cs.CaseID], cs.Defects, payload, outcomeText(cs.Outcome), found, matching)
	}
	b.WriteString("\n")
	var refusals []string
	for _, rp := range r.Replays {
		if rp.Payload == PayloadRefused {
			refusals = append(refusals, fmt.Sprintf("- `%s`: %s", rp.CaseID, oneLine(rp.Refusal)))
		}
	}
	if len(refusals) > 0 {
		b.WriteString("Payloads the parsing path refused:\n\n")
		b.WriteString(strings.Join(refusals, "\n"))
		b.WriteString("\n\n")
	}

	b.WriteString("## Baseline\n\n")
	if r.BaselinePath == "" {
		b.WriteString("No baseline is stored, so nothing was compared.\n")
		return b.String()
	}
	compared := 0
	for _, c := range r.Comparisons {
		if c.Measured {
			compared++
		}
	}
	fmt.Fprintf(&b, "Compared case by case with `%s` (prompts %s, light model %s, deep model %s): %d of %d cases measured on both sides, at the same version of the case.\n\n", r.BaselinePath, cell(r.BaselineStamp.Prompts), cell(r.BaselineStamp.LightModel), cell(r.BaselineStamp.DeepModel), compared, len(r.Comparisons))
	b.WriteString("| Case | Comparison |\n|---|---|\n")
	for _, c := range r.Comparisons {
		fmt.Fprintf(&b, "| `%s` | %s |\n", c.CaseID, comparisonText(c))
	}
	return b.String()
}

// writeLiveSection renders the run that produced a live set: its
// ceiling, what it spent before and after its stop, why it stopped, every
// case it did not measure, with the reason and its note, and the notes on
// the cases it measured.
func writeLiveSection(b *strings.Builder, l LiveRun, executed bool, notes map[string]string) {
	heading := "## The live run that produced the set"
	if executed {
		heading = "## This live run"
	}
	b.WriteString(heading + "\n\n| | |\n|---|---|\n")
	if l.RunID > 0 {
		fmt.Fprintf(b, "| Run | `%s` run %d, attempt %d, at `%s` |\n", l.Workflow, l.RunID, l.RunAttempt, l.HeadSHA)
	} else {
		b.WriteString("| Run | local, no workflow run named |\n")
	}
	fmt.Fprintf(b, "| Ceiling | %s USD |\n", evallive.FormatUSD(l.Ceiling))
	if l.Stopped == evallive.ReasonCeiling || l.Stopped == evallive.ReasonUnpriced {
		fmt.Fprintf(b, "| Spent | %s USD, up to the stop, the step that stopped the run included |\n", evallive.FormatUSD(l.Spent))
		fmt.Fprintf(b, "| Spent after the stop | %s USD, by the steps the runtime reported once the run stopped, counted apart; a model call the stop cut short may report no step, so the provider's own usage bounds the run from above |\n", evallive.FormatUSD(l.SpentAfterStop))
	} else {
		fmt.Fprintf(b, "| Spent | %s USD |\n", evallive.FormatUSD(l.Spent))
	}
	fmt.Fprintf(b, "| Stopped | %s |\n\n", stoppedText(l.Stopped))
	if len(l.NotMeasured) == 0 {
		b.WriteString("The run measured every case of the bench.\n\n")
	} else {
		b.WriteString("Cases the run did not measure; each reads \"not run\" below:\n\n| Case | Reason |\n|---|---|\n")
		for _, nm := range l.NotMeasured {
			text := reasonText(nm.Reason)
			if nm.Note != "" {
				text += " (" + oneLine(nm.Note) + ")"
			}
			fmt.Fprintf(b, "| `%s` | %s |\n", nm.CaseID, text)
		}
		b.WriteString("\n")
	}
	if len(notes) > 0 {
		ids := make([]string, 0, len(notes))
		for id := range notes {
			ids = append(ids, id)
		}
		sort.Strings(ids)
		b.WriteString("Notes on the run's cases:\n\n")
		for _, id := range ids {
			fmt.Fprintf(b, "- `%s`: %s\n", id, oneLine(notes[id]))
		}
		b.WriteString("\n")
	}
	if executed {
		b.WriteString("A live run measures one sample per case; a difference from the baseline below may be noise. This report never fails a run on a regression.\n\n")
	}
}

func stoppedText(r evallive.Reason) string {
	switch r {
	case "":
		return "no"
	case evallive.ReasonCeiling:
		return "at its ceiling"
	case evallive.ReasonUnpriced:
		return "on an unpriced step: the meter could no longer prove the ceiling held"
	case evallive.ReasonRunDeadline:
		return "at the run's deadline"
	default:
		return string(r)
	}
}

func reasonText(r evallive.Reason) string {
	switch r {
	case evallive.ReasonCeiling:
		return "ceiling: in flight when the run reached its ceiling"
	case evallive.ReasonUnpriced:
		return "unpriced: a step of it spent tokens with no price, which stopped the run"
	case evallive.ReasonNotReached:
		return "not reached: the run had stopped"
	case evallive.ReasonNotSelected:
		return "not selected by the run's case filter"
	case evallive.ReasonRunDeadline:
		return "run deadline: the run's deadline passed before it ended"
	case evallive.ReasonExecutorFailed:
		return "executor failed: a failure of the bench, not of the reviewer"
	case evallive.ReasonRuntimeConfig:
		return "runtime configuration: its head holds the runtime's own configuration"
	case evallive.ReasonCredential:
		return "credential: an output held a credential, so its outputs were dropped"
	default:
		return string(r)
	}
}

type stampField struct{ name, set, cur string }

func stampFields(set, cur evalscore.Stamp) []stampField {
	return []stampField{
		{"prompts", set.Prompts, cur.Prompts},
		{"light model", set.LightModel, cur.LightModel},
		{"light effort", set.LightEffort, cur.LightEffort},
		{"deep model", set.DeepModel, cur.DeepModel},
		{"deep effort", set.DeepEffort, cur.DeepEffort},
		{"counter-reviewer model", set.CounterReviewerModel, cur.CounterReviewerModel},
		{"runtime name", set.RuntimeName, cur.RuntimeName},
		{"runtime version", set.RuntimeVersion, cur.RuntimeVersion},
		{"extension lockfile", set.ExtensionLockfile, cur.ExtensionLockfile},
		{"policy version", set.PolicyVersion, cur.PolicyVersion},
	}
}

func cell(v string) string {
	if v == "" {
		return "(none)"
	}
	return "`" + v + "`"
}

func outcomeText(o evalscore.Outcome) string {
	switch o {
	case evalscore.OutcomeNotRun:
		return "not measured: not run"
	case evalscore.OutcomeStampDiffers:
		return "not measured: stamp differs"
	case evalscore.OutcomeCaseChanged:
		return "not measured: case changed"
	case evalscore.OutcomeDepthChanged:
		return "not measured: triage now gives another depth"
	case evalscore.OutcomeNoVerdict:
		return "measured: no verdict posted"
	case evalscore.OutcomeRefused:
		return "measured: payload refused"
	case evalscore.OutcomeAccepted:
		return "measured"
	default:
		return string(o)
	}
}

func comparisonText(c evalscore.Comparison) string {
	if !c.Measured {
		return "not measured: " + c.Reason
	}
	list := func(ids []string) string {
		if len(ids) == 0 {
			return "none"
		}
		return strings.Join(ids, ", ")
	}
	var parts []string
	if !c.Changed() {
		parts = append(parts, "unchanged")
	}
	if c.BaselineDepth != c.CurrentDepth {
		parts = append(parts, fmt.Sprintf("depth %s, then %s", c.BaselineDepth, c.CurrentDepth))
	}
	if c.BaselineOutcome != c.CurrentOutcome {
		parts = append(parts, fmt.Sprintf("payload %s, then %s", c.BaselineOutcome, c.CurrentOutcome))
	}
	if c.Clean {
		pass := func(p bool) string {
			if p {
				return "passed"
			}
			return "failed"
		}
		parts = append(parts, fmt.Sprintf("clean case %s, then %s", pass(c.BaselineCleanPass), pass(c.CurrentCleanPass)))
	}
	parts = append(parts, fmt.Sprintf("defects lost: %s; gained: %s; findings matching %d/%d, then %d/%d",
		list(c.Lost), list(c.Gained), c.BaselineMatching, c.BaselineFindings, c.CurrentMatching, c.CurrentFindings))
	return strings.Join(parts, "; ")
}

// sentence joins reasons into one sentence, its first letter capitalised.
func sentence(reasons []string) string {
	joined := strings.Join(reasons, "; ")
	if joined == "" {
		return joined
	}
	return strings.ToUpper(joined[:1]) + joined[1:]
}

// oneLine keeps a refusal reason on one table-safe line.
func oneLine(s string) string {
	s = strings.ReplaceAll(s, "\n", " ")
	return strings.ReplaceAll(s, "|", `\|`)
}
