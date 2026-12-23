package session

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

// readOnlyConversations makes the conversations directory of the session directory dir read-only
// and returns the function that makes it writable again.
func readOnlyConversations(t *testing.T, dir string) (restore func()) {
	t.Helper()
	skipAsRoot(t)
	path := filepath.Join(dir, "conversations")
	if err := os.Chmod(path, 0o500); err != nil {
		t.Fatal(err)
	}
	restore = func() {
		if err := os.Chmod(path, 0o700); err != nil {
			t.Error(err)
		}
	}
	t.Cleanup(restore)
	return restore
}

// TestFailedDeleteKeepsTheConversation checks that a delete that cannot remove the conversation
// file removes nothing else, and that the active conversation stays locked.
func TestFailedDeleteKeepsTheConversation(t *testing.T) {
	sm, conv, dir := savedConversation(t)
	addTurn(conv, 1)
	compactAll(t, conv, "s")
	if err := os.MkdirAll(conv.ScratchDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := sm.Save(); err != nil {
		t.Fatal(err)
	}
	restore := readOnlyConversations(t, dir)
	if err := sm.Delete(conv.ID); err == nil {
		t.Fatal("Delete succeeded in a read-only directory")
	}
	if sm.Active() != conv {
		t.Errorf("the active conversation is %s, want %s", sm.ActiveID, conv.ID)
	}
	if _, err := os.Stat(conv.ScratchDir); err != nil {
		t.Errorf("scratch directory: %v", err)
	}
	if earlier, err := conv.EarlierMessages(); err != nil || len(earlier) != 2 {
		t.Errorf("earlier messages = %+v, %v; want the compacted turn", earlier, err)
	}

	restore()
	if other := LoadSessionManager(dir, testModel); other.ActiveID == conv.ID {
		t.Error("a second manager opened the conversation the first still has open")
	}
	if err := sm.Delete(conv.ID); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{conv.ScratchDir, conv.HistoryPath, sm.conversationPath(conv.ID)} {
		if _, err := os.Stat(path); !os.IsNotExist(err) {
			t.Errorf("%s is left after the delete: %v", path, err)
		}
	}
}

// TestNewKeepsAConversationThatCannotBeSaved checks that New and Resume leave a conversation only
// once its turns are on disk, and that it can be opened again afterwards.
func TestNewKeepsAConversationThatCannotBeSaved(t *testing.T) {
	dir := t.TempDir()
	sm := LoadSessionManager(dir, testModel)
	other := sm.Active()
	say(other, "elsewhere")
	conv := newConversation(t, sm, "")
	say(conv, "first")
	if err := sm.Save(); err != nil {
		t.Fatal(err)
	}
	say(conv, "second")

	restore := readOnlyConversations(t, dir)
	if fresh, err := sm.New(""); err == nil || !strings.Contains(err.Error(), "stays open") {
		t.Errorf("New = %v, %v; want an error that says the conversation stays open", fresh, err)
	}
	if _, err := sm.Resume(other.ID); err == nil {
		t.Error("Resume left the conversation unsaved")
	}
	if sm.Active() != conv || sm.held == nil {
		t.Fatalf("active conversation %s (locked %v), want %s with its lock", sm.ActiveID, sm.held != nil, conv.ID)
	}

	restore()
	newConversation(t, sm, "")
	if got := saved(t, dir, conv.ID); !slices.Equal(got, []string{"first", "second"}) {
		t.Errorf("saved turns = %q, want both", got)
	}
	if again, err := sm.Resume(conv.ID); err != nil || len(prompts(again.Messages)) != 2 {
		t.Errorf("Resume = %+v, %v; want the conversation with both turns", again, err)
	}
}

// TestUnsavedConversationCanBeOpenedAgain checks that a conversation whose file could never be
// created stays in memory when it is left, and is saved once that is possible.
func TestUnsavedConversationCanBeOpenedAgain(t *testing.T) {
	dir := t.TempDir()
	if err := os.Mkdir(filepath.Join(dir, "conversations"), 0o700); err != nil {
		t.Fatal(err)
	}
	restore := readOnlyConversations(t, dir)
	sm := LoadSessionManager(dir, testModel)
	conv := sm.Active()
	say(conv, "kept in memory")
	say(newConversation(t, sm, ""), "another")
	if list := sm.List(); len(list) != 2 {
		t.Fatalf("%d conversations listed, want 2", len(list))
	}
	if got, err := sm.Resume(conv.ID); err != nil || got != conv {
		t.Fatalf("Resume = %+v, %v; want the conversation in memory", got, err)
	}
	restore()
	if err := sm.Save(); err != nil {
		t.Fatal(err)
	}
	if got := saved(t, dir, conv.ID); !slices.Equal(got, []string{"kept in memory"}) {
		t.Errorf("saved turns = %q", got)
	}
}

// TestSaveAfterCloseRefusesAChangedConversation checks that a manager used again after Close does
// not write over the turns another one saved meanwhile, nor bring back a deleted conversation.
func TestSaveAfterCloseRefusesAChangedConversation(t *testing.T) {
	for _, tc := range []struct {
		name  string
		other func(t *testing.T, b *SessionManager)
		want  string
	}{
		{"changed", func(t *testing.T, b *SessionManager) {
			say(b.Active(), "b's turn")
			if err := b.Save(); err != nil {
				t.Fatal(err)
			}
		}, "changed it"},
		{"deleted", func(t *testing.T, b *SessionManager) {
			if err := b.Delete(b.ActiveID); err != nil {
				t.Fatal(err)
			}
		}, "deleted it"},
		{"untouched", func(*testing.T, *SessionManager) {}, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			a := LoadSessionManager(dir, testModel)
			conv := a.Active()
			say(conv, "a's turn")
			if err := a.Save(); err != nil {
				t.Fatal(err)
			}
			closeManager(t, a)
			b := LoadSessionManager(dir, testModel)
			if b.ActiveID != conv.ID {
				t.Fatalf("b opened %s, want %s", b.ActiveID, conv.ID)
			}
			tc.other(t, b)
			closeManager(t, b)

			err := a.Save()
			if tc.want == "" {
				if err != nil {
					t.Fatal(err)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Errorf("Save = %v, want an error with %q", err, tc.want)
			}
			if tc.want == "changed it" {
				if got := saved(t, dir, conv.ID); !slices.Equal(got, []string{"a's turn", "b's turn"}) {
					t.Errorf("saved turns = %q, want both", got)
				}
			}
			newConversation(t, a, "") // the way out that the error names
		})
	}
}

// TestPruningKeepsWhatCanBeRecovered checks that the scratch directory and compacted history of a
// conversation that cannot be loaded are kept at a start, that those of a deleted one are not,
// and that nothing is removed when the conversations cannot be listed.
func TestPruningKeepsWhatCanBeRecovered(t *testing.T) {
	skipAsRoot(t)
	dir := t.TempDir()
	past := time.Now().Add(-2 * time.Hour)
	kept := map[string]string{}
	for _, id := range []string{"1", "2", "3"} {
		sm := &SessionManager{dir: dir}
		conv := &Conversation{ID: id}
		sm.attachFiles(conv)
		for _, d := range []string{conv.ScratchDir, filepath.Dir(conv.HistoryPath)} {
			if err := os.MkdirAll(d, 0o700); err != nil {
				t.Fatal(err)
			}
		}
		if err := os.WriteFile(conv.HistoryPath, []byte("{}\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		for _, p := range []string{conv.ScratchDir, conv.HistoryPath} {
			if err := os.Chtimes(p, past, past); err != nil {
				t.Fatal(err)
			}
			kept[p] = id
		}
	}
	convDir := filepath.Join(dir, "conversations")
	if err := os.MkdirAll(convDir, 0o700); err != nil {
		t.Fatal(err)
	}
	check := func(gone string) {
		t.Helper()
		for p, id := range kept {
			if _, err := os.Stat(p); (err != nil) != (id == gone) {
				t.Errorf("%s of conversation %s: err = %v, want removed = %v", p, id, err, id == gone)
			}
		}
	}

	if err := os.Chmod(convDir, 0); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.Chmod(convDir, 0o700) })
	LoadSessionManager(dir, testModel)
	check("")

	if err := os.Chmod(convDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(convDir, "1.json"), []byte("{}"), 0); err != nil { // unreadable
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(convDir, "2.json"), []byte(`{"messages":[`), 0o600); err != nil { // damaged
		t.Fatal(err)
	}
	for range 2 { // the first start sets the damaged file aside, the second finds only that copy
		captureStderr(t, func() { closeManager(t, LoadSessionManager(dir, testModel)) })
		check("3")
	}
}
