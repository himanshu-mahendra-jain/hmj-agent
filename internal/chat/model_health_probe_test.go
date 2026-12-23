package chat

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"hmj-agent/v2/internal/config"
)

// TestProbeRequestLimits checks that a probe asks for no less output than the protocol allows, and
// sets a Gemini thinking level only for a model whose thinking is on.
func TestProbeRequestLimits(t *testing.T) {
	for _, tc := range []struct {
		name, api string
		model     config.Model
		want, not string
	}{
		{"responses", config.APIResponses, config.Model{ID: "m"}, `"max_output_tokens":16`, "effort"},
		{"gemini", config.APIGemini, config.Model{ID: "m"}, `"thinking_level":"low"`, `"max_output_tokens":16`},
		{"gemini without thinking", config.APIGemini, config.Model{ID: "m", Thinking: "off"}, `"generation_config":{"max_output_tokens":1}`, "thinking_level"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, body, err := probeRequest(tc.api, "https://example.com", tc.model)
			if err != nil {
				t.Fatal(err)
			}
			if !strings.Contains(string(body), tc.want) || strings.Contains(string(body), tc.not) {
				t.Errorf("body is %s, want %s and no %s", body, tc.want, tc.not)
			}
		})
	}
}

func TestProbeModelWireAPIs(t *testing.T) {
	// The mock server answers the Responses, Chat Completions and Anthropic routes.
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/responses":
			if r.Method != http.MethodPost {
				w.WriteHeader(http.StatusMethodNotAllowed)
				return
			}
			w.Header().Set("Content-Type", "text/event-stream")
			w.WriteHeader(http.StatusOK)
			fmt.Fprintf(w, "event: response.output_text.delta\ndata: {\"delta\":\"pong\"}\n\n")

		case "/chat/completions":
			if r.Method != http.MethodPost {
				w.WriteHeader(http.StatusMethodNotAllowed)
				return
			}
			w.Header().Set("Content-Type", "text/event-stream")
			w.WriteHeader(http.StatusOK)
			fmt.Fprintf(w, "data: {\"choices\":[{\"delta\":{\"content\":\"pong\"}}]}\n\n")

		case "/v1/messages":
			if r.Method != http.MethodPost {
				w.WriteHeader(http.StatusMethodNotAllowed)
				return
			}
			if r.Header.Get("anthropic-version") != AnthropicVersion {
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			w.Header().Set("Content-Type", "text/event-stream")
			w.WriteHeader(http.StatusOK)
			fmt.Fprintf(w, "event: content_block_delta\ndata: {\"type\":\"content_block_delta\",\"delta\":{\"type\":\"text_delta\",\"text\":\"pong\"}}\n\n")

		case "/auth-err/responses":
			w.WriteHeader(http.StatusUnauthorized)
			fmt.Fprintf(w, "{\"error\":{\"message\":\"invalid api key provided\"}}")

		case "/rate-limit/responses":
			w.WriteHeader(http.StatusTooManyRequests)
			fmt.Fprintf(w, "{\"error\":{\"message\":\"quota exceeded for current period\"}}")

		case "/slow/responses":
			time.Sleep(200 * time.Millisecond)
			w.WriteHeader(http.StatusOK)

		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer server.Close()

	cfg := config.Config{
		Providers: map[string]config.Provider{
			"resp_prov": {
				BaseURL: server.URL,
				API:     config.APIResponses,
				Models:  []config.Model{{ID: "m-resp", Name: "Model Responses"}},
			},
			"comp_prov": {
				BaseURL: server.URL,
				API:     config.APICompletions,
				Models:  []config.Model{{ID: "m-comp"}},
			},
			"anth_prov": {
				BaseURL: server.URL,
				API:     config.APIAnthropic,
				APIKey:  "test-key",
				Models:  []config.Model{{ID: "m-anth"}},
			},
			"auth_prov": {
				BaseURL: server.URL + "/auth-err",
				API:     config.APIResponses,
				Models:  []config.Model{{ID: "m-auth"}},
			},
			"rate_prov": {
				BaseURL: server.URL + "/rate-limit",
				API:     config.APIResponses,
				Models:  []config.Model{{ID: "m-rate"}},
			},
		},
	}

	client := NewClient(cfg)
	ctx := context.Background()

	res1 := client.ProbeModel(ctx, config.ModelRef{Provider: "resp_prov", Model: "m-resp"})
	if res1.Status != StatusHealthy {
		t.Fatalf("expected healthy for resp_prov, got %s (details: %s)", res1.Status, res1.Details)
	}
	if res1.ModelName != "Model Responses" {
		t.Fatalf("expected display name 'Model Responses', got %q", res1.ModelName)
	}

	res2 := client.ProbeModel(ctx, config.ModelRef{Provider: "comp_prov", Model: "m-comp"})
	if res2.Status != StatusHealthy {
		t.Fatalf("expected healthy for comp_prov, got %s (details: %s)", res2.Status, res2.Details)
	}

	res3 := client.ProbeModel(ctx, config.ModelRef{Provider: "anth_prov", Model: "m-anth"})
	if res3.Status != StatusHealthy {
		t.Fatalf("expected healthy for anth_prov, got %s (details: %s)", res3.Status, res3.Details)
	}

	res4 := client.ProbeModel(ctx, config.ModelRef{Provider: "auth_prov", Model: "m-auth"})
	if res4.Status != StatusAuthError {
		t.Fatalf("expected auth error for auth_prov, got %s (details: %s)", res4.Status, res4.Details)
	}

	res5 := client.ProbeModel(ctx, config.ModelRef{Provider: "rate_prov", Model: "m-rate"})
	if res5.Status != StatusRateLimited {
		t.Fatalf("expected rate limit for rate_prov, got %s (details: %s)", res5.Status, res5.Details)
	}

	// A server that answers after the context's deadline is reported as a timeout.
	timeoutCtx, cancel := context.WithTimeout(ctx, 50*time.Millisecond)
	defer cancel()
	cfgSlow := config.Config{
		Providers: map[string]config.Provider{
			"slow_prov": {
				BaseURL: server.URL + "/slow",
				API:     config.APIResponses,
				Models:  []config.Model{{ID: "m-slow"}},
			},
		},
	}
	clientSlow := NewClient(cfgSlow)
	resSlow := clientSlow.ProbeModel(timeoutCtx, config.ModelRef{Provider: "slow_prov", Model: "m-slow"})
	if resSlow.Status != StatusTimeout {
		t.Fatalf("expected timeout for slow_prov, got %s (details: %s)", resSlow.Status, resSlow.Details)
	}

	// CheckAllHealth returns one result for each model.
	allModels := cfg.AllModels()
	results := client.CheckAllHealth(ctx, allModels, nil)
	if len(results) != len(allModels) {
		t.Fatalf("expected %d results, got %d", len(allModels), len(results))
	}
}
