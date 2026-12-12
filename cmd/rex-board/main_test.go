package main

import "testing"

func TestAsksForHelp(t *testing.T) {
	for _, c := range []struct {
		args []string
		want bool
	}{
		{[]string{"--help"}, true},
		{[]string{"alpha", "-h"}, true},
		{[]string{"alpha", "fix", "--prompt", "--help"}, false},
		{[]string{"--agent", "-h"}, false},
		{[]string{"alpha", "fix"}, false},
	} {
		if got := asksForHelp(c.args); got != c.want {
			t.Errorf("asksForHelp(%q) = %v", c.args, got)
		}
	}
}
