package apply

import (
	"strings"
	"testing"
)

func TestUnified(t *testing.T) {
	if d := Unified("f", "a\nb\nc\n", "a\nb\nc\n"); d != "" {
		t.Errorf("equal texts: %q", d)
	}
	if d := Unified("f", "a\nb\n", "a\nb"); d != "" {
		t.Errorf("trailing newline only: %q", d)
	}
	old := "1\n2\n3\n4\n5\n6\n7\n8\n9\n10\n"
	new := "1\n2\n3\n4\nX\n6\n7\n8\n9\n10\n"
	want := "--- deployed/f\n+++ draft/f\n@@\n 2\n 3\n 4\n-5\n+X\n 6\n 7\n 8\n"
	if d := Unified("f", old, new); d != want {
		t.Errorf("got\n%s\nwant\n%s", d, want)
	}
	// Far apart changes become two hunks, and the lines between them are left out.
	far := strings.Repeat("same\n", 10)
	d := Unified("f", "a\n"+far+"b\n", "A\n"+far+"B\n")
	if strings.Count(d, "@@") != 2 || strings.Count(d, "same") != 6 {
		t.Errorf("hunks:\n%s", d)
	}
}
