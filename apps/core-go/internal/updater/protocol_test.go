package updater

import "testing"

func TestStableTagAcceptsOnlyPlainSemver(t *testing.T) {
	cases := map[string]bool{
		"v1.2.3":          true,
		"v0.0.0":          true,
		"v999999.1.22":    true,
		"v1.2":            false,
		"v1.2.3.4":        false,
		"1.2.3":           false,
		"latest":          false,
		"v1.02.3":         false,
		"v1000000.1.1":    false,
		"v1.2.3-rc.1":     false,
		"v1.2.3+meta":     false,
		"v":               false,
		"v1.2.3\n":        false,
		"sha-1a2b3c4d":    false,
		"v1.2.3 # pinned": false,
	}
	for tag, want := range cases {
		if got := StableTag(tag); got != want {
			t.Errorf("StableTag(%q) = %v, want %v", tag, got, want)
		}
	}
}

func TestCompareTagsOrdersBySemverNotLexically(t *testing.T) {
	cases := []struct {
		a, b string
		want int
	}{
		{"v1.2.3", "v1.10.0", -1},
		{"v2.0.0", "v1.9.9", 1},
		{"v1.2.3", "v1.2.3", 0},
		{"v1.2.3", "1.2.3", 0},
		{"v0.0.1", "v0.0.1", 0},
		{"v1.2", "v1.2.0", -1},
		{"v0.1.0", "development", 1},
		{"v0.1.0", "wip-branch", 1},
		{"sha-12345678", "v0.1.0", -1},
	}
	for _, c := range cases {
		if got := CompareTags(c.a, c.b); got != c.want {
			t.Errorf("CompareTags(%q, %q) = %d, want %d", c.a, c.b, got, c.want)
		}
	}
}

func TestRunTerminalStates(t *testing.T) {
	terminal := []State{StateSucceeded, StateRolledBack, StateFailed}
	for _, state := range terminal {
		if !(Run{State: state}).Terminal() {
			t.Errorf("Run{%q}.Terminal() = false, want true", state)
		}
	}
	for _, state := range []State{StateIdle, StateChecking, StatePulling, StateBackingUp, StateRestarting} {
		if (Run{State: state}).Terminal() {
			t.Errorf("Run{%q}.Terminal() = true, want false", state)
		}
	}
}
