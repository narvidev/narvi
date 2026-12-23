package ops

import (
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/narvidev/narvi/internal/platform"
)

// point is one exported value of a replica's counter.
type point struct {
	at    time.Duration
	value float64
}

// The export interval of the metrics SDK, and how long a rule engine takes a
// series' last point for its present value.
const (
	exportEvery = time.Minute
	staleAfter  = 5 * time.Minute
)

// ticksOf is what a replica exports of one loop's successful ticks: it lives
// from start to end, and the loop, which ticks every interval, stops at
// stop.
func ticksOf(interval, start, end, stop time.Duration) []point {
	var out []point
	for at := start; at <= end; at += exportEvery {
		out = append(out, point{at, float64((min(at, stop) - start) / interval)})
	}
	return out
}

// latest is the series' value at now, false when it has none.
func latest(series []point, now time.Duration) (float64, bool) {
	for _, p := range slices.Backward(series) {
		if p.at <= now {
			return p.value, p.at > now-staleAfter
		}
	}
	return 0, false
}

// stalledRule is WorkerStalled's condition as shipped, one test a term, each
// told the window of its worker.
type stalledRule []func(series []point, now, window time.Duration) bool

func loadStalledRule(t *testing.T) stalledRule {
	t.Helper()
	alerts, err := LoadAlerts("../../deploy/observability/alerts")
	if err != nil {
		t.Fatal(err)
	}
	i := slices.IndexFunc(alerts, func(a Alert) bool { return a.Name == "WorkerStalled" })
	if i < 0 {
		t.Fatal("no alert WorkerStalled")
	}
	body, ok := strings.CutPrefix(alerts[i].Condition, "for each worker on each replica: ")
	body, _, cut := strings.Cut(body, ", W by worker: ")
	if !ok || !cut {
		t.Fatalf("the condition changed shape, and this test no longer reads it: %s", alerts[i].Condition)
	}
	const selector = `worker_ticks_total\{outcome="ok"\}`
	terms := []struct {
		shape *regexp.Regexp
		holds func(series []point, now, window time.Duration) bool
	}{
		{regexp.MustCompile(`^increase\(` + selector + `\[W\]\) == 0$`), func(series []point, now, window time.Duration) bool {
			points, increase, last := 0, 0.0, 0.0
			for _, p := range series {
				if p.at <= now-window || p.at > now {
					continue
				}
				if points > 0 {
					increase += p.value - last
				}
				points, last = points+1, p.value
			}
			return points >= 2 && increase == 0
		}},
		{regexp.MustCompile(`^` + selector + ` >= 0$`), func(series []point, now, _ time.Duration) bool {
			v, ok := latest(series, now)
			return ok && v >= 0
		}},
		{regexp.MustCompile(`^` + selector + ` offset W >= 0$`), func(series []point, now, window time.Duration) bool {
			v, ok := latest(series, now-window)
			return ok && v >= 0
		}},
	}
	var rule stalledRule
	for _, text := range strings.Split(body, " and ") {
		i := slices.IndexFunc(terms, func(term struct {
			shape *regexp.Regexp
			holds func(series []point, now, window time.Duration) bool
		}) bool {
			return term.shape.MatchString(text)
		})
		if i < 0 {
			t.Fatalf("the condition's term %q is not one this test reads", text)
		}
		rule = append(rule, terms[i].holds)
	}
	return rule
}

// firing is the first instant the rule holds for series, and for how long
// it does, looking every five minutes until end.
func (r stalledRule) firing(series []point, window, end time.Duration) (first, total time.Duration) {
	first = -1
	for now := time.Duration(0); now <= end; now += staleAfter {
		if !slices.ContainsFunc(r, func(holds func([]point, time.Duration, time.Duration) bool) bool { return !holds(series, now, window) }) {
			if first < 0 {
				first = now
			}
			total += staleAfter
		}
	}
	return first, total
}

// TestWorkerStalled_FiresForAStoppedLoopAlone evaluates the shipped
// condition, for every worker, over what replicas export: a loop that stops
// in a replica that lives on fires, once its window has passed; a loop that
// ticks never does, on a young replica, on an old one, or once a deploy has
// replaced the replica it ran on, whenever that comes.
func TestWorkerStalled_FiresForAStoppedLoopAlone(t *testing.T) {
	t.Parallel()

	rule := loadStalledRule(t)
	timeouts := platform.DefaultTimeouts()
	for _, w := range platform.Workers() {
		interval, window := timeouts.WorkerInterval(w), timeouts.WorkerStallAfter(w)
		end := 4 * window

		if first, total := rule.firing(ticksOf(interval, 0, end, end), window, end); total != 0 {
			t.Errorf("%s ticks every %v and fires at %v, for %v", w, interval, first, total)
		}
		stopped := 2 * window
		if first, total := rule.firing(ticksOf(interval, 0, end, stopped), window, end); first < stopped || first > stopped+window+2*staleAfter || total < window/2 {
			t.Errorf("%s stops at %v: fires at %v, for %v; want from about a window (%v) later, and on", w, stopped, first, total, window)
		}
		for _, replaced := range []time.Duration{interval / 2, window / 2, window + interval/2, 2*window + interval/3} {
			if first, total := rule.firing(ticksOf(interval, 0, replaced, replaced), window, replaced+2*window); total != 0 {
				t.Errorf("%s ticked until its replica was replaced at %v: fires at %v, for %v", w, replaced, first, total)
			}
		}
	}
}
