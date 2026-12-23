package diff

import (
	"strings"
	"testing"
)

// TestInlineDiffMarksChangeAtEitherEnd checks that a changed pair is compared word by word when
// what the lines share is at their end, their start or both, and not when they share little.
func TestInlineDiffMarksChangeAtEitherEnd(t *testing.T) {
	for _, tc := range []struct {
		old, new string
		marked   bool
	}{
		{"return total, nil", "return count, nil", true},
		{"x := compute(alpha, beta)", "result := compute(alpha, beta)", true},
		{"total(alpha, beta)", "total(alpha, gamma)", true},
		{"aa", "aaa", true},
		{"import os", "x = 1", false},
	} {
		d := Text("f", tc.old+"\n", tc.new+"\n", Options{Inline: true})
		if got := len(d.Hunks[0].Lines[0].Segs) > 0; got != tc.marked {
			t.Errorf("%q to %q: word marks = %v, want %v", tc.old, tc.new, got, tc.marked)
		}
	}
}

func TestInlineDiffRendersRowsAndPath(t *testing.T) {
	oldText := "apple\nbanana pie\ncherry\n"
	newText := "apple\nbanana split\ncherry\n"

	d := Text("food.txt", oldText, newText, Options{Inline: true, Context: 1, MaxLines: 5})
	if d.Empty() {
		t.Fatal("expected non-empty diff")
	}

	rows := d.Render(func(s string, style SegmentStyle) string {
		return s
	})
	if len(rows) == 0 {
		t.Fatal("expected rendered rows")
	}

	plain := d.Plain()
	if !strings.Contains(plain, "food.txt") {
		t.Fatalf("plain output missing path: %s", plain)
	}
}
