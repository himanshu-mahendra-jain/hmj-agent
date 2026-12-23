package chat

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"hmj-agent/v2/internal/config"
)

// streamParts are pieces of one protocol's stream: a tool call, a piece of text, and the events
// that end a complete stream.
type streamParts struct{ toolCall, text, end string }

var streamPartsByAPI = map[string]streamParts{
	config.APIResponses: {
		toolCall: "data: {\"type\":\"response.output_item.added\",\"item\":{\"id\":\"i1\",\"type\":\"function_call\",\"call_id\":\"c1\",\"name\":\"write_file\"}}\n\n" +
			"data: {\"type\":\"response.function_call_arguments.delta\",\"item_id\":\"i1\",\"delta\":\"{\\\"path\\\":\"}\n\n",
		text: "data: {\"type\":\"response.output_text.delta\",\"delta\":\"ok\"}\n\n",
		end:  "data: {\"type\":\"response.completed\",\"response\":{\"status\":\"completed\"}}\n\n",
	},
	config.APIGemini: {
		toolCall: "data: {\"event_type\":\"step.start\",\"index\":0,\"step\":{\"type\":\"function_call\",\"id\":\"c1\",\"name\":\"write_file\"}}\n\n" +
			"data: {\"event_type\":\"step.delta\",\"index\":0,\"delta\":{\"type\":\"arguments_delta\",\"arguments\":\"{\\\"path\\\":\"}}\n\n",
		text: "data: {\"event_type\":\"step.delta\",\"index\":0,\"delta\":{\"type\":\"text\",\"text\":\"ok\"}}\n\n",
		end:  "data: {\"event_type\":\"interaction.completed\",\"interaction\":{\"status\":\"completed\"}}\n\n",
	},
}

// streamServer answers each request with the next of streams, and the last one from then on.
func streamServer(t *testing.T, streams ...string) (url string, calls *atomic.Int32) {
	t.Helper()
	calls = new(atomic.Int32)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n := int(calls.Add(1))
		w.Header().Set("Content-Type", "text/event-stream")
		w.Header().Set("x-request-id", "req_1")
		fmt.Fprint(w, streams[min(n, len(streams))-1])
	}))
	t.Cleanup(server.Close)
	return server.URL, calls
}

// TestStreamClosedEarlyIsNotTakenForAReply checks that a stream that closes without its protocol's
// last event is asked for again while nothing has been shown, even with a tool call half written,
// and is an error once text has been shown.
func TestStreamClosedEarlyIsNotTakenForAReply(t *testing.T) {
	for api, parts := range streamPartsByAPI {
		t.Run(api, func(t *testing.T) {
			url, calls := streamServer(t, parts.toolCall, parts.text+parts.end)
			msg, _, err := clientFor(api, url, 2).StreamChat(context.Background(), testRef, nil, nil, nil, nil)
			if err != nil {
				t.Fatal(err)
			}
			if msg.Content != "ok" || len(msg.ToolCalls) != 0 || calls.Load() != 2 {
				t.Errorf("got %q with %d tool calls after %d requests, want ok, none and 2", msg.Content, len(msg.ToolCalls), calls.Load())
			}

			url, calls = streamServer(t, parts.text)
			if _, _, err = clientFor(api, url, 2).StreamChat(context.Background(), testRef, nil, nil, nil, nil); !errors.Is(err, errIncompleteStream) {
				t.Errorf("err = %v, want errIncompleteStream", err)
			}
			if calls.Load() != 1 {
				t.Errorf("%d requests, want 1: a second would show the text again", calls.Load())
			}

			// A server may end with [DONE] alone.
			url, _ = streamServer(t, parts.text+"data: [DONE]\n\n")
			if msg, _, err = clientFor(api, url, 0).StreamChat(context.Background(), testRef, nil, nil, nil, nil); err != nil || msg.Content != "ok" {
				t.Errorf("a stream ended by [DONE] gives %q, %v", msg.Content, err)
			}
		})
	}
}

// TestGeminiStreamErrorCodes checks which of the error codes Google documents are retried when
// they come inside a stream, as an error event or in a failed interaction.
func TestGeminiStreamErrorCodes(t *testing.T) {
	for code, retryable := range map[string]bool{
		"rate_limit_exceeded": true, "too_many_requests": true, "api_error": true, "service_unavailable": true,
		"deadline_exceeded": true, "SERVICE_UNAVAILABLE": true, "bad_gateway": true,
		"quota_exceeded": false, "invalid_request": false, "authentication": false, "model_not_found": false,
	} {
		for _, event := range []string{
			`{"event_type":"error","error":{"code":%q,"message":"sorry"}}`,
			`{"event_type":"interaction.completed","interaction":{"status":"failed","errors":[{"code":%q,"message":"sorry"}]}}`,
		} {
			err := newGeminiAccumulator(time.Now()).handle("", fmt.Sprintf(event, code), nil, nil)
			if want := "gemini stream error (" + code + "): sorry"; err == nil || err.Error() != want {
				t.Errorf("err = %v, want %q", err, want)
			}
			if _, ok := errors.AsType[*retryableStreamError](err); ok != retryable {
				t.Errorf("%s: retryable = %v, want %v", code, ok, retryable)
			}
		}
	}
}

// TestStreamErrorGivesItsWaitAndRequestID checks that the wait a provider names in an error inside
// the stream is used, as a Retry-After header would be, and that the error names OpenAI's
// x-request-id header.
func TestStreamErrorGivesItsWaitAndRequestID(t *testing.T) {
	url, _ := streamServer(t, "data: {\"type\":\"error\",\"code\":\"rate_limit_exceeded\",\"message\":\"Rate limit reached. Please try again in 7s.\"}\n\n")
	provider := config.Provider{BaseURL: url, API: config.APIResponses}
	_, _, retryAfter, retryable, err := clientFor(config.APIResponses, url, 0).streamResponsesOnce(context.Background(), provider, config.Model{ID: "m"}, nil, nil, nil, nil)
	if retryAfter != 7*time.Second || !retryable {
		t.Errorf("retry after %s (retryable %v), want 7s", retryAfter, retryable)
	}
	if err == nil || !strings.HasSuffix(err.Error(), "(request_id req_1)") {
		t.Errorf("err = %v, want it to name the request ID", err)
	}
}

// TestHTTPErrorNamesOpenAIRequestID checks that an HTTP error names the x-request-id header.
func TestHTTPErrorNamesOpenAIRequestID(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("x-request-id", "req_2")
		http.Error(w, "no", http.StatusBadRequest)
	}))
	defer server.Close()
	_, _, err := clientFor(config.APIResponses, server.URL, 0).StreamChat(context.Background(), testRef, nil, nil, nil, nil)
	if err == nil || !strings.Contains(err.Error(), "(request_id req_2)") {
		t.Errorf("err = %v, want it to name the request ID", err)
	}
}
