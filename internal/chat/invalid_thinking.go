package chat

import (
	"context"
	"errors"
	"net/http"
	"strings"
)

// anthropicThinkingBindingBeta is the beta that a request needs to say what happens to thinking
// blocks that are not valid for it.
const anthropicThinkingBindingBeta = "thinking-binding-controls-2026-08-01"

// invalidThinkingMarker is the part of Anthropic's error message that names this failure. The
// error has no code of its own, and Anthropic says to match this sentence only, because the rest
// of the message can change.
const invalidThinkingMarker = "The block is bound to a different conversation"

type thinkingDropKey struct{}

// WithThinkingDrop returns ctx carrying drop, which says whether the Anthropic requests made with
// ctx leave out invalid thinking blocks. Claude accepts a thinking block only while the system
// prompt, the tools and the messages before it are the ones it was given. When the API rejects a
// request because one is not, *drop is set to true and the request is sent once more without the
// invalid blocks.
//
// The caller keeps *drop with the conversation, since its history still has the blocks and every
// later request would be rejected in the same way.
func WithThinkingDrop(ctx context.Context, drop *bool) context.Context {
	return context.WithValue(ctx, thinkingDropKey{}, drop)
}

// thinkingDropFrom returns the setting WithThinkingDrop put in ctx, or a false one.
func thinkingDropFrom(ctx context.Context) *bool {
	if drop, ok := ctx.Value(thinkingDropKey{}).(*bool); ok {
		return drop
	}
	return new(bool)
}

// isInvalidThinking reports whether err is Anthropic's refusal of a thinking block whose system
// prompt, tools or earlier messages have changed.
func isInvalidThinking(err error) bool {
	statusErr, ok := errors.AsType[*StatusError](err)
	return ok && statusErr.Code == http.StatusBadRequest && strings.Contains(statusErr.Body, invalidThinkingMarker)
}

// dropInvalidThinking makes the API leave out thinking blocks that are not valid for the request
// instead of rejecting it. The setting belongs to adaptive thinking, so a request that does not
// configure thinking gets that type. This changes nothing else, because the models that check
// their thinking blocks think adaptively when a request says nothing.
func (r *anthropicRequest) dropInvalidThinking() {
	thinking := anthropicThinking{Type: "adaptive"}
	if r.Thinking != nil {
		thinking = *r.Thinking
	}
	thinking.BlockBinding = &anthropicBlockBinding{PrefixMismatchBehavior: "drop_block"}
	r.Thinking = &thinking
}
