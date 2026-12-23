package chat

import (
	"bufio"
	"bytes"
	"io"
	"strings"
	"sync"
)

var dataPrefix = []byte("data:")
var eventPrefix = []byte("event:")

var sseBufferPool = sync.Pool{
	New: func() any {
		b := make([]byte, 64*1024)
		return &b
	},
}

// maxSSELineBytes is the longest line of a stream that is read. One line can be a whole item, such
// as a tool call that writes a large file or the encrypted reasoning of a long step.
const maxSSELineBytes = 64 << 20

// ReadSSE reads an SSE stream and passes each event's type and data to onEvent.
func ReadSSE(r io.Reader, onEvent func(eventType, data string) error) error {
	bufPtr := sseBufferPool.Get().(*[]byte)
	defer sseBufferPool.Put(bufPtr)

	scanner := bufio.NewScanner(r)
	scanner.Buffer(*bufPtr, maxSSELineBytes)

	var (
		eventType string
		data      bytes.Buffer
	)

	for scanner.Scan() {
		line := scanner.Bytes()

		if len(line) == 0 {
			if data.Len() > 0 {
				if err := onEvent(eventType, data.String()); err != nil {
					return err
				}
				data.Reset()
			}
			// An event without data is dropped, and its type does not carry over to the next.
			eventType = ""
			continue
		}

		if after, ok := bytes.CutPrefix(line, eventPrefix); ok {
			ev := after
			eventType = strings.TrimSpace(string(ev))
			continue
		}

		if after, ok := bytes.CutPrefix(line, dataPrefix); ok {
			value := after
			if len(value) > 0 && value[0] == ' ' {
				value = value[1:]
			}
			if data.Len() > 0 {
				data.WriteByte('\n')
			}
			data.Write(value)
		}
	}

	if err := scanner.Err(); err != nil {
		return err
	}

	if data.Len() > 0 {
		return onEvent(eventType, data.String())
	}

	return nil
}
