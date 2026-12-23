package agent

import (
	"context"
	"encoding/json/v2"
	"net/http"
	"strings"
	"testing"
	"unicode/utf8"

	"hmj-agent/v2/internal/chat"
	"hmj-agent/v2/internal/session"
	"hmj-agent/v2/internal/tools"
)

// bytesTool answers with text that is not valid UTF-8.
type bytesTool struct{}

func (bytesTool) Name() string                    { return "bytes_tool" }
func (bytesTool) Definition() chat.ToolDefinition { return chat.ToolDefinition{} }
func (bytesTool) Execute(context.Context, string) (string, error) {
	return "مرحبا \xd9 end", nil
}

// TestRunToolResultIsValidUTF8 checks that bytes a tool returns that are not UTF-8 become
// U+FFFD, so the tool message can still be encoded as JSON for the request and the save.
func TestRunToolResultIsValidUTF8(t *testing.T) {
	tc := chat.ToolCall{ID: "c1", Function: chat.ToolCallFunction{Name: "bytes_tool", Arguments: "{}"}}
	r := &Runner{Tools: map[string]tools.Tool{"bytes_tool": bytesTool{}}}
	var text string
	captureOutput(t, func() { text, _, _ = r.runTool(context.Background(), tc, nil) })
	if want := "مرحبا � end"; text != want {
		t.Errorf("got %q, want %q", text, want)
	}
	if !utf8.ValidString(text) {
		t.Fatalf("result is not valid UTF-8: %q", text)
	}
	if _, err := json.Marshal(chat.Message{Role: "tool", ToolCallID: tc.ID, Content: text}); err != nil {
		t.Errorf("the tool message does not encode: %v", err)
	}
}

// TestInvalidUTF8DoesNotStopTheConversation checks that after a prompt, and an error response,
// with bytes that are not UTF-8, the conversation is saved and read back, and the next request
// reaches the provider.
func TestInvalidUTF8DoesNotStopTheConversation(t *testing.T) {
	t.Chdir(t.TempDir())
	p := newScriptedProvider(t, statusReply(http.StatusBadRequest, "caf\xe9 closed"))
	r := NewRunnerWithTools(chat.NewClient(p.config()), nil)
	r.Client.RetryConfig = chat.RetryConfig{}
	dir := t.TempDir()
	sm := session.LoadSessionManager(dir, mockModel)
	captureOutput(t, func() {
		if err := r.Run(context.Background(), sm.Active(), "prompt \xff"); err == nil {
			t.Error("the first request did not fail")
		}
	})
	if err := sm.Rename(sm.ActiveID, "name \xff"); err != nil {
		t.Fatal(err)
	}
	if err := sm.Save(); err != nil {
		t.Fatalf("the conversation cannot be saved: %v", err)
	}
	if err := sm.Close(); err != nil {
		t.Fatal(err)
	}

	conv := session.LoadSessionManager(dir, mockModel).Active()
	if n := len(conv.Messages); n != 3 || conv.Messages[1].Content != "prompt \uFFFD" || !strings.Contains(conv.Messages[2].Content, "caf\uFFFD closed") {
		t.Fatalf("read back %+v, want the prompt and the error with U+FFFD", conv.Messages)
	}
	captureOutput(t, func() {
		if err := r.Run(context.Background(), conv, "again"); err != nil {
			t.Errorf("the next request failed: %v", err)
		}
	})
	if n := len(p.Requests()); n < 2 {
		t.Errorf("%d requests reached the provider, want the next one too", n)
	}
}
