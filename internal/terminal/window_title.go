package terminal

import (
	"os"
	"strings"
	"sync"
	"unicode"

	"hmj-agent/v2/internal/terminal/theme"
)

// The window title shows whether hmj is working, so a tab in the background tells when a turn
// has ended. It starts with one of these marks. Both are emoji, which terminals draw in
// colour: an hourglass while a turn runs and a green check mark when hmj waits for input.
const (
	titleWorkingMark = "⏳"
	titleReadyMark   = "✅"
)

// These sequences are the title stack of xterm. The first saves the window title and the second
// puts the saved title back. A terminal without the stack ignores both, and the shell's next
// prompt sets its own title there.
const (
	saveTitle    = "\x1b[22;0t"
	restoreTitle = "\x1b[23;0t"
)

// titleSaved records that saveTitle was written, so that the title is put back once, however
// many of the paths that end hmj call RestoreWindowTitle.
var (
	titleMu    sync.Mutex
	titleSaved bool
)

// windowTitleEnabled reports whether to write the window title: only to a real terminal, not
// in accessibility mode, which writes nothing but text, and not on the Linux console or a dumb
// terminal, which have no title.
func windowTitleEnabled() bool {
	switch os.Getenv("TERM") {
	case "linux", "dumb":
		return false
	}
	return !theme.Accessibility() && isTerminal(os.Stdout.Fd())
}

// windowTitle returns the sequence that sets the window title to the working or the ready
// mark followed by "hmj: <name>", or by "hmj" alone when name is empty. Control characters
// are taken out of name, because one of them would end the sequence and the rest of the name
// would reach the terminal as commands.
func windowTitle(working bool, name string) string {
	mark := titleReadyMark
	if working {
		mark = titleWorkingMark
	}
	name = strings.Map(func(r rune) rune {
		if unicode.IsControl(r) {
			return -1
		}
		return r
	}, name)
	title := mark + " hmj"
	if name != "" {
		title += ": " + name
	}
	return "\x1b]0;" + title + "\x07"
}

// SetWindowTitle shows in the window title whether hmj is working, with name after it. The
// first call saves the title the terminal had.
func SetWindowTitle(working bool, name string) {
	if !windowTitleEnabled() {
		return
	}
	titleMu.Lock()
	defer titleMu.Unlock()
	seq := windowTitle(working, name)
	if !titleSaved {
		seq = saveTitle + seq
		titleSaved = true
	}
	os.Stdout.WriteString(seq)
}

// RestoreWindowTitle puts back the title that the first SetWindowTitle saved.
func RestoreWindowTitle() {
	titleMu.Lock()
	defer titleMu.Unlock()
	if !titleSaved {
		return
	}
	titleSaved = false
	os.Stdout.WriteString(restoreTitle)
}
