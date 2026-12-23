package agent

import (
	"fmt"
	"slices"

	"hmj-agent/v2/internal/chat"
	"hmj-agent/v2/internal/session"
	"hmj-agent/v2/internal/tools"
)

const (
	// maxToolResultBytes caps any tool result sent to the model. The tools cap their own
	// output well below it; this catches a tool that does not, before one result can fill the
	// context window. It leaves read_file room for its line numbers and notes.
	maxToolResultBytes = tools.MaxReadFileBytes + 64*1024
	// minRemovableResultBytes is the smallest tool result removed to fit a request into the
	// context window; anything shorter would not make room.
	minRemovableResultBytes = 1024
	// pixelsPerImageToken is how many pixels of a picture take one token of the context window,
	// by Anthropic's rule of thumb. The other providers' counts are of the same order.
	pixelsPerImageToken = 750
	// bytesPerToken is how many bytes of text a token is taken for.
	bytesPerToken = 4
)

// capToolResult cuts output to maxToolResultBytes, at a rune boundary, with a note saying so.
func capToolResult(name, output string) string {
	if len(output) <= maxToolResultBytes {
		return output
	}
	return fmt.Sprintf("%s\n\n[%s result cut to %d KB of %d KB]",
		tools.TruncateToBytes(output, maxToolResultBytes), name, maxToolResultBytes/1024, len(output)/1024)
}

// resultWeight is how much of the context window a tool result takes, in bytes of text: its
// content, and each picture as the text that takes as many tokens.
func resultWeight(m *chat.Message) int {
	weight := len(m.Content)
	for _, img := range m.Images {
		weight += img.Width * img.Height / pixelsPerImageToken * bytesPerToken
	}
	return weight
}

// removeLargestStepResult replaces the largest result of the current step's tool calls, those
// after the last assistant message, with a note, after the provider found the request too long
// for the model. A result's pictures count toward its size and go with it. It returns the tool's
// name and what was removed, such as "50 KB" or "1 picture", and false when no result of at
// least minRemovableResultBytes is left. The results it may change were never part of a request
// that got an answer, so the conversation the model has seen is unchanged; for Claude, thinking
// blocks stay valid.
func removeLargestStepResult(conv *session.Conversation) (name, removed string, ok bool) {
	last := -1
	for i, v := range slices.Backward(conv.Messages) {
		if v.Role == "assistant" {
			last = i
			break
		}
	}
	if last < 0 {
		return "", "", false
	}
	largest, weight := -1, minRemovableResultBytes-1
	for i := last + 1; i < len(conv.Messages); i++ {
		if m := &conv.Messages[i]; m.Role == "tool" && resultWeight(m) > weight {
			largest, weight = i, resultWeight(m)
		}
	}
	if largest < 0 {
		return "", "", false
	}
	result := &conv.Messages[largest]
	name = toolCallName(conv.Messages[last].ToolCalls, result.ToolCallID)
	removed = fmt.Sprintf("%d KB", len(result.Content)/1024)
	advice := "Ask for less, such as a line range, a grep or a smaller max_lines."
	if n := len(result.Images); n > 0 {
		removed = plural(n, "picture")
		advice = "Scale a picture down before you read it again."
	}
	result.Content = fmt.Sprintf("[the %s result (%s) was removed: the request was over the model's context limit. %s]", name, removed, advice)
	result.Images = nil
	// The note is hmj's and reports no failure of the tool, whatever the removed text was.
	result.IsError = false
	return name, removed, true
}

// toolCallName returns the name of the call with the given ID, or "tool" when none matches.
func toolCallName(calls []chat.ToolCall, id string) string {
	for _, tc := range calls {
		if tc.ID == id {
			return tc.Function.Name
		}
	}
	return "tool"
}

// removedResultNotice tells the user a tool result was dropped to fit the context window.
func removedResultNotice(name, removed string) string {
	return fmt.Sprintf("[removed the %s result (%s) from the request: it was over the model's context limit; retrying]", name, removed)
}
