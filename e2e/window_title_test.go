package e2e

import (
	"strings"
	"testing"
	"time"
)

// The window title sequences as hmj writes them for a workspace directory named ws.
const (
	titleSaved    = "\x1b[22;0t"
	titleRestored = "\x1b[23;0t"
	titleReady    = "\x1b]0;✅ hmj: ws\x07"
	titleWorking  = "\x1b]0;⏳ hmj: ws\x07"
)

// expectRaw waits until hmj's raw output, escape sequences included, contains want.
func expectRaw(t *testing.T, s *session, want string) {
	t.Helper()
	deadline := time.Now().Add(s.timeout)
	for !strings.Contains(s.Raw(), want) {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %q in the raw output", want)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

// TestWindowTitleShowsWorkingAndReady checks the window title through one turn: the title
// the terminal had is saved before the first one is set, the title has the ready mark at the
// prompt, the working mark while a command runs and the ready mark again when the turn ends,
// and the saved title is put back once at exit.
func TestWindowTitleShowsWorkingAndReady(t *testing.T) {
	t.Parallel()
	p := newProvider(t)
	e := newEnv(t)
	e.WriteConfig(p.config())
	p.Queue(
		callTool("run_command", map[string]any{"command": waitCommand + "; echo finished-ok"}),
		say("All done."),
	)

	s := e.Start()
	s.ExpectPrompt()
	if raw := s.Raw(); !strings.Contains(raw, titleSaved+titleReady) {
		t.Fatalf("no saved title followed by the ready title at the first prompt, in %q", raw)
	}
	if strings.Contains(s.Raw(), titleWorking) {
		t.Fatal("the working title was set before any turn")
	}

	s.Type("run it\r")
	expectRaw(t, s, titleWorking)
	if n := strings.Count(s.Raw(), titleReady); n != 1 {
		t.Fatalf("the ready title was written %d times before the turn ended, want 1", n)
	}
	e.WriteFile("release", "")
	s.Expect("All done.")
	s.ExpectPrompt()
	if n := strings.Count(s.Raw(), titleReady); n != 2 {
		t.Errorf("the ready title was written %d times after the turn, want 2", n)
	}

	s.Quit()
	raw := s.Raw()
	if n := strings.Count(raw, titleRestored); n != 1 {
		t.Errorf("the saved title was restored %d times, want 1", n)
	}
	if n := strings.Count(raw, titleSaved); n != 1 {
		t.Errorf("the title was saved %d times, want 1", n)
	}
}

// TestWindowTitleIsLeftAloneInAccessibleMode checks that accessibility mode, which writes
// nothing but text, neither sets nor restores the window title.
func TestWindowTitleIsLeftAloneInAccessibleMode(t *testing.T) {
	t.Parallel()
	p := newProvider(t)
	e := newEnv(t)
	e.WriteConfig(p.config())
	p.Queue(say("Hello."))

	s := e.Start("--accessible")
	s.ExpectPrompt()
	s.Type("hi\r")
	s.Expect("Hello.")
	s.ExpectPrompt()
	s.Quit()
	for _, seq := range []string{"\x1b]0;", titleSaved, titleRestored} {
		if strings.Contains(s.Raw(), seq) {
			t.Errorf("accessibility mode wrote %q", seq)
		}
	}
}
