package ops

import (
	"fmt"
	"strings"
)

// This file checks that an alert's condition says how it reads replicas
// (technical plan §51.5). Every control-plane process exports its own
// series, so a condition that names an instrument bare is evaluated once a
// replica: twenty errors an hour spread over four of them never reach a
// threshold of ten, and a value every replica reads from the same rows is
// counted four times by whoever adds it.

// replicaScope is how a condition says that it means each replica.
const replicaScope = "each replica"

// CheckReplicaReads returns a ReaderError for each instrument a condition
// reads without saying how it combines the replicas' series: a counter, an
// up-down counter or a histogram inside sum(...), a gauge inside max(...),
// unless the condition is scoped to each replica.
func CheckReplicaReads(alerts []Alert, registered map[string]RegisteredInstrument) []ReaderError {
	var errs []ReaderError
	for _, a := range alerts {
		if strings.Contains(a.Condition, replicaScope) {
			continue
		}
		for _, at := range metricToken.FindAllStringIndex(a.Condition, -1) {
			name := a.Condition[at[0]:at[1]]
			instrument, ok := registered[name]
			if !ok {
				continue
			}
			want := "sum"
			if strings.HasSuffix(instrument.Kind, "Gauge") {
				want = "max"
			}
			if !insideCall(a.Condition[:at[0]], want) {
				errs = append(errs, ReaderError{Kind: ReaderErrCondition, Metric: name,
					Detail: fmt.Sprintf("alert %s's condition reads it outside %s(...), so once a replica: combine the replicas' series, or scope the condition to %s", a.Name, want, replicaScope)})
			}
		}
	}
	sortReaderErrors(errs)
	return errs
}

// insideCall reports whether a call to fn is still open at the end of
// before.
func insideCall(before, fn string) bool {
	var open []string
	for i, r := range before {
		switch r {
		case '(':
			start := i
			for start > 0 && (before[start-1] == '_' || before[start-1] >= 'a' && before[start-1] <= 'z' || before[start-1] >= '0' && before[start-1] <= '9') {
				start--
			}
			open = append(open, before[start:i])
		case ')':
			if len(open) > 0 {
				open = open[:len(open)-1]
			}
		}
	}
	for _, name := range open {
		if name == fn {
			return true
		}
	}
	return false
}
