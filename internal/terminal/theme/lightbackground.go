package theme

import (
	"os"
	"strings"
)

var lightBackgroundMode bool

// SetLightBackground says whether the terminal's background is light and swaps the palette
// to match. It is exported for the --light-background flag, the config and tests.
// LIGHT_BACKGROUND=1 keeps the light palette active regardless of this setting.
func SetLightBackground(on bool) {
	lightBackgroundMode = on
	pal = selectPalette()
}

// LightBackground reports whether the palettes for a light terminal background are in use.
// hmj does not detect the background: a terminal answers the query for its colours only
// sometimes, and a wrong guess would make every line hard to read.
func LightBackground() bool {
	if lightBackgroundMode {
		return true
	}
	v := os.Getenv("LIGHT_BACKGROUND")
	return v == "1" || strings.EqualFold(v, "true")
}

// These are the 256-color palette codes of the light scheme. Each foreground has a
// contrast of at least 4.5:1 against white, the ratio WCAG asks of body text, where the
// default scheme's colours have between 1.4:1 and 3.6:1. The removed-row fill is a pink
// with blue in it, not a plain light red: next to the green fill, light red looks the same
// to a viewer who cannot tell red from green.
const (
	lBlue     = "38;5;25"  // #005faf - prompt, user label, accent, link url
	lText     = "38;5;235" // #262626 - default text, diff context, messages, args
	lGreen    = "38;5;22"  // #005f00 - added text
	lRed      = "38;5;124" // #af0000 - removed text, errors
	lYellow   = "38;5;58"  // #5f5f00 - tool calls
	lOrange   = "38;5;94"  // #875f00 - warnings
	lPurple   = "38;5;91"  // #8700af - info, title
	lThinking = "38;5;60"  // #5f5f87 - reasoning
	lMuted    = "38;5;241" // #626262 - muted hints, diff line numbers
	lFaint    = "38;5;243" // #767676 - rules, gutter separators
	lPinkBG   = "48;5;225" // #ffd7ff - removed line background
	lGreenBG  = "48;5;194" // #d7ffd7 - added line background
)

// LightPalette is the default scheme's counterpart for a light background: the same roles
// in dark colours, and diff rows on pale fills.
func LightPalette() Palette {
	return Palette{
		Title:    []string{paramBold, lPurple},
		Muted:    []string{lMuted},
		Faint:    []string{lFaint},
		Prompt:   []string{lBlue},
		User:     []string{lBlue},
		Accent:   []string{lBlue},
		Tool:     []string{lYellow},
		FilePath: []string{paramUnderline, lBlue},
		GlyphAdd: []string{lGreen},
		MarkAdd:  []string{paramBold, lGreen},
		MarkDel:  []string{paramBold, lRed},
		Text:     []string{lText},
		Added:    []string{lGreen},
		Removed:  []string{lRed},
		Info:     []string{lPurple},
		Warn:     []string{lOrange},
		Error:    []string{lRed},
		DiffRule: []string{lFaint},
		SelBG:    []string{paramReverse},

		ThinkingParam: []string{paramItalic, lThinking},

		removedBlock: []string{lRed, lPinkBG},
		addedRow:     rowStyle{bg: []string{lGreenBG}, num: []string{lMuted}, text: []string{lGreen}},
		removedRow:   rowStyle{bg: []string{lPinkBG}, num: []string{lMuted}, text: []string{lRed}},
	}
}

// LightHighContrastPalette is the high-contrast scheme for a light background. Like
// HighContrastPalette it is bold, has no background fills and underlines removed text, so
// nothing relies on hue alone. Unlike it, it names exact colours instead of the terminal's
// 16 basic ones: common terminals tune those for a dark background (xterm's green has a
// contrast of 2.2:1 against white). Each colour has at least 7:1 against white, the ratio
// WCAG asks for enhanced contrast. No yellow or orange is that dark, so tool calls and
// warnings are purple.
func LightHighContrastPalette() Palette {
	const (
		black  = "38;5;16" // #000000
		red    = "38;5;88" // #870000
		green  = "38;5;22" // #005f00
		purple = "38;5;53" // #5f005f
		blue   = "38;5;19" // #0000af
	)
	return Palette{
		Title:    []string{paramBold, black},
		Muted:    []string{black},
		Faint:    []string{black},
		Prompt:   []string{paramBold, blue},
		User:     []string{paramBold, black},
		Accent:   []string{paramBold, blue},
		Tool:     []string{paramBold, purple},
		FilePath: []string{paramBold, paramUnderline, blue},
		GlyphAdd: []string{paramBold, green},
		MarkAdd:  []string{paramBold, green},
		MarkDel:  []string{paramBold, red},
		Text:     []string{black},
		Added:    []string{paramBold, green},
		Removed:  []string{paramBold, red, paramUnderline},
		Info:     []string{paramBold, blue},
		Warn:     []string{paramBold, purple},
		Error:    []string{paramBold, red},
		DiffRule: []string{black},
		SelBG:    []string{paramReverse},

		ThinkingParam: []string{paramItalic, black},

		removedBlock: []string{paramBold, red, paramUnderline},
		addedRow:     rowStyle{num: []string{black}, body: []string{paramBold, green}, text: []string{paramBold, green}},
		removedRow:   rowStyle{num: []string{black}, body: []string{paramBold, red, paramUnderline}, text: []string{paramBold, red, paramUnderline}},
	}
}
