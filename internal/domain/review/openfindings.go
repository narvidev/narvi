package review

import (
	"strconv"
	"strings"
)

// OpenFindings is the count, by severity, of a pull request's open findings
// when its verdict is posted (§26.1's amendment): the findings this
// verdict reported and every finding an earlier verdict reported that is
// still open, read by the server from the store and never from the
// payload. A verdict carries no finding (design call #4), so the count
// reaches ComputeShippable as an input of its own.
//
// High, Medium and Low count the findings that hold the pull request for
// its author (the author's blocking count, reviewpost.StandingBlocking).
// CouldNotRead counts, apart, the open findings whose claim rests on
// something the reviewer could not read (§26.1): the author cannot
// settle them with a push, so they leave the author's count and hold the
// pull request for a person instead (couldNotReadFloor). Test suggestions
// and optional findings are in neither: they hold nothing.
//
// Known is false for a count nobody read. Its zero value is therefore
// "not read", which openFindingsFloor treats as conservatively as an open
// high finding: a caller that forgets to pass the count gets needs_human,
// never auto (doc.go's fail-conservative policy). A negative count is not
// a count either, and reads the same way.
type OpenFindings struct {
	Known  bool
	High   int
	Medium int
	Low    int
	// CouldNotRead counts the open findings resting on what the reviewer
	// could not read, by severity. They never raise the verdict's risk
	// (derivedRisk reads High, Medium and Low alone).
	CouldNotRead SeverityCounts
}

// SeverityCounts is a count of findings by severity.
type SeverityCounts struct {
	High   int
	Medium int
	Low    int
}

// nonNegative reports whether no tier of c is negative.
func (c SeverityCounts) nonNegative() bool {
	return c.High >= 0 && c.Medium >= 0 && c.Low >= 0
}

// read reports whether f is a count the server actually read: Known, and
// no tier of either count negative.
func (f OpenFindings) read() bool {
	return f.Known && SeverityCounts{High: f.High, Medium: f.Medium, Low: f.Low}.nonNegative() && f.CouldNotRead.nonNegative()
}

// openFindingsNone and openFindingsUnread are the open-findings input's
// two values that are not counts: nothing open, and a count not read.
const (
	openFindingsNone   = "none"
	openFindingsUnread = "unread"
)

// value is f as a blocker carries it: its non-zero tiers, highest first
// ("1 high, 2 low"), "none" when every tier is zero, or "unread" when f
// was not read. Server text drawn from counts and closed tier names
// alone.
func (f OpenFindings) value() string {
	if !f.read() {
		return openFindingsUnread
	}
	return SeverityCounts{High: f.High, Medium: f.Medium, Low: f.Low}.value()
}

// value is c's non-zero tiers, highest first ("1 high, 2 low"), or "none"
// when every tier is zero.
func (c SeverityCounts) value() string {
	var parts []string
	for _, tier := range []struct {
		n    int
		name RiskLevel
	}{{c.High, RiskLevelHigh}, {c.Medium, RiskLevelMedium}, {c.Low, RiskLevelLow}} {
		if tier.n > 0 {
			parts = append(parts, strconv.Itoa(tier.n)+" "+string(tier.name))
		}
	}
	if len(parts) == 0 {
		return openFindingsNone
	}
	return strings.Join(parts, ", ")
}

// highestSeverity is the highest tier of the author's blocking count with
// a count above zero, "" when nothing is open, and RiskLevelHigh for a
// count not read (an open high finding is the worst a count could have
// held). The could-not-read count is not read here: such a finding keeps
// its severity on the finding, but raising the verdict's risk with it would
// turn the formal review into REQUEST_CHANGES under blockOnHighRisk, a
// demand on the author the author cannot meet (§26.1).
func (f OpenFindings) highestSeverity() RiskLevel {
	switch {
	case !f.read(), f.High > 0:
		return RiskLevelHigh
	case f.Medium > 0:
		return RiskLevelMedium
	case f.Low > 0:
		return RiskLevelLow
	default:
		return ""
	}
}

// openFindingsFloor is the open-findings input of ComputeShippable: any
// open finding, whatever its severity, forces needs_human, and so does a
// count not read. Nothing open is auto. An open finding never forces
// block: a REQUEST_CHANGES review stays on the pull request until a person
// dismisses it, so block would take the pull request out of the merge path
// even after the fix (§26.1, docs/DECISIONS.md).
func openFindingsFloor(f OpenFindings) floor {
	value := f.value()
	level := ShippableNeedsHuman
	if value == openFindingsNone {
		level = ShippableAuto
	}
	return floor{input: ShippableInputOpenFindings, value: value, level: level}
}

// couldNotReadFloor is the could-not-read input of ComputeShippable (§26.1):
// any open finding whose claim rests on something the reviewer could
// not read forces needs_human, whatever its severity. None is auto. The
// author cannot settle such a claim with another push and the server
// cannot check that the reviewer really could not read it, so a person
// decides; never block, for the reason openFindingsFloor gives.
//
// A count not read is one read that failed, and openFindingsFloor already
// names it ("unread") and forces needs_human on that same read, so this
// floor names nothing then: the class is the same, and the reader sees the
// failed read once.
func couldNotReadFloor(f OpenFindings) floor {
	if !f.read() {
		return floor{input: ShippableInputCouldNotRead, value: openFindingsUnread, level: ShippableAuto}
	}
	value := f.CouldNotRead.value()
	level := ShippableNeedsHuman
	if value == openFindingsNone {
		level = ShippableAuto
	}
	return floor{input: ShippableInputCouldNotRead, value: value, level: level}
}

// ContestedPoints says whether a verdict's digest carries contested points
// (§26.4): the disagreement the reviewer wrote down, on either path. Only
// whether it is there reaches ComputeShippable, never its text, so no
// reviewer text can enter the blocker list (§26.1's header list is the
// server's).
type ContestedPoints string

// The two ContestedPoints values. The zero value is neither, and
// contestedPointsFloor treats it, like any other unrecognized value, as
// present.
const (
	ContestedPointsNone    ContestedPoints = "none"
	ContestedPointsPresent ContestedPoints = "present"
)

// contestedPointsFloor is the contested-points input of ComputeShippable:
// disagreement the reviewer recorded is a decision for a person, so present
// forces needs_human, and so does any value it does not recognize. None is
// auto.
func contestedPointsFloor(c ContestedPoints) floor {
	level := ShippableNeedsHuman
	if c == ContestedPointsNone {
		level = ShippableAuto
	}
	return floor{input: ShippableInputContestedPoints, value: string(c), level: level}
}

// riskRank is the explicit total order over RiskLevel, low < medium <
// high, never inferred from the consts' declaration order (doc.go's
// "ranking is an explicit table"). An unrecognized value ranks with high
// (riskRankOf), as baselineFromRisk and reviewpost.RiskLabel treat it.
var riskRank = map[RiskLevel]int{
	RiskLevelLow:    0,
	RiskLevelMedium: 1,
	RiskLevelHigh:   2,
}

// riskRankOf returns r's rank, an unrecognized r ranking with high.
func riskRankOf(r RiskLevel) int {
	if n, ok := riskRank[r]; ok {
		return n
	}
	return riskRank[RiskLevelHigh]
}

// derivedRisk is the verdict's risk: the reported risk raised to the
// highest severity among the open findings of the author's blocking count,
// never lowered. An unrecognized reported risk reads as high, as does a
// count not read.
func derivedRisk(reported RiskLevel, f OpenFindings) RiskLevel {
	risk := reported
	if _, ok := riskRank[risk]; !ok {
		risk = RiskLevelHigh
	}
	if s := f.highestSeverity(); s != "" && riskRankOf(s) > riskRankOf(risk) {
		risk = s
	}
	return risk
}
