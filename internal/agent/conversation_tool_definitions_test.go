package agent

import (
	"context"
	"encoding/json/v2"
	"fmt"
	"net/http"
	"strings"
	"testing"

	"hmj-agent/v2/internal/chat"
	"hmj-agent/v2/internal/session"
	"hmj-agent/v2/internal/tools"
)

// describedTool is a tool named "look" with the given description, which stands for the same tool
// in different versions of hmj.
type describedTool struct{ description string }

func (d describedTool) Name() string { return "look" }

func (d describedTool) Definition() chat.ToolDefinition {
	return chat.ToolDefinition{Type: "function", Function: chat.FunctionDefinition{Name: "look", Description: d.description}}
}

func (d describedTool) Execute(context.Context, string) (string, error) { return "seen", nil }

// TestResumedConversationKeepsItsTools checks that a conversation saved by one version of hmj and
// resumed by another keeps sending the tool definitions it started with, that a compaction moves
// it to the current ones, and that a new conversation gets the current ones at once.
func TestResumedConversationKeepsItsTools(t *testing.T) {
	t.Chdir(t.TempDir())
	p := newScriptedProvider(t)
	cfg := p.config()
	runnerWith := func(description string) *Runner {
		return NewRunnerWithTools(chat.NewClient(cfg), []tools.Tool{describedTool{description}})
	}
	turn := func(r *Runner, conv *session.Conversation) string {
		t.Helper()
		var err error
		captureOutput(t, func() { err = r.Run(context.Background(), conv, "go on") })
		if err != nil {
			t.Fatal(err)
		}
		reqs := p.Requests()
		return reqs[len(reqs)-1]
	}

	// The name is set, so that no title request follows the turn.
	started := &session.Conversation{ID: "1", Name: "named", Model: mockModel}
	turn(runnerWith("OLD WORDS"), started)
	saved, err := json.Marshal(started)
	if err != nil {
		t.Fatal(err)
	}
	var resumed session.Conversation
	if err := json.Unmarshal(saved, &resumed); err != nil {
		t.Fatal(err)
	}

	current := runnerWith("NEW WORDS")
	if req := turn(current, &resumed); !strings.Contains(req, "OLD WORDS") || strings.Contains(req, "NEW WORDS") {
		t.Errorf("a resumed conversation did not keep its tools:\n%s", req)
	}

	resumed.SetPromptTokens(session.CompactAtTokens + 1)
	captureOutput(t, func() { current.StartCompaction(context.Background(), &resumed, nil).Finish() })
	if !resumed.IsCompacted() {
		t.Fatal("the conversation was not compacted")
	}
	if req := turn(current, &resumed); !strings.Contains(req, "NEW WORDS") {
		t.Errorf("a compacted conversation did not take the current tools:\n%s", req)
	}

	if req := turn(current, &session.Conversation{ID: "2", Name: "named", Model: mockModel}); !strings.Contains(req, "NEW WORDS") {
		t.Errorf("a new conversation did not get the current tools:\n%s", req)
	}
}

// TestConversationWithoutSavedToolsGoesOnWithoutItsReasoning resumes a Claude conversation saved
// without its tools, whose reasoning the API refuses, and checks that the turn succeeds, the user
// is told, the setting is saved with the conversation, and a failed background compaction keeps it.
func TestConversationWithoutSavedToolsGoesOnWithoutItsReasoning(t *testing.T) {
	t.Chdir(t.TempDir())
	refused := statusReply(http.StatusBadRequest, `{"type":"error","error":{"type":"invalid_request_error","message":"The block is bound to a different conversation."}}`)
	answer := func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprint(w, "event: content_block_delta\ndata: {\"type\":\"content_block_delta\",\"index\":0,\"delta\":{\"type\":\"text_delta\",\"text\":\"done\"}}\n\n")
		fmt.Fprint(w, "event: message_delta\ndata: {\"type\":\"message_delta\",\"delta\":{\"stop_reason\":\"end_turn\"},\"usage\":{\"output_tokens\":1}}\n\n")
	}
	p := newScriptedProvider(t, refused, answer, statusReply(http.StatusUnauthorized, `{"error":{"message":"bad key"}}`))
	cfg := p.config("anthropic")
	r := NewRunnerWithTools(chat.NewClient(cfg), []tools.Tool{describedTool{"NEW WORDS"}})
	conv := &session.Conversation{ID: "1", Name: "named", Model: mockModel, Messages: []chat.Message{
		{Role: "system", Content: "SYSTEM"},
		{Role: "user", Content: "question"},
		{Role: "assistant", Content: "answer", Blocks: []chat.Block{{Type: "thinking", Text: "t", Signature: "s"}}},
	}}

	var err error
	var out string
	told := captureStderr(t, func() {
		out = captureOutput(t, func() { err = r.Run(context.Background(), conv, "go on") })
	})
	if err != nil || !strings.Contains(out, "done") {
		t.Fatalf("Run = %v, output:\n%s", err, out)
	}
	if !strings.Contains(told, thinkingDroppedNotice) {
		t.Errorf("the user was not told:\n%s", told)
	}
	if !conv.DropInvalidThinking || len(conv.Tools) != 1 {
		t.Errorf("DropInvalidThinking = %v with %d tools, want it set and the tool saved", conv.DropInvalidThinking, len(conv.Tools))
	}

	conv.SetPromptTokens(session.CompactAtTokens + 1)
	captureOutput(t, func() { r.StartCompaction(context.Background(), conv, nil).Finish() })
	if conv.IsCompacted() || !conv.DropInvalidThinking {
		t.Errorf("after a failed compaction: compacted = %v, DropInvalidThinking = %v", conv.IsCompacted(), conv.DropInvalidThinking)
	}
	if reqs := p.Requests(); !strings.Contains(reqs[len(reqs)-1], "drop_block") {
		t.Errorf("the compaction request did not leave out invalid reasoning:\n%s", reqs[len(reqs)-1])
	}
}
