package ops

import (
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
)

// ratingCount is what one replica counted over the window, by mode and
// outcome.
type ratingCount struct {
	mode, outcome string
	n             float64
}

// ratingShareRule is ModelRouterRatingFailureShareHigh's condition as
// shipped: a share of two sums, its threshold and its minimum.
type ratingShareRule struct {
	failed, all    [][3]string
	share, minimum float64
}

func loadRatingShareRule(t *testing.T) ratingShareRule {
	t.Helper()
	alerts, err := LoadAlerts("../../deploy/observability/alerts")
	if err != nil {
		t.Fatal(err)
	}
	i := slices.IndexFunc(alerts, func(a Alert) bool { return a.Name == "ModelRouterRatingFailureShareHigh" })
	if i < 0 {
		t.Fatal("no alert ModelRouterRatingFailureShareHigh")
	}
	parts := regexp.MustCompile(`^ratio\(sum\(model_router_ratings_total\{(.*?)\}\), sum\(model_router_ratings_total\{(.*?)\}\)\) > ([0-9.]+) over 1h, minimum (\d+) ratings in the window$`).FindStringSubmatch(alerts[i].Condition)
	if parts == nil {
		t.Fatalf("the condition changed shape, and this test no longer reads it: %s", alerts[i].Condition)
	}
	matchers := func(selector string) (out [][3]string) {
		for _, term := range strings.Split(selector, ", ") {
			m := regexp.MustCompile(`^(mode|outcome)(!=|=)"([a-z]+)"$`).FindStringSubmatch(term)
			if m == nil {
				t.Fatalf("selector term %q is not one this test reads", term)
			}
			out = append(out, [3]string{m[1], m[2], m[3]})
		}
		return out
	}
	rule := ratingShareRule{failed: matchers(parts[1]), all: matchers(parts[2])}
	if rule.share, err = strconv.ParseFloat(parts[3], 64); err != nil {
		t.Fatal(err)
	}
	if rule.minimum, err = strconv.ParseFloat(parts[4], 64); err != nil {
		t.Fatal(err)
	}
	return rule
}

func (r ratingShareRule) fires(counts []ratingCount) bool {
	sum := func(matchers [][3]string) (total float64) {
		for _, c := range counts {
			labels := map[string]string{"mode": c.mode, "outcome": c.outcome}
			if !slices.ContainsFunc(matchers, func(m [3]string) bool { return (labels[m[0]] == m[2]) != (m[1] == "=") }) {
				total += c.n
			}
		}
		return total
	}
	all := sum(r.all)
	return all >= r.minimum && sum(r.failed) > r.share*all
}

// TestModelRouterRatingFailureShareHigh evaluates the shipped condition: a
// rater that is down while the router enforces fires, on one replica or
// spread over several, whichever way it fails; the same in shadow, a few
// late ratings among good ones, or too few ratings to tell, do not.
func TestModelRouterRatingFailureShareHigh(t *testing.T) {
	t.Parallel()

	rule := loadRatingShareRule(t)
	for _, tc := range []struct {
		name   string
		counts []ratingCount
		want   bool
	}{
		{"down", []ratingCount{{"enforcing", "failed", 5}}, true},
		{"down, spread over the replicas", []ratingCount{{"enforcing", "failed", 2}, {"enforcing", "failed", 1}, {"enforcing", "failed", 2}}, true},
		{"down, each its own way", []ratingCount{{"enforcing", "failed", 2}, {"enforcing", "late", 2}, {"enforcing", "invalid", 2}, {"enforcing", "ok", 1}}, true},
		{"down in shadow", []ratingCount{{"shadow", "failed", 50}}, false},
		{"down in shadow, well while enforcing", []ratingCount{{"shadow", "failed", 50}, {"enforcing", "ok", 6}}, false},
		{"well in shadow, down while enforcing", []ratingCount{{"shadow", "ok", 50}, {"enforcing", "failed", 6}}, true},
		{"too few to tell", []ratingCount{{"enforcing", "failed", 4}}, false},
		{"two late of five", []ratingCount{{"enforcing", "ok", 3}, {"enforcing", "late", 2}}, false},
		{"half", []ratingCount{{"enforcing", "ok", 5}, {"enforcing", "failed", 5}}, false},
		{"well", []ratingCount{{"enforcing", "ok", 40}}, false},
		{"nothing rated", nil, false},
	} {
		if got := rule.fires(tc.counts); got != tc.want {
			t.Errorf("%s: fires = %v, want %v", tc.name, got, tc.want)
		}
	}
}
