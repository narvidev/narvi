package identitylink_test

import (
	"testing"

	"github.com/narvidev/narvi/internal/domain/identitylink"
)

// TestDecide is exhaustive over the shapes §13.2 step 2/3/4 names: zero
// matches, exactly one, and more than one -- proving the "never guess"
// rule holds for every non-unique case, not just the empty one -- each
// with no holder, with a matched user as the holder, and with another
// member holding the address, which vetoes any match.
func TestDecide(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name           string
		matchedUserIDs []string
		holderUserIDs  []string
		wantUserID     string
		wantVerdict    identitylink.Verdict
	}{
		{"zero matches", nil, nil, "", identitylink.VerdictNone},
		{"zero matches, empty slices", []string{}, []string{}, "", identitylink.VerdictNone},
		{"exactly one match", []string{"user-1"}, nil, "user-1", identitylink.VerdictLink},
		{"two matches", []string{"user-1", "user-2"}, nil, "", identitylink.VerdictAmbiguous},
		{"three matches", []string{"user-1", "user-2", "user-3"}, nil, "", identitylink.VerdictAmbiguous},
		{"exactly one match, who holds the address", []string{"user-1"}, []string{"user-1"}, "user-1", identitylink.VerdictLink},
		{"two matches, one of whom holds the address", []string{"user-1", "user-2"}, []string{"user-2"}, "", identitylink.VerdictAmbiguous},
		{"zero matches, held", nil, []string{"holder"}, "holder", identitylink.VerdictHeld},
		{"exactly one match, held by another member", []string{"user-1"}, []string{"holder"}, "holder", identitylink.VerdictHeld},
		{"two matches, held by another member", []string{"user-1", "user-2"}, []string{"holder"}, "holder", identitylink.VerdictHeld},
		{"one match among two holders in different cases", []string{"user-1"}, []string{"user-1", "holder"}, "holder", identitylink.VerdictHeld},
		{"two holders, neither matched: the first is named", nil, []string{"holder-a", "holder-b"}, "holder-a", identitylink.VerdictHeld},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			gotUserID, gotVerdict := identitylink.Decide(tt.matchedUserIDs, tt.holderUserIDs)
			if gotVerdict != tt.wantVerdict || gotUserID != tt.wantUserID {
				t.Errorf("Decide(%v, %v) = (%q, %v), want (%q, %v)", tt.matchedUserIDs, tt.holderUserIDs, gotUserID, gotVerdict, tt.wantUserID, tt.wantVerdict)
			}
		})
	}
}
