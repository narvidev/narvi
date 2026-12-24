package reviewattempt_test

import (
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/narvidev/narvi/internal/adapters/outbound/postgres/sqlcgen"
	"github.com/narvidev/narvi/internal/app/reviewattempt"
	"github.com/narvidev/narvi/internal/domain/intent"
	"github.com/narvidev/narvi/internal/domain/reviewengine"
)

// TestSlot pins that wrapping a slot, then putting the prompt where it was,
// is wrapping the prompt itself: however often a template names it, and
// whatever the prompt holds, a template's own variable or a slot included.
func TestSlot(t *testing.T) {
	slot := reviewattempt.NewSlot()
	if slot == reviewattempt.NewSlot() {
		t.Error("two slots are the same")
	}
	for template, parts := range map[string]int{"{{prompt}}": 2, "Before. {{prompt}} After.": 2, "{{prompt}}{{prompt}}\n{{ prompt }}": 4, "No request.": 1} {
		wrap := func(prompt string) string {
			t.Helper()
			text, err := intent.AssembleTemplate(template, map[string]string{"prompt": prompt})
			if err != nil {
				t.Fatal(err)
			}
			return text
		}
		envelope := slot.Envelope(wrap(string(slot)))
		if len(envelope) != parts {
			t.Errorf("%q: %d parts, want %d", template, len(envelope), parts)
		}
		for _, prompt := range []string{"", "Review this.", "{{prompt}}", "+" + string(slot) + "\n"} {
			if got, want := envelope.Around(prompt), wrap(prompt); got != want {
				t.Errorf("%q around %q is %q, want %q", template, prompt, got, want)
			}
		}
	}
}

// TestStoredText_RefusesWhatItCannotUse pins that neither altered bytes, a
// bundle that still decodes included, nor what the contract refuses becomes a
// prompt, and that the refusal quotes nothing of either.
func TestStoredText_RefusesWhatItCannotUse(t *testing.T) {
	bundle, err := attempt().Bundle(models, conventions)
	if err != nil {
		t.Fatal(err)
	}
	stored, err := json.Marshal(bundle)
	if err != nil {
		t.Fatal(err)
	}
	digest := func(raw []byte) *string {
		sum := fmt.Sprintf("%x", sha256.Sum256(raw))
		return &sum
	}
	around := []string{"Before. ", " After."}
	if text, err := reviewattempt.StoredText(sqlcgen.ReviewAttemptBundle{Envelope: around, Bundle: stored, Sha256: digest(stored)}); err != nil || text != "Before. "+prompted(attempt())+" After." {
		t.Errorf("the stored bundle renders %.80q, %v", text, err)
	}
	foreign := []byte(`{"head":"secret"}`)
	for name, row := range map[string]sqlcgen.ReviewAttemptBundle{
		"altered":     {Envelope: around, Bundle: append(slices.Clone(stored), ' '), Sha256: digest(stored)},
		"no digest":   {Envelope: around, Bundle: stored},
		"undecodable": {Envelope: around, Bundle: foreign, Sha256: digest(foreign)},
	} {
		text, err := reviewattempt.StoredText(row)
		if text != "" || !errors.Is(err, reviewattempt.ErrStoredBundle) || strings.Contains(err.Error(), "secret") {
			t.Errorf("%s: %q, %v", name, text, err)
		}
	}
}

// TestCompose_StaysWithinABundlesBounds pins that a composed attempt is
// within them whether or not it gets a bundle, its prompt, its given findings
// and its record of what was cut saying the same.
func TestCompose_StaysWithinABundlesBounds(t *testing.T) {
	long := composedWith(t, strings.Repeat("é", 200<<10))
	if long.Cuts.Texts["request.text"] != 1 || strings.Contains(long.Prompt, strings.Repeat("é", 200<<10)) || len(long.Request.Text) > reviewengine.MaxRequestTextBytes {
		t.Errorf("a request of 400 KiB is cut to %d bytes, recorded as %+v", len(long.Request.Text), long.Cuts)
	}
	short := composedWith(t, "please review")
	if short.Cuts.Texts != nil || !slices.Equal(short.GivenFindings, long.GivenFindings) || len(short.GivenFindings) == 0 {
		t.Errorf("an attempt within the bounds records cuts %+v and gives %v", short.Cuts, short.GivenFindings)
	}
}
