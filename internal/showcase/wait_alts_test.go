package showcase

import "testing"

// waitAlts is the dialect bridge for skin themes: status-bar waits must accept
// the skin rendering of the same state (supermilk/space print "● primary"
// where the standard bar prints "role:PRIMARY"), while transcript waits stay
// literal.
func TestWaitAlts(t *testing.T) {
	tests := []struct {
		wait string
		want []string
	}{
		{"role:PRIMARY", []string{"role:PRIMARY", "● primary"}},
		{"role:ESCALATION", []string{"role:ESCALATION", "● escalation"}},
		{"role:ROUTING", []string{"role:ROUTING", "● routing"}},
		{"marked done", []string{"marked done"}},
		{"working tree", []string{"working tree"}},
	}
	for _, tt := range tests {
		got := waitAlts(tt.wait)
		if len(got) != len(tt.want) {
			t.Fatalf("waitAlts(%q) = %q, want %q", tt.wait, got, tt.want)
		}
		for i := range got {
			if got[i] != tt.want[i] {
				t.Fatalf("waitAlts(%q) = %q, want %q", tt.wait, got, tt.want)
			}
		}
	}
}
