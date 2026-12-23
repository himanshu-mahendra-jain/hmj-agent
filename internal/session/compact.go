package session

import (
	"errors"
	"fmt"
	"slices"
	"time"

	"hmj-agent/v2/internal/chat"
)

// CompactAtTokens is the context size, in tokens, above which a conversation is compacted: once
// its turn has ended, or between two steps of a turn that runs past it. A turn the provider
// refused as too long for the model is followed by a compaction whatever the size.
const CompactAtTokens = 400_000

// ContinueAfterCompaction is the user message that follows a compaction made while a turn runs.
// The compaction replaced the turn's own messages too, so the model is told to go on from its
// summary.
const ContinueAfterCompaction = "[The conversation was compacted while you were working on this request. Continue the work from your summary above.]"

// ErrCompactionOutdated is returned by ApplyCompaction when the conversation does not start with
// the messages the compaction was made from, because it changed while the compaction ran.
var ErrCompactionOutdated = errors.New("the conversation changed while it was being compacted")

// EstimateTokens approximates the size of the conversation in tokens. When the provider has
// reported the prompt size of an earlier request (SetPromptTokens), that measured size is the
// baseline and only the messages appended since are estimated, at four bytes per token, which is
// close for English prose and somewhat low for code.
func (c *Conversation) EstimateTokens() int {
	if c.LastPromptTokens > 0 && c.TokenMarkIndex >= 0 && c.TokenMarkIndex <= len(c.Messages) {
		return c.LastPromptTokens + messageBytes(c.Messages[c.TokenMarkIndex:])/4
	}
	return messageBytes(c.Messages) / 4
}

// messageBytes counts the content, tool-call and compaction bytes of msgs.
func messageBytes(msgs []chat.Message) int {
	n := 0
	for i := range msgs {
		m := &msgs[i]
		n += len(m.Content)
		for _, tc := range m.ToolCalls {
			n += len(tc.Function.Name) + len(tc.Function.Arguments)
		}
		if b := m.CompactionBlock(); b != nil {
			n += len(b.Text) + len(b.Data)
		}
	}
	return n
}

// NeedsCompaction reports whether the conversation is over CompactAtTokens and has something to
// compact.
func (c *Conversation) NeedsCompaction() bool {
	return c.EstimateTokens() > CompactAtTokens && c.CanCompact()
}

// CanCompact reports whether the conversation has something to compact: messages after its system
// prompt other than a compaction alone.
func (c *Conversation) CanCompact() bool {
	return c.CanCompactBefore(len(c.Messages))
}

// CanCompactBefore reports whether the first upTo messages have something to compact, as
// CanCompact does for all of them.
func (c *Conversation) CanCompactBefore(upTo int) bool {
	start := c.historyStart()
	if upTo <= start || upTo > len(c.Messages) {
		return false
	}
	rest := c.Messages[start:upTo]
	return len(rest) > 1 || rest[0].CompactionBlock() == nil
}

// IsCompacted reports whether the conversation has been compacted: its history starts with a
// compaction instead of its first turn.
func (c *Conversation) IsCompacted() bool {
	start := c.historyStart()
	return start < len(c.Messages) && c.Messages[start].CompactionBlock() != nil
}

// historyStart returns the index of the first message after the system prompt.
func (c *Conversation) historyStart() int {
	if len(c.Messages) > 0 && c.Messages[0].Role == "system" {
		return 1
	}
	return 0
}

// ApplyCompaction replaces the first upTo messages, the ones the compaction was made from, with
// compacted, keeping the system prompt and any message appended since. The replaced messages are
// archived first for /history. It returns ErrCompactionOutdated, and changes nothing, when the
// conversation has fewer messages than that. When archiving fails the compaction is applied all
// the same, and the error returned wraps ErrHistoryNotSaved.
//
// The conversation's tool definitions and DropInvalidThinking are cleared too: no earlier reasoning
// is left, so the next request can send the tools this version of hmj has, and nothing has to be
// left out.
func (c *Conversation) ApplyCompaction(compacted chat.Message, upTo int) error {
	start := c.historyStart()
	if upTo < start || upTo > len(c.Messages) {
		return ErrCompactionOutdated
	}
	archiveErr := c.archive(c.Messages[start:upTo])
	c.Messages = slices.Concat(c.Messages[:start], []chat.Message{compacted}, c.Messages[upTo:])
	c.Tools = nil
	c.DropInvalidThinking = false
	c.resetTokenMark()
	c.UpdatedAt = time.Now()
	if archiveErr != nil {
		return fmt.Errorf("%w: %w", ErrHistoryNotSaved, archiveErr)
	}
	return nil
}
