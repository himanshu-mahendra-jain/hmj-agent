package chat

import (
	"context"
	"encoding/json/v2"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"hmj-agent/v2/internal/config"
)

// compactedWindow is a reply's output from the compact endpoint: the encrypted compaction item
// and an item it kept.
const compactedWindow = `[{"type":"compaction","id":"cmp_1","encrypted_content":"ENC"},{"type":"message","role":"user","content":[{"type":"input_text","text":"kept prompt"}]}]`

// responsesServer answers /responses/compact with compact and /responses with a streamed "ok",
// recording each request's path and body.
type responsesServer struct {
	*httptest.Server
	mu     sync.Mutex
	paths  []string
	bodies []string
}

func newResponsesServer(t *testing.T, compact http.HandlerFunc) *responsesServer {
	t.Helper()
	s := &responsesServer{}
	s.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		s.mu.Lock()
		s.paths = append(s.paths, r.URL.Path)
		s.bodies = append(s.bodies, string(body))
		s.mu.Unlock()
		if strings.HasSuffix(r.URL.Path, "/compact") {
			compact(w, r)
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprint(w, "event: response.output_text.delta\ndata: {\"type\":\"response.output_text.delta\",\"delta\":\"ok\"}\n\n")
		fmt.Fprint(w, "event: response.completed\ndata: {\"type\":\"response.completed\",\"response\":{\"status\":\"completed\",\"usage\":{\"input_tokens\":1,\"output_tokens\":1,\"total_tokens\":2}}}\n\n")
	}))
	t.Cleanup(s.Close)
	return s
}

func responsesTestClient(url string, thinking string) *Client {
	c := NewClient(config.Config{Providers: map[string]config.Provider{
		"p": {BaseURL: url, APIKey: "k", API: "responses", Models: []config.Model{{ID: "m", Thinking: thinking}}},
	}})
	c.RetryConfig = RetryConfig{}
	return c
}

// TestCompactReplyThatStallsIsAborted checks that a compact reply that stops in the middle is given
// up after the idle limit instead of being waited for without end.
func TestCompactReplyThatStallsIsAborted(t *testing.T) {
	saved := compactIdleTimeout
	compactIdleTimeout = 50 * time.Millisecond
	t.Cleanup(func() { compactIdleTimeout = saved })
	srv := newResponsesServer(t, func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, `{"output":[`)
		w.(http.Flusher).Flush()
		<-r.Context().Done()
	})
	_, _, retryable, err := responsesTestClient(srv.URL, "").sendResponsesCompact(context.Background(),
		config.Provider{BaseURL: srv.URL, API: config.APIResponses}, []byte("{}"))
	if !errors.Is(err, ErrStreamStalled) || !retryable {
		t.Errorf("err = %v (retryable %v), want a stalled stream that is retried", err, retryable)
	}
}

// TestCompactClosesItsConnection checks that a compact request, which has a connection pool of its
// own, leaves no connection open behind it.
func TestCompactClosesItsConnection(t *testing.T) {
	closed := make(chan struct{}, 1)
	srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprintf(w, `{"output":%s}`, compactedWindow)
	}))
	srv.Config.ConnState = func(_ net.Conn, state http.ConnState) {
		if state == http.StateClosed {
			select {
			case closed <- struct{}{}:
			default:
			}
		}
	}
	srv.Start()
	defer srv.Close()
	_, _, _, err := responsesTestClient(srv.URL, "").sendResponsesCompact(context.Background(),
		config.Provider{BaseURL: srv.URL, API: config.APIResponses}, []byte("{}"))
	if err != nil {
		t.Fatal(err)
	}
	select {
	case <-closed:
	case <-time.After(5 * time.Second):
		t.Error("the connection stayed open")
	}
}

// TestResponsesCompactionSendsTheWindowAndReplaysItAsIs checks that the compact request sends the
// conversation with its system prompt first and without instructions, and that later requests send
// the system prompt, then the compacted window exactly as it came, then the new turn.
func TestResponsesCompactionSendsTheWindowAndReplaysItAsIs(t *testing.T) {
	srv := newResponsesServer(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprintf(w, `{"id":"resp_c","object":"response.compaction","output":%s,"usage":{"input_tokens":400000,"output_tokens":500}}`, compactedWindow)
	})
	client := responsesTestClient(srv.URL, "off")
	history := []Message{
		{Role: "system", Content: "SYSTEM"},
		{Role: "user", Content: "question"},
		{Role: "assistant", Blocks: []Block{{Type: "reasoning", Signature: "rs_1", Data: "enc"}}, Content: "answer"},
	}

	compacted, err := client.Compact(context.Background(), testRef, history, nil)
	if err != nil {
		t.Fatal(err)
	}
	if b := compacted.CompactionBlock(); b == nil || b.Type != BlockResponsesCompaction || b.Data != compactedWindow {
		t.Fatalf("compaction message = %+v, want the window as returned", compacted)
	}
	if srv.paths[0] != "/responses/compact" {
		t.Errorf("compact request went to %s", srv.paths[0])
	}
	if want := `{"model":"m","input":[{"type":"message","role":"system","content":"SYSTEM"},{"type":"message","role":"user","content":"question"},` +
		`{"type":"message","role":"assistant","content":"answer"}]}`; srv.bodies[0] != want {
		t.Errorf("compact request =\n%s\nwant the model, the system prompt and the turn without reasoning:\n%s", srv.bodies[0], want)
	}

	next := []Message{history[0], compacted, {Role: "user", Content: "next"}}
	if _, _, err := client.StreamChat(context.Background(), testRef, next, nil, func(string) {}, func(string) {}); err != nil {
		t.Fatal(err)
	}
	want := `"input":[{"type":"message","role":"system","content":"SYSTEM"},` + compactedWindow[1:len(compactedWindow)-1] + `,{"type":"message","role":"user","content":"next"}]`
	if !strings.Contains(srv.bodies[1], want) {
		t.Errorf("turn request does not carry the window as returned:\n%s\nwant %s", srv.bodies[1], want)
	}
}

// TestResponsesCompactionHasTheTurnsPrefix checks that the compact request sends the model, input,
// tools and reasoning settings of the conversation's turns, since OpenAI drops reasoning when
// anything before it differs.
func TestResponsesCompactionHasTheTurnsPrefix(t *testing.T) {
	srv := newResponsesServer(t, func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprintf(w, `{"output":%s}`, compactedWindow)
	})
	client := responsesTestClient(srv.URL, "").WithModelOverride(testRef, func(m *config.Model) { m.Effort = "high" })
	history := []Message{
		{Role: "system", Content: "SYSTEM"},
		{Role: "user", Content: "question"},
		{Role: "assistant", Blocks: []Block{{Type: "reasoning", Signature: "rs_1", Data: "enc"}}, Content: "answer"},
	}
	tools := []ToolDefinition{{Type: "function", Function: FunctionDefinition{Name: "look", Description: "d", Parameters: Schema{"type": "object"}}}}
	if _, _, err := client.StreamChat(context.Background(), testRef, history, tools, func(string) {}, func(string) {}); err != nil {
		t.Fatal(err)
	}
	if _, err := client.Compact(context.Background(), testRef, history, tools); err != nil {
		t.Fatal(err)
	}

	var turn, compact map[string]any
	if err := json.Unmarshal([]byte(srv.bodies[0]), &turn); err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal([]byte(srv.bodies[1]), &compact); err != nil {
		t.Fatal(err)
	}
	for _, field := range []string{"model", "input", "tools", "reasoning"} {
		if compact[field] == nil || !reflect.DeepEqual(compact[field], turn[field]) {
			t.Errorf("%s: the compact request has %v, the turn %v", field, compact[field], turn[field])
		}
	}
	if len(compact) != 4 {
		t.Errorf("the compact request has other fields too: %s", srv.bodies[1])
	}
}

// TestCompactedWindowWithSystemPrompt checks that a window in which the endpoint kept the system
// prompt is sent back as it came, without a second copy of the prompt, and that a system prompt
// that differs from the last one kept follows the window.
func TestCompactedWindowWithSystemPrompt(t *testing.T) {
	parts := func(role, text string) string {
		return `{"type":"message","role":"` + role + `","content":[{"type":"input_text","text":"` + text + `"}]}`
	}
	const updated = `,{"type":"message","role":"system","content":"SYSTEM"}`
	for _, tc := range []struct{ name, kept, after string }{
		{"system", parts("system", "SYSTEM"), ""},
		{"developer", parts("developer", "SYSTEM"), ""},
		{"text content", `{"role":"system","content":"SYSTEM"}`, ""},
		{"replaced earlier", parts("system", "OLD") + "," + parts("system", "SYSTEM"), ""},
		{"changed since", parts("system", "OLD"), updated},
		{"changed back", parts("system", "SYSTEM") + "," + parts("system", "OTHER"), updated},
	} {
		window := `[` + tc.kept + `,{"type":"compaction","id":"cmp_1","encrypted_content":"ENC"}]`
		srv := newResponsesServer(t, nil)
		history := []Message{
			{Role: "system", Content: "SYSTEM"},
			{Role: "assistant", Blocks: []Block{{Type: BlockResponsesCompaction, Data: window}}},
			{Role: "user", Content: "next"},
		}
		if _, _, err := responsesTestClient(srv.URL, "").StreamChat(context.Background(), testRef, history, nil, func(string) {}, func(string) {}); err != nil {
			t.Fatal(err)
		}
		if want := `"input":[` + window[1:len(window)-1] + tc.after + `,{"type":"message","role":"user","content":"next"}]`; !strings.Contains(srv.bodies[0], want) {
			t.Errorf("%s: request =\n%s\nwant %s", tc.name, srv.bodies[0], want)
		}
	}
}

// TestResponsesCompactionMissingFallsBackToSummary checks that a provider without the compact
// endpoint gets a summary request instead.
func TestResponsesCompactionMissingFallsBackToSummary(t *testing.T) {
	srv := newResponsesServer(t, func(w http.ResponseWriter, r *http.Request) {
		http.NotFound(w, r)
	})
	compacted, err := responsesTestClient(srv.URL, "").Compact(context.Background(), testRef, compactionTestHistory, nil)
	if err != nil {
		t.Fatal(err)
	}
	if b := compacted.CompactionBlock(); b == nil || b.Type != BlockSummary || b.Text != "ok" {
		t.Errorf("compaction message = %+v, want the written summary", compacted)
	}
	if len(srv.paths) != 2 || srv.paths[1] != "/responses" || !strings.Contains(srv.bodies[1], "Write a summary") {
		t.Errorf("want the compact request then a summary request, got %v", srv.paths)
	}
}

// TestResponsesCompactionWithoutCompactionItem checks that a window with no compaction item is
// reported as no summary.
func TestResponsesCompactionWithoutCompactionItem(t *testing.T) {
	srv := newResponsesServer(t, func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, `{"output":[{"type":"message","role":"user","content":"x"}]}`)
	})
	_, err := responsesTestClient(srv.URL, "").Compact(context.Background(), testRef, compactionTestHistory, nil)
	if err == nil || !strings.Contains(err.Error(), "no compaction item") {
		t.Errorf("err = %v", err)
	}
}
