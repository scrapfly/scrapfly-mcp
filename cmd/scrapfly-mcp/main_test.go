package main

import "testing"

func TestBrowserBasicAuthEnabled(t *testing.T) {
	cases := []struct {
		name      string
		flagValue bool
		flagSet   bool
		env       string
		want      bool
	}{
		{"default", false, false, "", false},
		{"flag on", true, true, "", true},
		{"env 1", false, false, "1", true},
		{"env true", false, false, "true", true},
		{"env True", false, false, "True", true},
		{"env 0", false, false, "0", false},
		{"env other", false, false, "yes", false},
		{"flag off wins over env", false, true, "1", false},
		{"flag on wins over env 0", true, true, "0", true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := browserBasicAuthEnabled(tc.flagValue, tc.flagSet, tc.env); got != tc.want {
				t.Errorf("browserBasicAuthEnabled(%t, %t, %q) = %t, want %t", tc.flagValue, tc.flagSet, tc.env, got, tc.want)
			}
		})
	}
}
