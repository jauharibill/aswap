package proxy

import (
	"bufio"
	"encoding/json"
	"fmt"
	"io"
	"strings"
)

// sseEvent is one Server-Sent Event.
type sseEvent struct {
	Event string
	Data  string
}

// readSSE reads one event, joining multi-line data fields. io.EOF is
// returned when the stream ends.
func readSSE(r *bufio.Reader) (sseEvent, error) {
	var ev sseEvent
	var data []string
	for {
		line, err := r.ReadString('\n')
		if err != nil && err != io.EOF {
			return ev, err
		}
		line = strings.TrimRight(line, "\r\n")
		switch {
		case line == "":
			ev.Data = strings.Join(data, "\n")
			if ev.Data != "" || ev.Event != "" {
				return ev, nil
			}
		case strings.HasPrefix(line, ":"):
			// comment / keep-alive
		case strings.HasPrefix(line, "event:"):
			ev.Event = strings.TrimSpace(strings.TrimPrefix(line, "event:"))
		case strings.HasPrefix(line, "data:"):
			data = append(data, strings.TrimPrefix(strings.TrimPrefix(line, "data:"), " "))
		}
		if err == io.EOF {
			ev.Data = strings.Join(data, "\n")
			if ev.Data == "" && ev.Event == "" {
				return ev, io.EOF
			}
			return ev, nil
		}
	}
}

// sseWriter writes events and flushes after each one.
type sseWriter struct {
	w io.Writer
	f interface{ Flush() }
}

func newSSEWriter(w io.Writer) *sseWriter {
	sw := &sseWriter{w: w}
	if f, ok := w.(interface{ Flush() }); ok {
		sw.f = f
	}
	return sw
}

func (s *sseWriter) write(event string, data []byte) error {
	if event != "" {
		if _, err := fmt.Fprintf(s.w, "event: %s\n", event); err != nil {
			return err
		}
	}
	if _, err := fmt.Fprintf(s.w, "data: %s\n\n", data); err != nil {
		return err
	}
	if s.f != nil {
		s.f.Flush()
	}
	return nil
}

func (s *sseWriter) writeJSON(event string, v any) error {
	b, err := json.Marshal(v)
	if err != nil {
		return err
	}
	return s.write(event, b)
}

func (s *sseWriter) writeOpenAI(v any) error {
	return s.writeJSON("", v)
}

// contentBlockStart builds the payload of a content_block_start event.
func contentBlockStart(index int, block AnthropicBlock) map[string]any {
	return map[string]any{
		"type":          "content_block_start",
		"index":         index,
		"content_block": block,
	}
}
