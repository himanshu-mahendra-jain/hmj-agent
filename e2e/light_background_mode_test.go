package e2e

import (
	"regexp"
	"testing"
)

// foregrounds256 lists the 256-color foregrounds (38;5;N) that out draws with.
func foregrounds256(out string) map[string]bool {
	used := map[string]bool{}
	for _, m := range regexp.MustCompile(`\b38;5;(\d+)`).FindAllStringSubmatch(out, -1) {
		used[m[1]] = true
	}
	return used
}

// TestLightBackgroundUsesItsOwnColors checks that --light-background draws a turn and a menu
// with none of the default palette's colors, which are too pale to read on white. A color
// written into the code past the palette would show up in both runs.
func TestLightBackgroundUsesItsOwnColors(t *testing.T) {
	t.Parallel()
	dark := foregrounds256(runStyledSession(t))
	light := foregrounds256(runStyledSession(t, "--light-background"))
	if len(dark) == 0 || len(light) == 0 {
		t.Fatalf("default run uses %d colors and the light run %d; want both to use some", len(dark), len(light))
	}
	for c := range light {
		if dark[c] {
			t.Errorf("--light-background output uses color %s of the default palette", c)
		}
	}
}
