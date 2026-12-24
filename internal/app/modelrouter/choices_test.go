package modelrouter_test

import (
	"context"
	"errors"
	"slices"
	"testing"

	"github.com/narvidev/narvi/internal/app/modelcatalog"
	appmodelrouter "github.com/narvidev/narvi/internal/app/modelrouter"
	"github.com/narvidev/narvi/internal/domain/addedmodel"
	"github.com/narvidev/narvi/internal/domain/modelrouter"
)

// ListStored makes fakeAdded an appmodelrouter.AddedLister: its rows, in no
// particular order, as Choices must not depend on one.
func (f fakeAdded) ListStored(context.Context) ([]addedmodel.Stored, error) {
	if f.err != nil {
		return nil, f.err
	}
	var out []addedmodel.Stored
	for _, s := range f.rows {
		out = append(out, s)
	}
	return out, nil
}

func choicesByModel(t *testing.T, rows fakeAdded) ([]appmodelrouter.Choice, map[string]appmodelrouter.Choice) {
	t.Helper()
	choices, err := appmodelrouter.Choices(context.Background(), modelcatalog.NewResolver(pin, 3), rows)
	if err != nil {
		t.Fatalf("Choices: %v", err)
	}
	byModel := make(map[string]appmodelrouter.Choice, len(choices))
	for _, c := range choices {
		if _, twice := byModel[c.Model]; twice {
			t.Errorf("%s is offered twice", c.Model)
		}
		byModel[c.Model] = c
	}
	return choices, byModel
}

// addedRows is one added model in each state a version reads differently.
func addedRows() fakeAdded {
	named := added("anthropic", "claude-next-1", passedAt("medium", "high"))
	named.Name = "Claude Next"
	return fakeAdded{rows: map[string]addedmodel.Stored{
		"anthropic/claude-next-1": named,
		"anthropic/claude-next-2": added("anthropic", "claude-next-2", passedAt("low", "medium")),
		"anthropic/claude-wait-1": added("anthropic", "claude-wait-1"),
		// Added before pi's catalogue listed it: superseded.
		"anthropic/claude-fable-5": added("anthropic", "claude-fable-5", passedAt("low")),
	}}
}

func TestChoices(t *testing.T) {
	choices, byModel := choicesByModel(t, addedRows())
	if !slices.IsSortedFunc(choices, func(a, b appmodelrouter.Choice) int {
		if a.Model < b.Model {
			return -1
		}
		return 1
	}) {
		t.Error("the choices are not in the order of their names")
	}
	generated, _ := modelcatalog.PiModelOf("anthropic", "claude-fable-5")
	for _, tc := range []struct {
		name  string
		model string
		want  *appmodelrouter.Choice
	}{
		{name: "a priced generated model, at the catalogue's efforts, whatever was added under its name", model: "anthropic/claude-fable-5",
			want: &appmodelrouter.Choice{Name: generated.Name, Efforts: generated.Variants, DefaultEffort: generated.DefaultLevel}},
		{name: "an active added model, at the efforts its probe kept", model: "anthropic/claude-next-1",
			want: &appmodelrouter.Choice{Name: "Claude Next", Added: true, Efforts: []string{"medium", "high"}, DefaultEffort: "medium"}},
		{name: "an added model with no name goes by its id", model: "anthropic/claude-next-2",
			want: &appmodelrouter.Choice{Name: "claude-next-2", Added: true, Efforts: []string{"low", "medium"}, DefaultEffort: "medium"}},
		{name: "an added model awaiting its probe", model: "anthropic/claude-wait-1"},
		{name: "a generated model with no price", model: "google/gemma-4-26b-a4b-it"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, ok := byModel[tc.model]
			if ok != (tc.want != nil) {
				t.Fatalf("offered = %v, want %v", ok, tc.want != nil)
			}
			if tc.want == nil {
				return
			}
			if got.Name != tc.want.Name || got.Added != tc.want.Added || got.DefaultEffort != tc.want.DefaultEffort || !slices.Equal(got.Efforts, tc.want.Efforts) {
				t.Errorf("got %+v, want %+v", got, *tc.want)
			}
		})
	}
}

// TestChoicesAreWhatAVersionMayName is the property the form relies on:
// saving a version accepts every model offered, at every effort offered,
// and refuses every other model pi's catalogue or Settings holds.
func TestChoicesAreWhatAVersionMayName(t *testing.T) {
	rows := addedRows()
	resolver := modelcatalog.NewResolver(pin, 3)
	_, byModel := choicesByModel(t, rows)
	var all []string
	for _, p := range modelcatalog.PiCatalog().Providers {
		for _, m := range p.Models {
			all = append(all, p.ID+"/"+m.ID)
		}
	}
	for model := range rows.rows {
		all = append(all, model)
	}
	facts, err := appmodelrouter.Facts(context.Background(), resolver, rows, all)
	if err != nil {
		t.Fatalf("Facts: %v", err)
	}
	// save is what saving a version whose one level names model answers.
	save := func(pick modelrouter.LevelPick) error {
		return modelrouter.ValidateParameters(modelrouter.Parameters{
			Rater:         modelrouter.Rater{Model: "anthropic/rater-small", Instruction: modelrouter.DefaultInstruction, MaxInputChars: 8000},
			Thresholds:    map[modelrouter.Level]float64{modelrouter.LevelXS: 0.3, modelrouter.LevelS: 0.3, modelrouter.LevelM: 0.25, modelrouter.LevelL: 0.2},
			NoRatingLevel: modelrouter.LevelL,
			Levels:        map[modelrouter.Level]modelrouter.LevelPick{modelrouter.LevelM: pick},
		}, facts, []string{"anthropic"})
	}
	// other is a model every version may name, to hold a fallback beside.
	const other, otherAlt = "anthropic/claude-fable-5", "anthropic/claude-next-1"
	offered := 0
	for _, model := range all {
		choice, ok := byModel[model]
		main, effort := other, "medium"
		if model == other {
			main = otherAlt
		}
		asFallback := save(modelrouter.LevelPick{Model: main, Effort: effort, EffortMin: effort, EffortMax: effort, Fallback: model})
		if (asFallback == nil) != ok {
			t.Errorf("%s: offered = %v, but saving it as a fallback answers %v", model, ok, asFallback)
		}
		if !ok {
			continue
		}
		offered++
		for _, e := range choice.Efforts {
			if err := save(modelrouter.LevelPick{Model: model, Effort: e, EffortMin: e, EffortMax: e}); err != nil {
				t.Errorf("%s at %s is offered, but saving it answers %v", model, e, err)
			}
		}
		if len(choice.Efforts) > 0 && !slices.Contains(choice.Efforts, choice.DefaultEffort) {
			t.Errorf("%s: its default effort %q is not one it serves (%v)", model, choice.DefaultEffort, choice.Efforts)
		}
	}
	if offered == 0 || offered == len(all) {
		t.Errorf("%d of %d models offered: the property was not exercised both ways", offered, len(all))
	}
	t.Logf("%d of %d models offered", offered, len(all))
}

func TestChoicesReturnsAFailedRead(t *testing.T) {
	boom := errors.New("connection reset")
	if _, err := appmodelrouter.Choices(context.Background(), modelcatalog.NewResolver(pin, 3), fakeAdded{err: boom}); !errors.Is(err, boom) {
		t.Fatalf("err = %v, want the read's own", err)
	}
}
