package chat

import (
	"context"
	"encoding/json/v2"
	"net/http"
	"reflect"
	"strings"
	"testing"

	"hmj-agent/v2/internal/config"
)

// invalidThinkingReply is Anthropic's refusal of a thinking block after a change of tools.
var invalidThinkingReply = errorReply(http.StatusBadRequest, `{"type":"error","error":{"type":"invalid_request_error","message":"messages.1.content.0: Invalid `+"`signature` in `thinking`"+` block. The block is bound to a different conversation. Remove the block, or set `+"`thinking.block_binding.prefix_mismatch_behavior`"+` to \"drop_block\". `+"`tools`"+` changed."}}`)

// thinkingHistory is a conversation in which the model has already reasoned once.
var thinkingHistory = []Message{
	{Role: "user", Content: "question"},
	{Role: "assistant", Content: "answer", Blocks: []Block{{Type: "thinking", Text: "t", Signature: "s"}}},
	{Role: "user", Content: "next"},
}

// thinkingParameter returns the thinking parameter of a request body.
func thinkingParameter(t *testing.T, body string) any {
	t.Helper()
	var req map[string]any
	if err := json.Unmarshal([]byte(body), &req); err != nil {
		t.Fatal(err)
	}
	return req["thinking"]
}

// TestInvalidThinkingIsDroppedAndRemembered checks that a request refused over an invalid thinking
// block is sent once more with the setting that drops such blocks and its beta header, that the
// user is told once, and that the conversation's later requests send the setting from the start.
func TestInvalidThinkingIsDroppedAndRemembered(t *testing.T) {
	srv := newRecordingServer(t, invalidThinkingReply, streamReply(anthropicTextStream))
	client := anthropicTestClient(srv.URL, 0)
	told := 0
	client.OnThinkingDropped = func() { told++ }
	var drop bool
	ctx := WithThinkingDrop(context.Background(), &drop)

	for range 2 {
		msg, _, err := client.StreamChat(ctx, testRef, thinkingHistory, nil, nil, nil)
		if err != nil || msg.Content != "answer" {
			t.Fatalf("StreamChat = %+v, %v", msg, err)
		}
	}

	if !drop || told != 1 {
		t.Errorf("drop = %v and the user was told %d times, want true and once", drop, told)
	}
	if len(srv.bodies) != 3 {
		t.Fatalf("%d requests, want the refused one, its second try and the next turn", len(srv.bodies))
	}
	plain := map[string]any{"type": "adaptive", "display": "summarized"}
	dropping := map[string]any{"type": "adaptive", "display": "summarized", "block_binding": map[string]any{"prefix_mismatch_behavior": "drop_block"}}
	for i, want := range []any{plain, dropping, dropping} {
		if got := thinkingParameter(t, srv.bodies[i]); !reflect.DeepEqual(got, want) {
			t.Errorf("request %d: thinking = %v, want %v", i+1, got, want)
		}
	}
	if want := []string{"", anthropicThinkingBindingBeta, anthropicThinkingBindingBeta}; !reflect.DeepEqual(srv.betas, want) {
		t.Errorf("anthropic-beta = %q, want %q", srv.betas, want)
	}
}

// TestInvalidThinkingIsRetriedOnlyOnce checks that a second refusal, as when a proxy removes the
// beta header, is reported instead of being tried again, and that any other HTTP 400 is reported
// at once and leaves the setting off.
func TestInvalidThinkingIsRetriedOnlyOnce(t *testing.T) {
	other := errorReply(http.StatusBadRequest, `{"type":"error","error":{"type":"invalid_request_error","message":"messages.1.content.0: Invalid signature in thinking block"}}`)
	for _, tc := range []struct {
		name     string
		reply    func(http.ResponseWriter)
		requests int
		drop     bool
	}{
		{"refused again", invalidThinkingReply, 2, true},
		{"another error", other, 1, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			srv := newRecordingServer(t, tc.reply)
			var drop bool
			_, _, err := anthropicTestClient(srv.URL, 3).StreamChat(WithThinkingDrop(context.Background(), &drop), testRef, thinkingHistory, nil, nil, nil)
			if err == nil || !strings.Contains(err.Error(), "HTTP 400") {
				t.Errorf("err = %v, want the HTTP 400", err)
			}
			if len(srv.bodies) != tc.requests || drop != tc.drop {
				t.Errorf("%d requests and drop = %v, want %d and %v", len(srv.bodies), drop, tc.requests, tc.drop)
			}
		})
	}
}

// TestInvalidThinkingWithThinkingOff checks that for a model configured with thinking off the
// setting is sent only after a refusal, without a display, even in a conversation that has it set.
func TestInvalidThinkingWithThinkingOff(t *testing.T) {
	srv := newRecordingServer(t, invalidThinkingReply, streamReply(anthropicTextStream))
	client := anthropicTestClient(srv.URL, 0)
	client = client.WithModelOverride(testRef, func(m *config.Model) { m.Thinking = "off" })
	client.OnThinkingDropped = func() { t.Error("the user was told again") }
	drop := true
	if _, _, err := client.StreamChat(WithThinkingDrop(context.Background(), &drop), testRef, thinkingHistory, nil, nil, nil); err != nil {
		t.Fatal(err)
	}
	if got := thinkingParameter(t, srv.bodies[0]); got != nil {
		t.Errorf("first request: thinking = %v, want none", got)
	}
	want := map[string]any{"type": "adaptive", "block_binding": map[string]any{"prefix_mismatch_behavior": "drop_block"}}
	if got := thinkingParameter(t, srv.bodies[1]); !reflect.DeepEqual(got, want) {
		t.Errorf("second request: thinking = %v, want %v", got, want)
	}
}

// TestCompactionDropsInvalidThinking checks that a compaction refused over an invalid thinking
// block is sent again without such blocks, with both beta names in one header, instead of falling
// back to a written summary.
func TestCompactionDropsInvalidThinking(t *testing.T) {
	srv := newRecordingServer(t, invalidThinkingReply, streamReply(anthropicCompactionStream))
	var drop bool
	compacted, err := anthropicTestClient(srv.URL, 0).Compact(WithThinkingDrop(context.Background(), &drop), testRef, thinkingHistory, nil)
	if err != nil {
		t.Fatal(err)
	}
	if b := compacted.CompactionBlock(); b == nil || b.Type != BlockAnthropicCompaction {
		t.Errorf("compaction message = %+v, want Anthropic's own block", compacted)
	}
	if want := []string{anthropicCompactionBeta, anthropicCompactionBeta + "," + anthropicThinkingBindingBeta}; !drop || !reflect.DeepEqual(srv.betas, want) {
		t.Errorf("drop = %v, anthropic-beta = %q, want true and %q", drop, srv.betas, want)
	}
}
