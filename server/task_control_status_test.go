package server

import "testing"

func TestPersistedControlStatus(t *testing.T) {
	cases := []struct {
		action, current, want string
		ok                    bool
	}{
		{"pause", "created", "paused", true},
		{"pause", "running", "paused", true},
		{"pause", "queued", "paused", true},
		{"pause", "done", "", false},
		{"pause", "failed", "", false},
		{"pause", "timeout", "", false},
		{"resume", "paused", "running", true},
		{"resume", "created", "running", true},
		{"resume", "running", "running", true},
		{"resume", "done", "", false},
		{"resume", "failed", "", false},
		{"resume", "timeout", "", false},
		{"resume_planning", "running", "", false},
		{"nope", "running", "", false},
	}
	for _, tc := range cases {
		got, ok := persistedControlStatus(tc.action, tc.current)
		if ok != tc.ok || got != tc.want {
			t.Fatalf("%s/%s: got (%q,%v), want (%q,%v)", tc.action, tc.current, got, ok, tc.want, tc.ok)
		}
	}
}
