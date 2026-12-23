package session

import (
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"golang.org/x/sys/unix"

	"hmj-agent/v2/internal/config"
)

// captureStderr returns what fn writes to os.Stderr.
func captureStderr(t *testing.T, fn func()) string {
	t.Helper()
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	old := os.Stderr
	os.Stderr = w
	out := make(chan string)
	go func() {
		b, _ := io.ReadAll(r)
		out <- string(b)
	}()
	fn()
	os.Stderr = old
	w.Close()
	return <-out
}

// writeSessionDir writes a session directory in a new temporary directory and returns it:
// state.json, when state is not empty, and each conversation as conversations/<id>.json.
func writeSessionDir(t *testing.T, state string, conversations map[string]string) string {
	t.Helper()
	dir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(dir, "conversations"), 0o700); err != nil {
		t.Fatal(err)
	}
	if state != "" {
		if err := os.WriteFile(filepath.Join(dir, "state.json"), []byte(state), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	for id, conv := range conversations {
		if err := os.WriteFile(filepath.Join(dir, "conversations", id+".json"), []byte(conv), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

// skipAsRoot skips tests that rely on permission bits, which root ignores.
func skipAsRoot(t *testing.T) {
	t.Helper()
	if os.Geteuid() == 0 {
		t.Skip("permission bits do not apply to root")
	}
}

var testModel = config.ModelRef{Provider: "p", Model: "m"}

// TestLoadSessionManagerDropsIDsThatAreNotOnePathElement checks that conversation files whose
// name gives an ID of "", "." or "..", and the temporary files writes leave, are not loaded: such
// an ID's scratch directory would lie outside the scratch root, and deleting the conversation
// would remove it.
func TestLoadSessionManagerDropsIDsThatAreNotOnePathElement(t *testing.T) {
	dir := writeSessionDir(t, `{"activeId":".."}`, map[string]string{
		"": `{"name":"empty"}`, ".": `{"name":"dot"}`, "..": `{"name":"parent"}`,
		".ok.json.tmp1": `{"name":"temporary"}`, "ok": `{"name":"kept"}`,
	})
	outside := filepath.Join(dir, "keep-me")
	if err := os.Mkdir(outside, 0o700); err != nil {
		t.Fatal(err)
	}
	sm := LoadSessionManager(dir, testModel)
	list := sm.List()
	if len(list) != 1 || list[0].Name != "kept" || sm.Active().Name != "kept" {
		t.Fatalf("loaded %d conversations, active %q; want only the one named ok", len(list), sm.Active().Name)
	}
	if got := filepath.Dir(list[0].ScratchDir); got != filepath.Join(dir, "scratch") {
		t.Errorf("scratch directory %s is not in the scratch root", list[0].ScratchDir)
	}
	if err := sm.Delete("ok"); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(outside); err != nil {
		t.Errorf("a directory beside the scratch root went with the conversation: %v", err)
	}
}

// TestLoadSessionManagerUsesTheKeyAsID checks that a conversation whose stored id is missing
// or differs from its file name can still be resumed, renamed and deleted by the file name,
// which the active ID uses.
func TestLoadSessionManagerUsesTheKeyAsID(t *testing.T) {
	dir := writeSessionDir(t, `{"activeId":"1"}`, map[string]string{
		"1": `{"id":"1","name":"one","model":{"provider":"p","model":"m"}}`,
		"2": `{"id":"9","name":"two","model":{"provider":"p","model":"m"}}`,
	})
	sm := LoadSessionManager(dir, testModel)
	conv, err := sm.Resume("2")
	if err != nil {
		t.Fatal(err)
	}
	if conv.ID != "2" || sm.Active().Name != "two" {
		t.Errorf("resumed id %q, active %q; want the conversation keyed 2 to be active", conv.ID, sm.Active().Name)
	}
	if err := sm.Delete(conv.ID); err != nil {
		t.Errorf("Delete(%q): %v", conv.ID, err)
	}
}

// TestLoadSessionManagerFinishesLoadedConversations checks what loading fills in: the ID counter
// continues after the highest ID, a conversation without a model gets the default, and an
// unstarted conversation gets the system prompt.
func TestLoadSessionManagerFinishesLoadedConversations(t *testing.T) {
	t.Chdir(t.TempDir())
	dir := writeSessionDir(t, `{"activeId":"7"}`, map[string]string{
		"7": `{"id":"7","name":"started","model":{"provider":"p","model":"m"},"messages":[
			{"role":"system","content":"s"},{"role":"user","content":"run it"},{"role":"assistant","content":"done"}]}`,
		"3": `{"id":"3","name":"unstarted","messages":[{"role":"assistant","content":"hello"}]}`,
	})
	sm := LoadSessionManager(dir, config.ModelRef{Provider: "fallback", Model: "f"})

	if sm.DefaultModel != testModel {
		t.Errorf("default model = %+v, want the active conversation's model", sm.DefaultModel)
	}
	unstarted := sm.Conversations["3"]
	if unstarted.Model.Model != "f" {
		t.Errorf("model of a conversation saved without one = %+v, want the default", unstarted.Model)
	}
	if unstarted.Messages[0].Role != "system" || unstarted.Messages[0].Content != CurrentSystemPrompt() || unstarted.Messages[1].Content != "hello" {
		t.Errorf("unstarted conversation messages = %+v, want the system prompt inserted first", unstarted.Messages)
	}
	if c := newConversation(t, sm, "next"); c.ID != "8" {
		t.Errorf("next ID = %s, want 8 (after the highest loaded ID)", c.ID)
	}
}

// TestLoadSessionManagerUnreadableFiles checks that a conversation file that cannot be read is
// passed over, and a corrupt one that cannot be moved aside is reported, while hmj starts with a
// fresh conversation.
func TestLoadSessionManagerUnreadableFiles(t *testing.T) {
	t.Run("conversation file is a directory", func(t *testing.T) {
		dir := writeSessionDir(t, "", nil)
		if err := os.Mkdir(filepath.Join(dir, "conversations", "1.json"), 0o700); err != nil {
			t.Fatal(err)
		}
		sm := LoadSessionManager(dir, testModel)
		if len(sm.List()) != 1 || sm.Active().Name != "default" || sm.ActiveID != "2" {
			t.Errorf("want one fresh default conversation with ID 2, got %d, active %s", len(sm.List()), sm.ActiveID)
		}
	})
	t.Run("corrupt file in a read-only directory", func(t *testing.T) {
		skipAsRoot(t)
		dir := writeSessionDir(t, "", map[string]string{"1": "{not json"})
		convDir := filepath.Join(dir, "conversations")
		if err := os.Chmod(convDir, 0o500); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { os.Chmod(convDir, 0o700) })
		var sm *SessionManager
		out := captureStderr(t, func() { sm = LoadSessionManager(dir, testModel) })
		if !strings.Contains(out, "could not be moved aside") || !strings.Contains(out, "Reason:") {
			t.Errorf("stderr = %q", out)
		}
		if sm.Active().Name != "default" {
			t.Errorf("active = %q, want a fresh default", sm.Active().Name)
		}
		if data, _ := os.ReadFile(filepath.Join(convDir, "1.json")); string(data) != "{not json" {
			t.Errorf("the damaged file was changed: %q", data)
		}
	})
}

// TestSaveFailures checks that Save reports a conversation it cannot write and leaves no
// temporary file behind.
func TestSaveFailures(t *testing.T) {
	t.Run("directory cannot be created", func(t *testing.T) {
		blocker := filepath.Join(t.TempDir(), "file")
		if err := os.WriteFile(blocker, nil, 0o600); err != nil {
			t.Fatal(err)
		}
		sm := LoadSessionManager(filepath.Join(blocker, "sessions"), testModel)
		if err := sm.Save(); err == nil {
			t.Error("Save succeeded under a regular file")
		}
	})
	t.Run("directory is read-only", func(t *testing.T) {
		skipAsRoot(t)
		dir := t.TempDir()
		sm := LoadSessionManager(dir, testModel)
		convDir := filepath.Join(dir, "conversations")
		if err := os.Chmod(convDir, 0o500); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { os.Chmod(convDir, 0o700) })
		if err := sm.Save(); !errors.Is(err, os.ErrPermission) {
			t.Errorf("Save = %v, want a permission error", err)
		}
		if temps, _ := filepath.Glob(filepath.Join(convDir, ".*")); len(temps) > 0 {
			t.Errorf("temporary files left behind: %v", temps)
		}
	})
	t.Run("no storage path", func(t *testing.T) {
		if err := LoadSessionManager("", testModel).Save(); err != nil {
			t.Errorf("Save without a path = %v, want nil", err)
		}
	})
}

// TestActiveFallsBack checks that Active repairs a dangling active ID: the first ordered
// conversation becomes active, or a default one is created when there are none.
func TestActiveFallsBack(t *testing.T) {
	sm := LoadSessionManager("", testModel)
	first := sm.ActiveID
	newConversation(t, sm, "second")
	sm.ActiveID = "ghost"
	if got := sm.Active(); got.ID != first || sm.ActiveID != first {
		t.Errorf("Active = %s, want the first ordered conversation %s", got.ID, first)
	}

	empty := &SessionManager{Conversations: map[string]*Conversation{}, DefaultModel: testModel}
	if got := empty.Active(); got == nil || got.Name != "default" || len(empty.List()) != 1 {
		t.Errorf("Active on an empty manager = %+v, want a new default conversation", got)
	}
}

// TestResumeTakesOnlyAnID checks that Resume opens the conversation with the given ID and
// that a name, part of a name or a padded ID matches nothing.
func TestResumeTakesOnlyAnID(t *testing.T) {
	sm := LoadSessionManager("", testModel)  // 1 "default"
	newConversation(t, sm, "deploy staging") // 2
	newConversation(t, sm, "deploy prod")    // 3
	newConversation(t, sm, "3")              // 4, named like another conversation's ID
	for _, id := range []string{"3", "1", "4"} {
		conv, err := sm.Resume(id)
		if err != nil || conv.ID != id || sm.ActiveID != id {
			t.Errorf("Resume(%q) = %v, %v; want ID %s active", id, conv, err, id)
		}
	}
	for _, query := range []string{" 2 ", "DEPLOY PROD", "staging", "deploy", "default", "nothing", ""} {
		conv, err := sm.Resume(query)
		if !errors.Is(err, ErrConversationNotFound) || conv != nil || sm.ActiveID != "4" {
			t.Errorf("Resume(%q) = %v, %v with %s active; want not found and 4 still active", query, conv, err, sm.ActiveID)
		}
	}
}

// TestResumeDoesNotFallBackToListPosition checks that the ID of a deleted conversation opens
// nothing. Read as a position in the list, it would open a conversation the user did not pick.
func TestResumeDoesNotFallBackToListPosition(t *testing.T) {
	sm := LoadSessionManager("", testModel)
	newConversation(t, sm, "b")
	newConversation(t, sm, "c")
	if err := sm.Delete("2"); err != nil {
		t.Fatal(err)
	}
	// The IDs left are 1 and 3; "c" is at the second position.
	active := sm.ActiveID
	conv, err := sm.Resume("2")
	if !errors.Is(err, ErrConversationNotFound) || conv != nil || sm.ActiveID != active {
		t.Errorf("Resume(2) = %v, %v with %s active; want not found and %s still active", conv, err, sm.ActiveID, active)
	}
}

// TestGenerateConversationTitleEdges checks titles for blank prompts and prompts that are
// only Markdown punctuation.
func TestGenerateConversationTitleEdges(t *testing.T) {
	cases := map[string]string{
		"   ":              "New conversation",
		"###":              "###",
		"## Fix the build": "Fix the build",
	}
	for prompt, want := range cases {
		if got := GenerateConversationTitle(prompt); got != want {
			t.Errorf("GenerateConversationTitle(%q) = %q, want %q", prompt, got, want)
		}
	}
}

// TestLoadSystemPromptSkipsUnusableGuidelines checks that an empty guideline file, or one over
// 1MB, is passed over for the next candidate.
func TestLoadSystemPromptSkipsUnusableGuidelines(t *testing.T) {
	cases := []struct {
		name   string
		agents string
	}{
		{"empty AGENTS.md", "  \n\n"},
		{"AGENTS.md over 1MB", strings.Repeat("xxxx\n", 1<<18)},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			os.WriteFile(filepath.Join(dir, "AGENTS.md"), []byte(tc.agents), 0o644)
			os.WriteFile(filepath.Join(dir, "README.md"), []byte("readme rules"), 0o644)
			got := LoadSystemPrompt(dir)
			if !strings.Contains(got, "(README.md)") || !strings.Contains(got, "readme rules") || strings.Contains(got, "xxxx") {
				t.Errorf("prompt does not fall back to README.md: %q", got[len(DefaultSystemPrompt):])
			}
		})
	}
	t.Run("AGENTS.md is a named pipe", func(t *testing.T) {
		dir := t.TempDir()
		if err := unix.Mkfifo(filepath.Join(dir, "AGENTS.md"), 0o600); err != nil {
			t.Fatal(err)
		}
		os.WriteFile(filepath.Join(dir, "README.md"), []byte("readme rules"), 0o644)
		if got := LoadSystemPrompt(dir); !strings.Contains(got, "readme rules") {
			t.Errorf("prompt does not fall back to README.md: %q", got[len(DefaultSystemPrompt):])
		}
	})
	t.Run("unreadable AGENTS.md", func(t *testing.T) {
		skipAsRoot(t)
		dir := t.TempDir()
		os.WriteFile(filepath.Join(dir, "AGENTS.md"), []byte("secret"), 0o000)
		os.WriteFile(filepath.Join(dir, "README.md"), []byte("readme rules"), 0o644)
		if got := LoadSystemPrompt(dir); !strings.Contains(got, "readme rules") {
			t.Errorf("prompt does not fall back to README.md: %q", got[len(DefaultSystemPrompt):])
		}
	})
}

// TestLatin1GuidelinesAreSentAndSaved checks that guidelines with bytes that are not UTF-8, in
// their text or in the path the prompt names, are used, with U+FFFD for those bytes, so that the
// conversation can still be saved as JSON.
func TestLatin1GuidelinesAreSentAndSaved(t *testing.T) {
	home := filepath.Join(t.TempDir(), "caf\xe9")
	t.Setenv("HOME", home)
	t.Chdir(t.TempDir())
	if err := os.MkdirAll(filepath.Join(home, ".claude"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(home, ".claude", "CLAUDE.md"), []byte("Be brief"), 0o644); err != nil {
		t.Fatal(err)
	}
	if got := ScratchPrompt(home); !utf8.ValidString(got) {
		t.Errorf("the scratch directory's text is not UTF-8: %q", got)
	}
	if err := os.WriteFile("README.md", []byte("Rules of the caf\xe9"), 0o644); err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	sm := LoadSessionManager(dir, testModel)
	if got := sm.Active().Messages[0].Content; !strings.HasSuffix(got, "Rules of the caf\uFFFD") {
		t.Errorf("system prompt ends %q", got[len(DefaultSystemPrompt):])
	}
	say(sm.Active(), "hi")
	if err := sm.Save(); err != nil {
		t.Fatal(err)
	}
	if got := saved(t, dir, sm.ActiveID); len(got) != 1 {
		t.Errorf("saved turns = %q, want one", got)
	}
}

// TestCompactedConversationTakesTheCurrentGuidelines checks when a system prompt is replaced: not
// while the turns written under it are in the conversation, but once a compaction has replaced
// them all.
func TestCompactedConversationTakesTheCurrentGuidelines(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Chdir(t.TempDir())
	write := func(rules string) {
		t.Helper()
		if err := os.WriteFile("AGENTS.md", []byte(rules), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write("the first rules")
	sm, conv, dir := savedConversation(t)
	addTurn(conv, 1)
	write("the second rules, which differ")
	sm, conv = reload(t, sm, dir)
	if !strings.HasSuffix(conv.Messages[0].Content, "the first rules") {
		t.Error("the prompt of a conversation with turns was replaced")
	}
	compactAll(t, conv, "s")
	_, conv = reload(t, sm, dir)
	if !strings.HasSuffix(conv.Messages[0].Content, "the second rules, which differ") {
		t.Error("a compacted conversation keeps the prompt of the turns that are gone")
	}
}

// TestCurrentSystemPromptInDeletedWorkingDirectory checks that a working directory removed
// from under hmj yields the default system prompt instead of an error or a stale guideline.
func TestCurrentSystemPromptInDeletedWorkingDirectory(t *testing.T) {
	t.Setenv("HOME", t.TempDir()) // The guidelines of the user who runs the test stay out.
	dir := filepath.Join(t.TempDir(), "gone")
	if err := os.Mkdir(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	os.WriteFile(filepath.Join(dir, "AGENTS.md"), []byte("rules of a deleted project"), 0o644)
	t.Chdir(dir)
	if err := os.RemoveAll(dir); err != nil {
		t.Fatal(err)
	}
	if got := CurrentSystemPrompt(); got != DefaultSystemPrompt {
		t.Errorf("prompt = %q, want the default", got[min(len(got), len(DefaultSystemPrompt)):])
	}
}

// TestLoadRemovesTempFilesLeftByAnEndedWrite checks that loading the session directory removes
// the temporary files of a write the process never finished, in the directory and among the
// conversations, and keeps a recent one, which may be another hmj's write in progress, and the
// files that are not temporary.
func TestLoadRemovesTempFilesLeftByAnEndedWrite(t *testing.T) {
	dir := writeSessionDir(t, "", map[string]string{"7": `{"id":"7","name":"kept","messages":[]}`})
	convs := filepath.Join(dir, "conversations")
	old := time.Now().Add(-2 * staleTempAge)
	write := func(path string, stale bool) {
		t.Helper()
		if err := os.WriteFile(path, nil, 0o600); err != nil {
			t.Fatal(err)
		}
		if stale {
			if err := os.Chtimes(path, old, old); err != nil {
				t.Fatal(err)
			}
		}
	}
	stale := []string{filepath.Join(convs, ".7.json.tmp615728583"), filepath.Join(dir, ".state.json.tmp42")}
	kept := []string{filepath.Join(convs, ".8.json.tmp1"), filepath.Join(convs, ".notes"), filepath.Join(convs, "7.json")}
	for _, p := range stale {
		write(p, true)
	}
	write(kept[0], false)
	write(kept[1], true)

	LoadSessionManager(dir, testModel)
	for _, p := range stale {
		if _, err := os.Stat(p); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("%s left behind: %v", filepath.Base(p), err)
		}
	}
	for _, p := range kept {
		if _, err := os.Stat(p); err != nil {
			t.Errorf("%s removed: %v", filepath.Base(p), err)
		}
	}
}
