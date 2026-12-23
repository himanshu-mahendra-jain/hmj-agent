package agent

import (
	"context"
	"encoding/json/v2"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"hmj-agent/v2/internal/chat"
	"hmj-agent/v2/internal/session"
	"hmj-agent/v2/internal/terminal/theme"
	"hmj-agent/v2/internal/tools"
)

// writeCallArgs returns the JSON arguments of a write_file call.
func writeCallArgs(t *testing.T, path, content string) string {
	t.Helper()
	b, err := json.Marshal(map[string]any{"path": path, "content": content})
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// writeCallOutput returns what the transcript shows for a write_file call, printed as it is
// before the tool runs.
func writeCallOutput(t *testing.T, path, content string) string {
	t.Helper()
	theme.SetEnabled(false)
	return captureOutput(t, func() { printExpandedToolCall("write_file", writeCallArgs(t, path, content)) })
}

// TestWriteCallShowsLinesWithHunkMarkers checks that a line of the file that contains "@@" is
// shown, while the diff's own "@@ -1,2 +1,2 @@" headers are not.
func TestWriteCallShowsLinesWithHunkMarkers(t *testing.T) {
	path := filepath.Join(t.TempDir(), "query.sql")
	if err := os.WriteFile(path, []byte("SELECT @@VERSION\nGO\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	out := writeCallOutput(t, path, "SELECT @@SERVERNAME\nGO\n")
	for _, want := range []string{"- SELECT @@VERSION", "+ SELECT @@SERVERNAME"} {
		if !strings.Contains(out, want) {
			t.Errorf("no %q in:\n%s", want, out)
		}
	}
	if strings.Contains(out, "@@ -") {
		t.Errorf("shows a hunk header:\n%s", out)
	}
}

// TestWriteCallShowsAFinalNewlineChange checks that a write that only adds the newline at the end
// of the file is shown as that, not as no change.
func TestWriteCallShowsAFinalNewlineChange(t *testing.T) {
	path := filepath.Join(t.TempDir(), "a.txt")
	if err := os.WriteFile(path, []byte("one"), 0o644); err != nil {
		t.Fatal(err)
	}
	out := writeCallOutput(t, path, "one\n")
	if !strings.Contains(out, "newline only") || !strings.Contains(out, "Newline added at end of file") || strings.Contains(out, "no change") {
		t.Errorf("a newline added at the end is shown as:\n%s", out)
	}
}

// TestWriteCallShowsTheDiffOfAnOverwrite checks that overwriting a file shows the lines removed
// and added against its current content, and leaves unchanged lines as context.
func TestWriteCallShowsTheDiffOfAnOverwrite(t *testing.T) {
	path := filepath.Join(t.TempDir(), "fruits.txt")
	if err := os.WriteFile(path, []byte("Apple\nBanana\nOrange\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	out := writeCallOutput(t, path, "Blueberry\nBanana\nPlum\n")
	for _, want := range []string{"write_file: " + path + " (22 bytes)", "+2 / -2 lines", "- Apple", "+ Blueberry", "  Banana", "- Orange", "+ Plum"} {
		if !strings.Contains(out, want) {
			t.Errorf("no %q in:\n%s", want, out)
		}
	}
	if strings.Contains(out, "- Banana") || strings.Contains(out, "+ Banana") {
		t.Errorf("an unchanged line is shown as changed:\n%s", out)
	}
}

// TestWriteCallShowsANewFileAsAdded checks that a write_file call creating a file shows every
// line as added, the last one included when it has no line break.
func TestWriteCallShowsANewFileAsAdded(t *testing.T) {
	path := filepath.Join(t.TempDir(), "sub", "new.txt")
	out := writeCallOutput(t, path, "one\ntwo")
	for _, want := range []string{"+2 lines", "1 + one", "2 + two"} {
		if !strings.Contains(out, want) {
			t.Errorf("no %q in:\n%s", want, out)
		}
	}
	if strings.Contains(out, " - ") {
		t.Errorf("a new file shows removed lines:\n%s", out)
	}
}

// TestWriteCallSaysWhenNothingChanges checks that writing a file's own content shows a note in
// place of an empty diff.
func TestWriteCallSaysWhenNothingChanges(t *testing.T) {
	path := filepath.Join(t.TempDir(), "same.txt")
	if err := os.WriteFile(path, []byte("same\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	out := writeCallOutput(t, path, "same\n")
	if !strings.Contains(out, "[no change: the file already has this content]") {
		t.Errorf("no unchanged note in:\n%s", out)
	}
}

// TestWriteCallShowsNoDiffForALargeFile checks that a file over write_file's size limit is not read
// for a diff.
func TestWriteCallShowsNoDiffForALargeFile(t *testing.T) {
	path := filepath.Join(t.TempDir(), "big.txt")
	f, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := f.Truncate(11 * 1024 * 1024); err != nil {
		t.Fatal(err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
	out := writeCallOutput(t, path, "small\n")
	if strings.Contains(out, "lines") || strings.Contains(out, "+ small") {
		t.Errorf("a diff is shown for a file over the limit:\n%s", out)
	}
}

// TestResumedWriteCallShowsNoDiff checks that a write_file call in a resumed transcript shows its
// call line only: the file already has what the call wrote, so a diff against it would be wrong.
func TestResumedWriteCallShowsNoDiff(t *testing.T) {
	theme.SetEnabled(false)
	path := filepath.Join(t.TempDir(), "fruits.txt")
	if err := os.WriteFile(path, []byte("Plum\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	conv := &session.Conversation{Messages: []chat.Message{
		{Role: "user", Content: "replace the fruits"},
		{Role: "assistant", ToolCalls: []chat.ToolCall{{ID: "w1", Type: "function", Function: chat.ToolCallFunction{
			Name: "write_file", Arguments: writeCallArgs(t, path, "Plum\n"),
		}}}},
		{Role: "tool", ToolCallID: "w1", Content: "wrote 5 bytes to " + path},
	}}
	out := captureOutput(t, func() { PrintConversationHistory(conv) })
	if !strings.Contains(out, "write_file: "+path+" (5 bytes)") {
		t.Errorf("no call line in:\n%s", out)
	}
	if strings.Contains(out, "no change") || strings.Contains(out, "+ Plum") {
		t.Errorf("a resumed write_file call shows a diff against the file as it is now:\n%s", out)
	}
}

// TestCallWithoutItsNewTextShowsNoChange checks that a write_file or edit_file call that leaves out
// the new text, which the tool refuses, is not shown as removing the old one.
func TestCallWithoutItsNewTextShowsNoChange(t *testing.T) {
	theme.SetEnabled(false)
	path := filepath.Join(t.TempDir(), "notes.txt")
	if err := os.WriteFile(path, []byte("keep this\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	for tool, args := range map[string]string{
		"write_file": `{"path":"` + path + `"}`,
		"edit_file":  `{"path":"` + path + `","old_string":"keep this"}`,
	} {
		if out := captureOutput(t, func() { printExpandedToolCall(tool, args) }); strings.Contains(out, "keep this") {
			t.Errorf("%s shows a change that will not be made:\n%s", tool, out)
		}
	}
	list := `{"path":"` + path + `","edits":[{"old_string":"keep this","new_string":null}]}`
	if out := captureOutput(t, func() { printExpandedToolCall("edit_file", list) }); strings.Contains(out, "keep this") {
		t.Errorf("an edits list shows a change that will not be made:\n%s", out)
	}
}

// TestHaltBeforeAToolRunsLeavesTheFile checks that a write_file call halted while its diff is
// printed does not run, and that the model is told so.
func TestHaltBeforeAToolRunsLeavesTheFile(t *testing.T) {
	path := filepath.Join(t.TempDir(), "notes.txt")
	if err := os.WriteFile(path, []byte("old\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	r := NewRunnerWithTools(nil, []tools.Tool{&tools.WriteFileTool{}})
	tc := chat.ToolCall{ID: "call_1", Function: chat.ToolCallFunction{Name: "write_file", Arguments: writeCallArgs(t, path, "new\n")}}
	ctx, halt := context.WithCancel(context.Background())
	halt()
	var output string
	captureOutput(t, func() { output, _, _ = r.runTool(ctx, tc, nil) })
	if output != session.CancelledToolResult {
		t.Errorf("result = %q, want %q", output, session.CancelledToolResult)
	}
	if data, err := os.ReadFile(path); err != nil || string(data) != "old\n" {
		t.Errorf("the file has %q, %v after the halt, want its old content", data, err)
	}
}

// TestResumedCallsWithTheSameIDKeepTheirOwnFiles checks that calls of two steps with one ID, as
// when the provider sends none, are each shown with their own arguments, and that one without a
// result is shown although an earlier call with its ID has one.
func TestResumedCallsWithTheSameIDKeepTheirOwnFiles(t *testing.T) {
	theme.SetEnabled(false)
	dir := t.TempDir()
	sm := session.LoadSessionManager(dir, mockModel)
	conv := sm.Active()
	conv.Messages = append(conv.Messages, chat.Message{Role: "user", Content: "write them"})
	for _, name := range []string{"first.txt", "second.txt", "third.txt"} {
		conv.Messages = append(conv.Messages, chat.Message{Role: "assistant", ToolCalls: []chat.ToolCall{{
			ID: "call_1", Type: "function", Function: chat.ToolCallFunction{Name: "write_file", Arguments: writeCallArgs(t, name, "x")},
		}}})
		if name != "third.txt" {
			conv.Messages = append(conv.Messages, chat.Message{Role: "tool", ToolCallID: "call_1", Content: "wrote 1 bytes to " + name})
		}
	}
	if err := sm.Save(); err != nil {
		t.Fatal(err)
	}
	if err := sm.Close(); err != nil {
		t.Fatal(err)
	}
	for _, c := range []*session.Conversation{conv, session.LoadSessionManager(dir, mockModel).Active()} {
		out := captureOutput(t, func() { PrintConversationHistory(c) })
		at := -1
		for _, name := range []string{"first.txt", "second.txt", "third.txt"} {
			call := "write_file: " + name
			if i := strings.Index(out, call); strings.Count(out, call) != 1 || i < at {
				t.Errorf("%q is not shown once, in order:\n%s", call, out)
			} else {
				at = i
			}
		}
	}
}
