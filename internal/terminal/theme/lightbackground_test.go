package theme

import (
	"strconv"
	"strings"
	"testing"
)

func TestLightBackgroundPrecedence(t *testing.T) {
	defer SetLightBackground(false)
	defer SetEnabled(false)
	SetEnabled(true)
	t.Setenv("HIGH_CONTRAST", "")

	const darkMuted = "\x1b[38;5;109mm\x1b[0m"
	const lightMuted = "\x1b[38;5;241mm\x1b[0m"

	tests := []struct {
		name     string
		env      string
		flag     bool // SetLightBackground, as --light-background or config does
		wantOn   bool
		wantMute string
	}{
		{"default", "", false, false, darkMuted},
		{"flag", "", true, true, lightMuted},
		{"env 1", "1", false, true, lightMuted},
		{"env true", "true", false, true, lightMuted},
		{"env 0 does not enable", "0", false, false, darkMuted},
		{"env cannot be turned off by a reload", "1", false, true, lightMuted},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Setenv("LIGHT_BACKGROUND", tt.env)
			SetLightBackground(tt.flag)
			if got := LightBackground(); got != tt.wantOn {
				t.Errorf("LightBackground() = %v, want %v", got, tt.wantOn)
			}
			if got := Muted("m"); got != tt.wantMute {
				t.Errorf("Muted() = %q, want %q", got, tt.wantMute)
			}
		})
	}
}

// TestPaletteFollowsBackgroundAndContrast checks all four combinations of the two settings,
// each of which has its own palette.
func TestPaletteFollowsBackgroundAndContrast(t *testing.T) {
	defer SetLightBackground(false)
	defer SetHighContrast(false)
	defer SetEnabled(false)
	SetEnabled(true)
	t.Setenv("HIGH_CONTRAST", "")
	t.Setenv("LIGHT_BACKGROUND", "")

	for _, tc := range []struct {
		light, contrast bool
		want            string
	}{
		{false, false, "\x1b[38;5;189mt\x1b[0m"},
		{false, true, "\x1b[97mt\x1b[0m"},
		{true, false, "\x1b[38;5;235mt\x1b[0m"},
		{true, true, "\x1b[38;5;16mt\x1b[0m"},
	} {
		// Set in both orders: each setter picks the palette from both settings.
		SetLightBackground(tc.light)
		SetHighContrast(tc.contrast)
		if got := Text("t"); got != tc.want {
			t.Errorf("light=%v contrast=%v: Text = %q, want %q", tc.light, tc.contrast, got, tc.want)
		}
		SetHighContrast(tc.contrast)
		SetLightBackground(tc.light)
		if got := Text("t"); got != tc.want {
			t.Errorf("contrast=%v light=%v: Text = %q, want %q", tc.contrast, tc.light, got, tc.want)
		}
	}
}

// exactColours splits a role's codes into its foreground and background colours. It fails
// the test for a basic colour (30-37, 90-97): the terminal's theme decides what those look
// like, so their contrast against a light background cannot be known.
func exactColours(t *testing.T, role string, codes []string) (fg, bg []rgb) {
	t.Helper()
	for _, c := range codes {
		switch {
		case c == paramBold, c == paramItalic, c == paramUnderline, c == paramReverse:
		case strings.HasPrefix(c, "38;5;"), strings.HasPrefix(c, "48;5;"):
			n, err := strconv.Atoi(c[len("38;5;"):])
			if err != nil || n < 16 || n > 255 {
				t.Fatalf("%s: code %q is not a colour of the cube or the greys", role, c)
			}
			if strings.HasPrefix(c, "38") {
				fg = append(fg, xterm256(n))
			} else {
				bg = append(bg, xterm256(n))
			}
		default:
			t.Errorf("%s: code %q is neither a style nor an exact colour", role, c)
		}
	}
	return fg, bg
}

// TestLightPalettesAreReadableOnWhite checks every colour of the two light palettes against
// white, and the parts of a diff row against the row's own fill, for every kind of colour
// vision. The ratios are WCAG's: 4.5:1 for body text, 7:1 for enhanced contrast.
func TestLightPalettesAreReadableOnWhite(t *testing.T) {
	white := rgb{1, 1, 1}
	for _, tc := range []struct {
		name string
		pal  Palette
		min  float64
	}{
		{"light", LightPalette(), 4.5},
		{"light high contrast", LightHighContrastPalette(), 7},
	} {
		p := tc.pal
		// check reports a part whose one foreground colour does not reach the minimum
		// against behind.
		check := func(part string, codes []string, behind rgb) {
			t.Helper()
			fg, _ := exactColours(t, tc.name+" "+part, codes)
			if len(fg) != 1 {
				t.Errorf("%s %s: codes %v; want one foreground colour", tc.name, part, codes)
				return
			}
			for vision, m := range cvdMatrices {
				if got := contrastRatio(fg[0].simulate(m), behind.simulate(m)); got < tc.min {
					t.Errorf("%s %s, %s: contrast %.2f:1, want at least %.1f:1", tc.name, part, vision, got, tc.min)
				}
			}
		}
		// fill is the one background colour in codes, or white when they have none.
		fill := func(part string, codes []string) rgb {
			t.Helper()
			if _, bg := exactColours(t, tc.name+" "+part, codes); len(bg) == 1 {
				return bg[0]
			}
			return white
		}

		for role, codes := range map[string][]string{
			"Title": p.Title, "Muted": p.Muted, "Faint": p.Faint, "Prompt": p.Prompt, "User": p.User,
			"Accent": p.Accent, "Tool": p.Tool, "FilePath": p.FilePath, "GlyphAdd": p.GlyphAdd,
			"MarkAdd": p.MarkAdd, "MarkDel": p.MarkDel, "Text": p.Text, "Added": p.Added,
			"Removed": p.Removed, "Info": p.Info, "Warn": p.Warn, "Error": p.Error,
			"DiffRule": p.DiffRule, "ThinkingParam": p.ThinkingParam,
		} {
			check(role, codes, white)
		}
		for name, r := range map[string]struct {
			row  rowStyle
			mark []string
		}{"added row": {p.addedRow, p.MarkAdd}, "removed row": {p.removedRow, p.MarkDel}} {
			behind := fill(name, r.row.bg)
			check(name+" number", r.row.num, behind)
			check(name+" marker", r.mark, behind)
			check(name+" text", r.row.text, behind)
		}
		check("removedBlock", p.removedBlock, fill("removedBlock", p.removedBlock))
	}
}

// The default palette is the reason the light one exists: its text has a contrast of 1.4:1
// against white. This pins that the check above tells the two apart.
func TestDefaultPaletteIsNotReadableOnWhite(t *testing.T) {
	fg, _ := exactColours(t, "default Text", DefaultPalette().Text)
	if len(fg) != 1 || contrastRatio(fg[0], rgb{1, 1, 1}) >= 4.5 {
		t.Errorf("the default text colour %v reads on white, so the contrast check proves nothing", DefaultPalette().Text)
	}
}

// As in the default palette, added and removed rows must differ by more than the hue of
// their text: by their fills in the light palette, and by bold markers and underlined
// removed text in the high-contrast one, which has no fills.
func TestLightDiffRowsDifferWithoutHue(t *testing.T) {
	p := LightPalette()
	addedBG := xterm256(colorIndex(t, p.addedRow.bg, "48;5;"))
	removedBG := xterm256(colorIndex(t, p.removedRow.bg, "48;5;"))
	for vision, m := range cvdMatrices {
		if d := deltaE(addedBG.simulate(m), removedBG.simulate(m)); d < 10 {
			t.Errorf("%s: added and removed row backgrounds differ by ΔE %.1f, want at least 10", vision, d)
		}
	}
	for _, pal := range []Palette{LightPalette(), LightHighContrastPalette()} {
		if !strings.Contains(strings.Join(pal.MarkAdd, ";"), paramBold) || !strings.Contains(strings.Join(pal.MarkDel, ";"), paramBold) {
			t.Error("diff markers are not bold")
		}
	}
}

func TestLightHighContrastKeepsTheNonColourCues(t *testing.T) {
	p := LightHighContrastPalette()
	if !strings.Contains(strings.Join(p.Error, ";"), paramBold) {
		t.Errorf("errors must be bold, got %v", p.Error)
	}
	if !strings.Contains(strings.Join(p.Removed, ";"), paramUnderline) {
		t.Errorf("removed text must be underlined, got %v", p.Removed)
	}
	if len(p.addedRow.bg) != 0 || len(p.removedRow.bg) != 0 {
		t.Errorf("high-contrast rows must not use background fills: %v / %v", p.addedRow.bg, p.removedRow.bg)
	}
}
