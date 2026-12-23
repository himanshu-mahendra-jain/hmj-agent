package chat

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"hmj-agent/v2/internal/config"
)

// TestPortableCompactionsSendsTheSummaryAsText checks that a compaction a protocol cannot send as
// it is reaches the model as a user message with the summary, then the acknowledgement, and that
// one only another provider can read is replaced by a notice.
func TestPortableCompactionsSendsTheSummaryAsText(t *testing.T) {
	history := []Message{
		{Role: "system", Content: "sys"},
		{Role: "assistant", Blocks: []Block{{Type: BlockSummary, Text: "the summary"}}},
		{Role: "user", Content: "next"},
	}
	got := portableCompactions(history, BlockAnthropicCompaction)
	if len(got) != 4 || got[1].Role != "user" || got[1].Content != SummaryPrefix+"\nthe summary" ||
		got[2].Role != "assistant" || got[2].Content != SummaryAck || got[3].Content != "next" {
		t.Fatalf("portable history = %+v", got)
	}
	if history[1].CompactionBlock() == nil {
		t.Error("the conversation's own messages were changed")
	}

	encrypted := []Message{{Role: "assistant", Blocks: []Block{{Type: BlockResponsesCompaction, Data: `[{"type":"compaction"}]`}}}}
	if got := portableCompactions(encrypted, ""); !strings.Contains(got[0].Content, unreadableSummary) {
		t.Errorf("an unreadable compaction became %q", got[0].Content)
	}
	if got := portableCompactions(encrypted, BlockResponsesCompaction); len(got) != 1 || got[0].CompactionBlock() == nil {
		t.Error("a compaction the protocol can send was replaced")
	}
}

// TestEveryProtocolSendsAForeignCompactionAsText checks that each protocol's converter sends a
// summary compaction as plain text.
func TestEveryProtocolSendsAForeignCompactionAsText(t *testing.T) {
	history := []Message{
		{Role: "system", Content: "sys"},
		{Role: "assistant", Blocks: []Block{{Type: BlockSummary, Text: "the summary"}}},
		{Role: "user", Content: "next"},
	}
	_, anthropic := convertMessagesToAnthropic(history)
	if len(anthropic) != 3 || anthropic[0].Role != "user" || !strings.Contains(anthropic[0].Content[0].Text, "the summary") {
		t.Errorf("Anthropic messages = %+v", anthropic)
	}
	if items := convertMessagesToInputItems(history); len(items) != 4 || !strings.Contains(items[1].Content, "the summary") {
		t.Errorf("Responses input = %+v", items)
	}
	if _, steps := convertMessagesToGemini(history); len(steps) != 3 || !strings.Contains(steps[0].Content[0].Text, "the summary") {
		t.Errorf("Gemini input = %+v", steps)
	}
	if msgs := convertMessagesToCompletions(history); len(msgs) != 4 || !strings.Contains(msgs[1].Content, "the summary") {
		t.Errorf("Completions messages = %+v", msgs)
	}
}

// TestSummaryCutOffOrDeclinedIsNotUsed checks that a summary the provider reports as cut off or
// declined is an error, although it has text, and that one that ended normally, or without a
// reason, is used.
func TestSummaryCutOffOrDeclinedIsNotUsed(t *testing.T) {
	history := []Message{{Role: "system", Content: "sys"}, {Role: "user", Content: "hi"}, {Role: "assistant", Content: "hello"}}
	for reason, wantErr := range map[string]string{
		"length":         "cut off at the output limit",
		"max_tokens":     "cut off at the output limit",
		"content_filter": "stop reason content_filter",
		"refusal":        "the model declined",
		"stop":           "",
		"":               "",
		"eos":            "", // some compatible servers send reasons of their own
	} {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "text/event-stream")
			fmt.Fprintf(w, "data: {\"choices\":[{\"index\":0,\"delta\":{\"content\":\"The goal is to\"},\"finish_reason\":%q}]}\n\ndata: [DONE]\n\n", reason)
		}))
		client := clientFor(config.APICompletions, srv.URL, 0)
		ref, err := client.Config.DefaultModel()
		if err != nil {
			t.Fatal(err)
		}
		got, err := client.Compact(context.Background(), ref, history, nil)
		srv.Close()
		switch {
		case wantErr != "":
			if err == nil || !strings.Contains(err.Error(), wantErr) {
				t.Errorf("reason %q: Compact = %+v, %v; want an error with %q", reason, got, err, wantErr)
			}
		case err != nil || got.CompactionBlock() == nil || got.CompactionBlock().Text != "The goal is to":
			t.Errorf("reason %q: Compact = %+v, %v; want the summary", reason, got, err)
		}
	}
}
