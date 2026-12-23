package agent

import (
	"context"
	"errors"
	"strings"
	"testing"

	"hmj-agent/v2/internal/chat"
	"hmj-agent/v2/internal/session"
	"hmj-agent/v2/internal/tools"
)

// failingTool fails every call with a fixed error.
type failingTool struct{ name string }

func (f failingTool) Name() string                                    { return f.name }
func (f failingTool) Definition() chat.ToolDefinition                 { return chat.ToolDefinition{} }
func (f failingTool) Execute(context.Context, string) (string, error) { return "", errors.New("boom") }

// A compiler prints "error: ..." first and a log file may start with it. Such output is the
// tool's result, so it is shown as output and not marked as a failure of the tool.
func TestOutputBeginningWithErrorIsNotAToolFailure(t *testing.T) {
	const compilerOutput = "error: expected `;`\n --> src/main.rs:2:5\nexit status 101"
	tc := chat.ToolCall{ID: "c1", Function: chat.ToolCallFunction{Name: "run_command", Arguments: `{"command":"cargo build"}`}}
	r := &Runner{Tools: map[string]tools.Tool{"run_command": outputTool{"run_command", compilerOutput}}}

	var out string
	var failed bool
	stderr := captureStderr(t, func() {
		out = captureOutput(t, func() { _, _, failed = r.runTool(context.Background(), tc, nil) })
	})
	if failed {
		t.Error("the command's output was marked as a failure of the tool")
	}
	if stderr != "" || !strings.Contains(out, "src/main.rs:2:5") {
		t.Errorf("stdout %q, stderr %q; want the output on stdout", out, stderr)
	}

	// A quiet tool keeps its one-line summary for such a file, instead of printing the file.
	tc = chat.ToolCall{ID: "c2", Function: chat.ToolCallFunction{Name: "read_file", Arguments: `{"path":"app.log"}`}}
	r = &Runner{Tools: map[string]tools.Tool{"read_file": outputTool{"read_file", "error: disk quota exceeded\n12:00 retrying"}}}
	stderr = captureStderr(t, func() {
		out = captureOutput(t, func() { _, _, failed = r.runTool(context.Background(), tc, nil) })
	})
	if failed || stderr != "" || strings.Contains(out, "retrying") || !strings.Contains(out, "read_file: app.log") {
		t.Errorf("failed %v, stdout %q, stderr %q; want the call's summary line only", failed, out, stderr)
	}
}

// TestAToolFailureIsMarkedAndShownOnStderr checks the other side: an error the tool returned
// is marked, and printed whole on stderr.
func TestAToolFailureIsMarkedAndShownOnStderr(t *testing.T) {
	tc := chat.ToolCall{ID: "c1", Function: chat.ToolCallFunction{Name: "read_file", Arguments: `{"path":"gone.go"}`}}
	r := &Runner{Tools: map[string]tools.Tool{"read_file": failingTool{"read_file"}}}
	var text string
	var failed bool
	stderr := captureStderr(t, func() {
		captureOutput(t, func() { text, _, failed = r.runTool(context.Background(), tc, nil) })
	})
	if !failed || text != "error: boom" || !strings.Contains(stderr, "error: boom") {
		t.Errorf("failed %v, text %q, stderr %q; want the error marked and on stderr", failed, text, stderr)
	}
}

// TestResumedConversationShowsFailuresByTheirFlag checks that the history of a resumed
// conversation tells a failure from output by the saved flag, as the turn did.
func TestResumedConversationShowsFailuresByTheirFlag(t *testing.T) {
	call := func(id string) chat.ToolCall {
		return chat.ToolCall{ID: id, Function: chat.ToolCallFunction{Name: "run_command", Arguments: `{"command":"make"}`}}
	}
	conv := &session.Conversation{Messages: []chat.Message{
		{Role: "user", Content: "build"},
		{Role: "assistant", ToolCalls: []chat.ToolCall{call("c1"), call("c2")}},
		{Role: "tool", ToolCallID: "c1", Content: "error: linker failed\nexit status 1"},
		{Role: "tool", ToolCallID: "c2", Content: "error: command not found", IsError: true},
	}}
	var out string
	stderr := captureStderr(t, func() {
		out = captureOutput(t, func() { PrintConversationHistory(conv) })
	})
	if !strings.Contains(out, "linker failed") || strings.Contains(stderr, "linker failed") {
		t.Errorf("output beginning with error: was shown as a failure: stdout %q, stderr %q", out, stderr)
	}
	if !strings.Contains(stderr, "command not found") {
		t.Errorf("stderr %q; want the marked failure", stderr)
	}
}
