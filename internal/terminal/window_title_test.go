package terminal

import "testing"

// TestWindowTitleSequence checks the title for each state, for an unknown directory, and
// that a name cannot end the sequence early or add one of its own.
func TestWindowTitleSequence(t *testing.T) {
	tests := []struct {
		working bool
		name    string
		want    string
	}{
		{false, "project", "\x1b]0;✅ hmj: project\x07"},
		{true, "project", "\x1b]0;⏳ hmj: project\x07"},
		{false, "", "\x1b]0;✅ hmj\x07"},
		{false, "a\x07b\x1b]0;evil\x07\nc", "\x1b]0;✅ hmj: ab]0;evilc\x07"},
		{true, "日本語 dir", "\x1b]0;⏳ hmj: 日本語 dir\x07"},
	}
	for _, tt := range tests {
		if got := windowTitle(tt.working, tt.name); got != tt.want {
			t.Errorf("windowTitle(%v, %q) = %q, want %q", tt.working, tt.name, got, tt.want)
		}
	}
}

// TestWindowTitleNotWrittenToAPipe checks that nothing is written, and nothing is recorded as
// saved, when standard output is not a terminal, as it is under go test.
func TestWindowTitleNotWrittenToAPipe(t *testing.T) {
	out := captureStdout(t, func() {
		SetWindowTitle(true, "project")
		RestoreWindowTitle()
	})
	if out != "" {
		t.Errorf("wrote %q to a pipe", out)
	}
	if titleSaved {
		t.Error("the title is recorded as saved")
	}
}
