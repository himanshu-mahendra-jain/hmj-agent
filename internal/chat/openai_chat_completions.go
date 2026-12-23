package chat

import (
	"bytes"
	"context"
	"encoding/json/v2"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"

	"hmj-agent/v2/internal/config"
)

// These are the OpenAI Chat Completions wire types, for the many OpenAI-compatible servers
// (Ollama, llama.cpp, vLLM, Gemini's /openai path) that speak only this protocol.

type completionsRequest struct {
	Model         string                   `json:"model"`
	Messages      []completionsMessage     `json:"messages"`
	Stream        bool                     `json:"stream"`
	Tools         []completionsTool        `json:"tools,omitempty"`
	StreamOptions *completionsStreamOption `json:"stream_options,omitempty"`
	// MaxTokens caps the generated tokens; it is sent only when the model sets maxOutputTokens.
	// OpenAI's own API gets MaxCompletionTokens instead: it deprecates max_tokens, and its
	// reasoning models refuse it. Compatible servers all take max_tokens.
	MaxTokens           int `json:"max_tokens,omitzero"`
	MaxCompletionTokens int `json:"max_completion_tokens,omitzero"`
	// ReasoningEffort is the model's effort, sent when it sets one and thinking is not off.
	ReasoningEffort string `json:"reasoning_effort,omitempty"`
}

type completionsStreamOption struct {
	IncludeUsage bool `json:"include_usage"`
}

type completionsMessage struct {
	Role       string     `json:"role"`
	Content    string     `json:"content,omitempty"`
	ToolCalls  []ToolCall `json:"tool_calls,omitempty"`
	ToolCallID string     `json:"tool_call_id,omitempty"`
	Name       string     `json:"name,omitempty"`
}

type completionsTool struct {
	Type     string             `json:"type"`
	Function FunctionDefinition `json:"function"`
}

type completionsChunk struct {
	Choices []completionsChoice `json:"choices"`
	Usage   *TokenUsage         `json:"usage"`
	// Error is how compatible servers (vLLM, OpenRouter and others) report a failure after the
	// stream has started.
	Error *struct {
		Message string `json:"message"`
	} `json:"error"`
}

type completionsChoice struct {
	Index        int              `json:"index"`
	Delta        completionsDelta `json:"delta"`
	FinishReason *string          `json:"finish_reason"`
}

type completionsDelta struct {
	Role             string                     `json:"role"`
	Content          string                     `json:"content"`
	ReasoningContent string                     `json:"reasoning_content"`
	Reasoning        string                     `json:"reasoning"`
	Thought          string                     `json:"thought"`
	ToolCalls        []completionsToolCallDelta `json:"tool_calls"`
}

type completionsToolCallDelta struct {
	Index    int                  `json:"index"`
	ID       string               `json:"id"`
	Type     string               `json:"type"`
	Function completionsFuncDelta `json:"function"`
}

type completionsFuncDelta struct {
	Name      string `json:"name"`
	Arguments string `json:"arguments"`
}

func convertMessagesToCompletions(messages []Message) []completionsMessage {
	var msgs []completionsMessage
	for _, msg := range portableCompactions(messages, "") {
		switch msg.Role {
		case "tool":
			var content strings.Builder
			content.WriteString(msg.Content)
			for _, img := range msg.Images {
				content.WriteString("\n" + img.Note("Chat Completions tool results carry text only"))
			}
			msgs = append(msgs, completionsMessage{
				Role:       "tool",
				Content:    content.String(),
				ToolCallID: msg.ToolCallID,
			})
		case "assistant":
			m := completionsMessage{Role: "assistant", Content: msg.Content}
			m.ToolCalls = append(m.ToolCalls, msg.ToolCalls...)
			// Gemini's signature is no part of this protocol, and some servers refuse a request
			// with a field they do not know. The conversation keeps it for a return to Gemini.
			for i := range m.ToolCalls {
				m.ToolCalls[i].ThoughtSignature = ""
			}
			msgs = append(msgs, m)
		default:
			msgs = append(msgs, completionsMessage{Role: msg.Role, Content: msg.Content})
		}
	}
	return msgs
}

type completionsAccumulator struct {
	startTime time.Time
	// toolProgress is told about each tool call as the model writes it.
	toolProgress toolProgress
	// firstToken is when output was first shown, which decides whether a retry would repeat it.
	// firstOutput is when the first reasoning, text or tool-call delta arrived; it times the
	// response.
	firstToken       time.Time
	firstOutput      time.Time
	contentBuilder   strings.Builder
	toolCallsByIndex map[int]*ToolCall
	toolArgsByIndex  map[int]*strings.Builder
	toolCallIndices  []int
	finishReason     string
	usage            *TokenUsage
}

func newCompletionsAccumulator(startTime time.Time) *completionsAccumulator {
	return &completionsAccumulator{
		startTime:        startTime,
		toolCallsByIndex: make(map[int]*ToolCall),
		toolArgsByIndex:  make(map[int]*strings.Builder),
	}
}

func (a *completionsAccumulator) handle(data string, onReasoning, onDelta func(string)) error {
	trimmed := strings.TrimSpace(data)
	if trimmed == "" || trimmed == "[DONE]" {
		return nil
	}

	var chunk completionsChunk
	if err := json.Unmarshal([]byte(trimmed), &chunk); err != nil {
		// Stream data that is neither empty nor JSON breaks the protocol, so it is reported as
		// an error, as the Responses handler does.
		snippet := trimmed
		count := 0
		for i := range snippet {
			if count == 200 {
				snippet = snippet[:i] + "..."
				break
			}
			count++
		}
		return fmt.Errorf("chat completions stream: invalid chunk JSON: %w (snippet: %s)", err, snippet)
	}

	if chunk.Error != nil {
		if chunk.Error.Message == "" {
			return fmt.Errorf("chat completions stream error: %s", truncateErrorBody([]byte(trimmed), maxShownErrorRunes))
		}
		return fmt.Errorf("chat completions stream error: %s", chunk.Error.Message)
	}
	if chunk.Usage != nil {
		a.usage = chunk.Usage
	}

	for _, choice := range chunk.Choices {
		if choice.FinishReason != nil && *choice.FinishReason != "" {
			a.finishReason = *choice.FinishReason
		}

		reasoning := choice.Delta.ReasoningContent
		if reasoning == "" {
			reasoning = choice.Delta.Reasoning
		}
		if reasoning == "" {
			reasoning = choice.Delta.Thought
		}
		if a.firstOutput.IsZero() && (reasoning != "" || choice.Delta.Content != "" || len(choice.Delta.ToolCalls) > 0) {
			a.firstOutput = time.Now()
		}
		if reasoning != "" {
			// Shown reasoning is delivered output: a retry would show it a second time.
			if a.firstToken.IsZero() {
				a.firstToken = time.Now()
			}
			if onReasoning != nil {
				onReasoning(reasoning)
			}
		}

		if choice.Delta.Content != "" {
			if a.firstToken.IsZero() {
				a.firstToken = time.Now()
			}
			a.contentBuilder.WriteString(choice.Delta.Content)
			if onDelta != nil {
				onDelta(choice.Delta.Content)
			}
		}

		for _, tcDelta := range choice.Delta.ToolCalls {
			idx := tcDelta.Index
			tc, exists := a.toolCallsByIndex[idx]
			if !exists {
				tc = &ToolCall{Type: "function"}
				a.toolCallsByIndex[idx] = tc
				a.toolArgsByIndex[idx] = &strings.Builder{}
				a.toolCallIndices = append(a.toolCallIndices, idx)
			}
			if tcDelta.ID != "" {
				tc.ID = tcDelta.ID
			}
			if tcDelta.Type != "" {
				tc.Type = tcDelta.Type
			}
			if tcDelta.Function.Name != "" {
				tc.Function.Name += tcDelta.Function.Name
			}
			if tcDelta.Function.Arguments != "" {
				if b, ok := a.toolArgsByIndex[idx]; ok {
					b.WriteString(tcDelta.Function.Arguments)
				}
			}
			a.toolProgress.report(tc.Function.Name, a.toolArgsByIndex[idx].Len())
		}
	}

	return nil
}

func (a *completionsAccumulator) result() (Message, *TokenUsage) {
	totalDuration := time.Since(a.startTime)
	var ttft time.Duration
	if !a.firstOutput.IsZero() {
		ttft = a.firstOutput.Sub(a.startTime)
	}

	usage := a.usage
	if usage != nil {
		if usage.PromptTokens == 0 && usage.InputTokens > 0 {
			usage.PromptTokens = usage.InputTokens
		}
		if usage.CompletionTokens == 0 && usage.OutputTokens > 0 {
			usage.CompletionTokens = usage.OutputTokens
		}
		if usage.TotalTokens == 0 {
			usage.TotalTokens = usage.PromptTokens + usage.CompletionTokens
		}
		if usage.PromptDetails == nil && usage.InputTokensDetails != nil {
			usage.PromptDetails = usage.InputTokensDetails
		}
		usage.Duration = totalDuration
		usage.TTFT = ttft
		usage.FinishReason = a.finishReason
		if usage.CompletionTokens > 0 && !a.firstOutput.IsZero() {
			genSec := time.Since(a.firstOutput).Seconds()
			if genSec > 0 {
				usage.TokensPerSecond = float64(usage.CompletionTokens) / genSec
			}
		}
	} else {
		usage = &TokenUsage{
			Duration:     totalDuration,
			TTFT:         ttft,
			FinishReason: a.finishReason,
		}
	}

	slices.Sort(a.toolCallIndices)
	toolCalls := make([]ToolCall, 0, len(a.toolCallIndices))
	for _, idx := range a.toolCallIndices {
		tc := a.toolCallsByIndex[idx]
		if tc.ID == "" {
			tc.ID = fmt.Sprintf("call_%d", idx+1)
		}
		if b, ok := a.toolArgsByIndex[idx]; ok && b.Len() > 0 {
			tc.Function.Arguments = b.String()
		}
		toolCalls = append(toolCalls, *tc)
	}

	return Message{
		Role:      "assistant",
		Content:   a.contentBuilder.String(),
		ToolCalls: toolCalls,
	}, usage
}

// isOpenAIHost reports whether baseURL is OpenAI's own API, or Azure OpenAI, which follows it.
func isOpenAIHost(baseURL string) bool {
	u, err := url.Parse(baseURL)
	if err != nil {
		return false
	}
	host := strings.ToLower(u.Hostname())
	return host == "api.openai.com" || strings.HasSuffix(host, ".openai.azure.com")
}

// streamCompletionsOnce executes one streaming request against the OpenAI Chat
// Completions API (POST /chat/completions).
func (c *Client) streamCompletionsOnce(
	ctx context.Context,
	provider config.Provider,
	model config.Model,
	messages []Message,
	tools []ToolDefinition,
	onReasoning func(string),
	onDelta func(string),
) (Message, *TokenUsage, time.Duration, bool, error) {
	reqPayload := completionsRequest{
		Model:         model.ID,
		Messages:      convertMessagesToCompletions(messages),
		Stream:        true,
		StreamOptions: &completionsStreamOption{IncludeUsage: true},
	}
	if isOpenAIHost(provider.BaseURL) {
		reqPayload.MaxCompletionTokens = model.MaxOutputTokens
	} else {
		reqPayload.MaxTokens = model.MaxOutputTokens
	}
	if model.ThinkingEnabled() {
		reqPayload.ReasoningEffort = model.Effort
	}
	if len(tools) > 0 {
		reqPayload.Tools = make([]completionsTool, 0, len(tools))
		for _, t := range tools {
			reqPayload.Tools = append(reqPayload.Tools, completionsTool{
				Type:     "function",
				Function: t.Function,
			})
		}
	}

	body, err := encodeRequestBody(reqPayload)
	if err != nil {
		return Message{}, nil, 0, false, err
	}

	baseURL := strings.TrimRight(provider.BaseURL, "/")
	var endpoint string
	if strings.HasSuffix(baseURL, "/chat/completions") || strings.HasSuffix(baseURL, "/completions") {
		endpoint = baseURL
	} else {
		endpoint = baseURL + "/chat/completions"
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(body))
	if err != nil {
		return Message{}, nil, 0, false, err
	}

	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "text/event-stream")
	if key := config.ResolveAPIKey(provider.APIKey); key != "" {
		req.Header.Set("Authorization", "Bearer "+key)
	}

	startTime := time.Now()
	acc := newCompletionsAccumulator(startTime)
	acc.toolProgress = toolProgressFrom(ctx)
	retryAfter, retryable, err := c.doStream(ctx, req, func(_, data string) error {
		return acc.handle(data, onReasoning, onDelta)
	}, func() bool { return !acc.firstToken.IsZero() })
	if err != nil {
		return Message{}, nil, retryAfter, retryable, err
	}

	msg, usage := acc.result()
	return msg, usage, 0, false, nil
}
