package modelrouter_test

import (
	"encoding/json"
	"maps"
	"testing"

	"github.com/narvidev/narvi/internal/domain/modelrouter"
)

// TestCanonical_Golden pins the canonical form: every object's keys
// sorted, no space, numbers in Go's shortest form, a null calibration, an
// absent fallback written as "". A change here changes every version's
// name, which a bench run's stamp carries.
func TestCanonical_Golden(t *testing.T) {
	p := validParameters()
	got, err := modelrouter.Canonical(p)
	if err != nil {
		t.Fatalf("Canonical: %v", err)
	}
	const want = `{"calibration":null,"levels":{"L":{"effort":"high","effortMax":"high","effortMin":"medium","fallback":"","model":"anthropic/large"},"XS":{"effort":"low","effortMax":"medium","effortMin":"minimal","fallback":"anthropic/fallback","model":"openai/small"}},"noRatingLevel":"L","rater":{"instruction":"Rate how hard the requested work is.","maxInputChars":8000,"model":"anthropic/rater-small"},"thresholds":{"L":0.25,"M":0.2,"S":0.15,"XS":0.1}}`
	if string(got) != want {
		t.Fatalf("Canonical =\n%s\nwant\n%s", got, want)
	}
}

// TestVersion: one name per content, however the request was written,
// and another name for any change of content.
func TestVersion(t *testing.T) {
	base, sha, err := modelrouter.Version(validParameters())
	if err != nil {
		t.Fatalf("Version: %v", err)
	}
	if !modelrouter.IsVersion(base) || len(sha) != 64 || base != modelrouter.VersionPrefix+sha[:12] {
		t.Fatalf("Version = %q, %q: want rp- and the digest's first 12 characters, and a 64-character digest", base, sha)
	}

	// Written two ways: keys in another order, spaces, a trailing zero, an
	// explicit empty fallback against an absent one.
	a := `{"rater":{"model":"anthropic/rater-small","instruction":"Rate how hard the requested work is.","maxInputChars":8000},
	       "calibration":null,"thresholds":{"XS":0.1,"S":0.15,"M":0.2,"L":0.25},"noRatingLevel":"L",
	       "levels":{"XS":{"model":"openai/small","effort":"low","effortMin":"minimal","effortMax":"medium","fallback":"anthropic/fallback"},
	                 "L":{"model":"anthropic/large","effort":"high","effortMin":"medium","effortMax":"high"}}}`
	b := `{"levels":{"L":{"effortMax":"high","fallback":"","effortMin":"medium","effort":"high","model":"anthropic/large"},
	                 "XS":{"fallback":"anthropic/fallback","effortMax":"medium","effortMin":"minimal","effort":"low","model":"openai/small"}},
	       "noRatingLevel":"L","thresholds":{"L":0.250,"M":0.20,"S":0.15,"XS":0.10},"calibration":null,
	       "rater":{"maxInputChars":8000,"instruction":"Rate how hard the requested work is.","model":"anthropic/rater-small"}}`
	for _, doc := range []string{a, b} {
		var p modelrouter.Parameters
		if err := json.Unmarshal([]byte(doc), &p); err != nil {
			t.Fatalf("decode %s: %v", doc, err)
		}
		if v, _, err := modelrouter.Version(p); err != nil || v != base {
			t.Fatalf("Version of a re-written request = %q (err %v), want %q", v, err, base)
		}
	}

	// No levels and an empty levels map are one content.
	noLevels, emptyLevels := validParameters(), validParameters()
	noLevels.Levels, emptyLevels.Levels = nil, map[modelrouter.Level]modelrouter.LevelPick{}
	v1, _, _ := modelrouter.Version(noLevels)
	v2, _, _ := modelrouter.Version(emptyLevels)
	if v1 != v2 {
		t.Fatalf("no levels %q and an empty levels map %q differ", v1, v2)
	}

	for _, tc := range []struct {
		name string
		edit func(*modelrouter.Parameters)
	}{
		{"a threshold", func(p *modelrouter.Parameters) { p.Thresholds[modelrouter.LevelXS] = 0.11 }},
		{"the instruction", func(p *modelrouter.Parameters) { p.Rater.Instruction += " " }},
		{"the rater's model", func(p *modelrouter.Parameters) { p.Rater.Model = "anthropic/rater-other" }},
		{"the input cap", func(p *modelrouter.Parameters) { p.Rater.MaxInputChars = 8001 }},
		{"calibrated", func(p *modelrouter.Parameters) {
			p.Calibration = map[modelrouter.Level]float64{"XS": 1, "S": 1, "M": 1, "L": 1, "XL": 1}
		}},
		{"the no-rating level", func(p *modelrouter.Parameters) { p.NoRatingLevel = modelrouter.LevelXL }},
		{"a fallback", func(p *modelrouter.Parameters) {
			pick := p.Levels[modelrouter.LevelL]
			pick.Fallback = "openai/small"
			p.Levels[modelrouter.LevelL] = pick
		}},
		{"a level unmapped", func(p *modelrouter.Parameters) { delete(p.Levels, modelrouter.LevelL) }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p := validParameters()
			p.Thresholds = maps.Clone(p.Thresholds)
			p.Levels = maps.Clone(p.Levels)
			tc.edit(&p)
			if v, _, _ := modelrouter.Version(p); v == base {
				t.Fatalf("changing %s kept the version %q", tc.name, v)
			}
		})
	}
}

func TestIsVersion(t *testing.T) {
	for _, tc := range []struct {
		in   string
		want bool
	}{
		{"rp-0123456789ab", true}, {"rp-0123456789AB", false}, {"rp-0123456789a", false}, {"rp-0123456789abc", false}, {"0123456789ab", false},
	} {
		if got := modelrouter.IsVersion(tc.in); got != tc.want {
			t.Errorf("IsVersion(%q) = %v, want %v", tc.in, got, tc.want)
		}
	}
}
