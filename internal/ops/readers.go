package ops

import (
	"encoding/json"
	"fmt"
	"os"
	"regexp"
	"sort"
	"strings"
)

// This file is technical plan §51.1's reverse check. CheckDrift and
// CheckMetricsClaimDrift fail a reader that names an instrument the code
// does not register; nothing failed an instrument that no reader names,
// and that is the direction the drift went (36 of 58 instruments read by
// nothing on 2026-12-18). CheckInstrumentReaders checks both directions
// over every reader at once: a registered instrument is named by an alert,
// a dashboard panel, an SLO or a runbook's narvi-metrics block, or listed
// in deploy/observability/unread.json with a reason; and a reader names
// only registered instruments.

// The kinds of reader a MetricRead comes from.
const (
	ReaderDashboard = "dashboard"
	ReaderAlert     = "alert"
	ReaderRunbook   = "runbook"
	ReaderSLO       = "slo"
)

// MetricRead is one reader naming one instrument.
type MetricRead struct {
	Kind   string // ReaderDashboard, ReaderAlert, ReaderRunbook or ReaderSLO
	Source string // the file
	Item   string // the panel id, the alert name, or the file again
	Metric string
}

// CollectMetricReads flattens every reader into the instruments it names:
// each dashboard panel, each alert, each runbook narvi-metrics block and
// each SLO narvi-metrics block.
func CollectMetricReads(dashboards []Dashboard, alerts []Alert, runbooks, slos []MetricsClaim) []MetricRead {
	var out []MetricRead
	for _, d := range dashboards {
		for _, p := range d.Panels {
			for _, m := range p.Metrics {
				out = append(out, MetricRead{Kind: ReaderDashboard, Source: d.SourcePath(), Item: p.ID, Metric: m})
			}
		}
	}
	for _, a := range alerts {
		for _, m := range a.Metrics {
			out = append(out, MetricRead{Kind: ReaderAlert, Source: a.SourcePath(), Item: a.Name, Metric: m})
		}
	}
	claimed := func(kind string, claims []MetricsClaim) {
		for _, c := range claims {
			for _, m := range c.Metrics {
				out = append(out, MetricRead{Kind: kind, Source: c.SourcePath(), Item: c.SourcePath(), Metric: m})
			}
		}
	}
	claimed(ReaderRunbook, runbooks)
	claimed(ReaderSLO, slos)
	return out
}

// UnreadExcuse is one entry of deploy/observability/unread.json: an
// instrument no reader names, and why.
type UnreadExcuse struct {
	Metric string `json:"metric"`
	Reason string `json:"reason"`
}

// unreadExcuseFile is unread.json's shape.
type unreadExcuseFile struct {
	Excused []UnreadExcuse `json:"excused"`
}

// LoadUnreadExcuses reads the excuses at path, failing closed on an
// unknown field, an empty name, a name listed twice, or a reason shorter
// than minExemptionReasonLen or made of stock non-answers alone (the rules
// RouteGuideExemptions' reasons already follow, guideomission.go).
func LoadUnreadExcuses(path string) ([]UnreadExcuse, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("ops: read %s: %w", path, err)
	}
	return parseUnreadExcuses(path, raw)
}

func parseUnreadExcuses(path string, raw []byte) ([]UnreadExcuse, error) {
	var f unreadExcuseFile
	dec := json.NewDecoder(strings.NewReader(string(raw)))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&f); err != nil {
		return nil, fmt.Errorf("ops: %s: %w", path, err)
	}
	seen := map[string]bool{}
	for _, e := range f.Excused {
		name := strings.TrimSpace(e.Metric)
		switch {
		case name == "":
			return nil, fmt.Errorf("ops: %s: an excuse names no instrument", path)
		case seen[name]:
			return nil, fmt.Errorf("ops: %s: %q is excused twice", path, name)
		case len(strings.TrimSpace(e.Reason)) < minExemptionReasonLen:
			return nil, fmt.Errorf("ops: %s: %q: a reason of at least %d characters says why nothing reads it", path, name, minExemptionReasonLen)
		case reasonClausesAllVacuous(e.Reason):
			return nil, fmt.Errorf("ops: %s: %q: reason %q is a stock non-answer, not why nothing reads it", path, name, e.Reason)
		}
		seen[name] = true
	}
	return f.Excused, nil
}

// The kinds of ReaderError.
const (
	// ReaderErrUnregistered: a reader names an instrument no production
	// code registers.
	ReaderErrUnregistered = "unregistered"
	// ReaderErrUnread: a registered instrument no reader names and no
	// excuse covers.
	ReaderErrUnread = "unread"
	// ReaderErrExcuseRead: an excuse names an instrument a reader names.
	ReaderErrExcuseRead = "excuse_read"
	// ReaderErrExcuseUnregistered: an excuse names an instrument no
	// production code registers.
	ReaderErrExcuseUnregistered = "excuse_unregistered"
	// ReaderErrCondition: an alert's condition and its metrics list
	// disagree.
	ReaderErrCondition = "condition"
)

// ReaderError is one way the instruments and their readers part.
type ReaderError struct {
	Kind   string
	Metric string
	Detail string
}

func (e ReaderError) Error() string {
	return fmt.Sprintf("%s %q: %s", e.Kind, e.Metric, e.Detail)
}

// CheckInstrumentReaders returns every ReaderError between registered (as
// ScanRegisteredInstruments returns it), reads and excuses, sorted: none
// is the passing state.
func CheckInstrumentReaders(registered map[string]RegisteredInstrument, reads []MetricRead, excuses []UnreadExcuse) []ReaderError {
	var errs []ReaderError
	read := map[string]MetricRead{}
	for _, r := range reads {
		if _, ok := registered[r.Metric]; !ok {
			errs = append(errs, ReaderError{Kind: ReaderErrUnregistered, Metric: r.Metric,
				Detail: fmt.Sprintf("%s %s (%s) names it, and no production code registers it", r.Kind, r.Item, r.Source)})
			continue
		}
		if _, ok := read[r.Metric]; !ok {
			read[r.Metric] = r
		}
	}
	excused := map[string]bool{}
	for _, e := range excuses {
		excused[e.Metric] = true
		if _, ok := registered[e.Metric]; !ok {
			errs = append(errs, ReaderError{Kind: ReaderErrExcuseUnregistered, Metric: e.Metric,
				Detail: "deploy/observability/unread.json excuses it, and no production code registers it: drop the entry"})
			continue
		}
		if r, ok := read[e.Metric]; ok {
			errs = append(errs, ReaderError{Kind: ReaderErrExcuseRead, Metric: e.Metric,
				Detail: fmt.Sprintf("deploy/observability/unread.json excuses it, and %s %s (%s) reads it: drop the entry", r.Kind, r.Item, r.Source)})
		}
	}
	for name, inst := range registered {
		if _, ok := read[name]; ok || excused[name] {
			continue
		}
		errs = append(errs, ReaderError{Kind: ReaderErrUnread, Metric: name,
			Detail: fmt.Sprintf("registered at %s:%d and named by no alert, dashboard panel, SLO or runbook narvi-metrics block: add a reader an operator acts on, or excuse it with a reason in deploy/observability/unread.json (technical plan §51.1)", inst.File, inst.Line)})
	}
	sortReaderErrors(errs)
	return errs
}

// metricToken is a word that can name an instrument in a condition: this
// repository's names, and a library's dotted ones.
var metricToken = regexp.MustCompile(`[a-z][a-z0-9_]*(?:\.[a-z][a-z0-9_]*)*`)

// CheckAlertConditions returns a ReaderError for each instrument an
// alert's condition names that its metrics list omits, and each metrics
// entry its condition never names: the list is what every other check
// reads, so a condition reading anything else would be a read no check
// sees.
func CheckAlertConditions(alerts []Alert, registered map[string]RegisteredInstrument) []ReaderError {
	var errs []ReaderError
	for _, a := range alerts {
		listed, named := map[string]bool{}, map[string]bool{}
		for _, m := range a.Metrics {
			listed[m] = true
		}
		for _, tok := range metricToken.FindAllString(a.Condition, -1) {
			named[tok] = true
		}
		for tok := range named {
			if _, ok := registered[tok]; ok && !listed[tok] {
				errs = append(errs, ReaderError{Kind: ReaderErrCondition, Metric: tok,
					Detail: fmt.Sprintf("alert %s's condition reads it and its metrics list omits it", a.Name)})
			}
		}
		for _, m := range a.Metrics {
			if !named[m] {
				errs = append(errs, ReaderError{Kind: ReaderErrCondition, Metric: m,
					Detail: fmt.Sprintf("alert %s lists it and its condition never reads it", a.Name)})
			}
		}
	}
	sortReaderErrors(errs)
	return errs
}

func sortReaderErrors(errs []ReaderError) {
	sort.Slice(errs, func(i, j int) bool {
		a, b := errs[i], errs[j]
		if a.Kind != b.Kind {
			return a.Kind < b.Kind
		}
		if a.Metric != b.Metric {
			return a.Metric < b.Metric
		}
		return a.Detail < b.Detail
	})
}
