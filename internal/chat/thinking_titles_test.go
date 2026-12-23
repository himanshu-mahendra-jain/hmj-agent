package chat

import (
	"context"
	"reflect"
	"testing"

	"hmj-agent/v2/internal/config"
)

// TestThinkingTitles checks that a model set to thinking titles asks for them with their beta
// header, that each title reaches the reasoning callback and is kept in the thinking block to be
// sent back, that empty deltas are skipped, and that with thinking off neither is sent.
func TestThinkingTitles(t *testing.T) {
	stream := "event: content_block_start\ndata: {\"type\":\"content_block_start\",\"index\":0,\"content_block\":{\"type\":\"thinking\",\"thinking\":\"\",\"signature\":\"\"}}\n\n" +
		"event: content_block_delta\ndata: {\"type\":\"content_block_delta\",\"index\":0,\"delta\":{\"type\":\"thinking_delta\",\"thinking\":\"Reading the code.\\n\"}}\n\n" +
		"event: content_block_delta\ndata: {\"type\":\"content_block_delta\",\"index\":0,\"delta\":{\"type\":\"thinking_delta\",\"thinking\":\"\"}}\n\n" +
		"event: content_block_delta\ndata: {\"type\":\"content_block_delta\",\"index\":0,\"delta\":{\"type\":\"thinking_delta\",\"thinking\":\"Planning the fix.\\n\"}}\n\n" +
		"event: content_block_delta\ndata: {\"type\":\"content_block_delta\",\"index\":0,\"delta\":{\"type\":\"signature_delta\",\"signature\":\"SIG\"}}\n\n" +
		"event: content_block_stop\ndata: {\"type\":\"content_block_stop\",\"index\":0}\n\n" + anthropicEndTurn
	srv := newRecordingServer(t, streamReply(stream))
	client := anthropicTestClient(srv.URL, 0).WithModelOverride(testRef, func(m *config.Model) { m.ThinkingDisplay = "titles" })

	var titles []string
	msg, _, err := client.StreamChat(context.Background(), testRef, thinkingHistory, nil, func(s string) { titles = append(titles, s) }, nil)
	if err != nil {
		t.Fatal(err)
	}
	if want := []string{"Reading the code.\n", "Planning the fix.\n"}; !reflect.DeepEqual(titles, want) {
		t.Errorf("titles = %q, want %q", titles, want)
	}
	if want := []Block{{Type: "thinking", Text: "Reading the code.\nPlanning the fix.\n", Signature: "SIG"}}; !reflect.DeepEqual(msg.Blocks, want) {
		t.Errorf("blocks = %+v, want %+v", msg.Blocks, want)
	}
	if want := map[string]any{"type": "adaptive", "display": "titles"}; !reflect.DeepEqual(thinkingParameter(t, srv.bodies[0]), want) {
		t.Errorf("thinking = %v, want %v", thinkingParameter(t, srv.bodies[0]), want)
	}

	off := client.WithModelOverride(testRef, func(m *config.Model) { m.Thinking = "off" })
	if _, _, err := off.StreamChat(context.Background(), testRef, thinkingHistory, nil, nil, nil); err != nil {
		t.Fatal(err)
	}
	if got := thinkingParameter(t, srv.bodies[1]); got != nil {
		t.Errorf("thinking off: thinking = %v, want none", got)
	}
	if want := []string{anthropicThinkingTitlesBeta, ""}; !reflect.DeepEqual(srv.betas, want) {
		t.Errorf("anthropic-beta = %q, want %q", srv.betas, want)
	}
}
