package proxy

import (
	"bufio"
	"encoding/json"
	"fmt"
	"io"
	"strings"
)

// openAIChunk is one SSE chunk of a streaming chat completion.
type openAIChunk struct {
	ID      string `json:"id"`
	Object  string `json:"object"`
	Created int64  `json:"created"`
	Model   string `json:"model"`
	Choices []struct {
		Index int `json:"index"`
		Delta struct {
			Role             string           `json:"role,omitempty"`
			Content          string           `json:"content,omitempty"`
			ReasoningContent string           `json:"reasoning_content,omitempty"`
			ToolCalls        []OpenAIToolCall `json:"tool_calls,omitempty"`
		} `json:"delta"`
		FinishReason *string `json:"finish_reason"`
	} `json:"choices"`
	Usage *OpenAIUsage `json:"usage,omitempty"`
	Error *struct {
		Message string `json:"message"`
		Type    string `json:"type"`
	} `json:"error,omitempty"`
}

type pendingToolCall struct {
	id   string
	name string
	args strings.Builder
}

// StreamOpenAIToAnthropic translates an OpenAI SSE stream into Anthropic
// Messages events. Tool calls are buffered and emitted when the stream
// ends, because Anthropic's format does not allow two open blocks.
func StreamOpenAIToAnthropic(r io.Reader, w io.Writer, model string) error {
	br := bufio.NewReader(r)
	out := newSSEWriter(w)

	id := ""
	started := false
	textOpen := false
	nextIndex := 0
	textIndex := -1
	stopReason := "end_turn"
	usage := OpenAIUsage{}
	tools := map[int]*pendingToolCall{}

	start := func(chunkID string) error {
		if started {
			return nil
		}
		started = true
		if chunkID != "" {
			id = "msg_" + strings.TrimPrefix(chunkID, "chatcmpl-")
		}
		if id == "" {
			id = "msg_aswap"
		}
		return out.writeJSON("message_start", map[string]any{
			"type": "message_start",
			"message": map[string]any{
				"id":            id,
				"type":          "message",
				"role":          "assistant",
				"model":         model,
				"content":       []any{},
				"stop_reason":   nil,
				"stop_sequence": nil,
				"usage":         map[string]any{"input_tokens": 0, "output_tokens": 0},
			},
		})
	}
	openText := func() error {
		if textOpen {
			return nil
		}
		textOpen = true
		textIndex = nextIndex
		nextIndex++
		return out.writeJSON("content_block_start", contentBlockStart(textIndex, AnthropicBlock{Type: "text", Text: ""}))
	}

	for {
		ev, err := readSSE(br)
		if err == io.EOF {
			break
		}
		if err != nil {
			return err
		}
		if strings.TrimSpace(ev.Data) == "[DONE]" {
			break
		}
		var chunk openAIChunk
		if err := json.Unmarshal([]byte(ev.Data), &chunk); err != nil {
			continue // some providers send keep-alives that are not JSON
		}
		if err := start(chunk.ID); err != nil {
			return err
		}
		if chunk.Error != nil {
			return out.writeJSON("error", map[string]any{
				"type": "error",
				"error": map[string]any{
					"type":    AnthropicErrorType(0, chunk.Error.Type),
					"message": chunk.Error.Message,
				},
			})
		}
		if chunk.Usage != nil && chunk.Usage.TotalTokens > 0 {
			usage = *chunk.Usage
		}
		for _, ch := range chunk.Choices {
			if ch.Delta.Content != "" {
				if err := openText(); err != nil {
					return err
				}
				if err := out.writeJSON("content_block_delta", map[string]any{
					"type":  "content_block_delta",
					"index": textIndex,
					"delta": map[string]any{"type": "text_delta", "text": ch.Delta.Content},
				}); err != nil {
					return err
				}
			}
			for _, tc := range ch.Delta.ToolCalls {
				idx := 0
				if tc.Index != nil {
					idx = *tc.Index
				}
				acc := tools[idx]
				if acc == nil {
					acc = &pendingToolCall{}
					tools[idx] = acc
				}
				if tc.ID != "" {
					acc.id = tc.ID
				}
				if tc.Function.Name != "" {
					acc.name = tc.Function.Name
				}
				acc.args.WriteString(tc.Function.Arguments)
			}
			if ch.FinishReason != nil && *ch.FinishReason != "" {
				stopReason = anthropicStopReason(*ch.FinishReason)
			}
		}
	}
	if err := start(""); err != nil {
		return err
	}
	if textOpen {
		if err := out.writeJSON("content_block_stop", map[string]any{"type": "content_block_stop", "index": textIndex}); err != nil {
			return err
		}
	}
	for i := 0; i < len(tools); i++ {
		acc := tools[i]
		if acc == nil {
			continue
		}
		if acc.name == "" {
			continue
		}
		idx := nextIndex
		nextIndex++
		toolID := acc.id
		if toolID == "" {
			toolID = fmt.Sprintf("toolu_%d_%d", idx, len(acc.name))
		}
		if err := out.writeJSON("content_block_start", contentBlockStart(idx, AnthropicBlock{
			Type: "tool_use", ID: toolID, Name: acc.name, Input: json.RawMessage("{}"),
		})); err != nil {
			return err
		}
		if args := acc.args.String(); args != "" {
			if err := out.writeJSON("content_block_delta", map[string]any{
				"type":  "content_block_delta",
				"index": idx,
				"delta": map[string]any{"type": "input_json_delta", "partial_json": args},
			}); err != nil {
				return err
			}
		}
		if err := out.writeJSON("content_block_stop", map[string]any{"type": "content_block_stop", "index": idx}); err != nil {
			return err
		}
	}
	if stopReason == "end_turn" && len(tools) > 0 {
		stopReason = "tool_use"
	}
	if err := out.writeJSON("message_delta", map[string]any{
		"type":  "message_delta",
		"delta": map[string]any{"stop_reason": stopReason, "stop_sequence": nil},
		"usage": map[string]any{"output_tokens": usage.CompletionTokens},
	}); err != nil {
		return err
	}
	return out.writeJSON("message_stop", map[string]any{"type": "message_stop"})
}

// anthropicStreamChunk is one SSE event of a streaming Messages response.
type anthropicStreamChunk struct {
	Type    string `json:"type"`
	Index   int    `json:"index"`
	Message *struct {
		ID    string         `json:"id"`
		Model string         `json:"model"`
		Usage AnthropicUsage `json:"usage"`
	} `json:"message,omitempty"`
	ContentBlock *AnthropicBlock `json:"content_block,omitempty"`
	Delta        *struct {
		Type        string `json:"type"`
		Text        string `json:"text,omitempty"`
		PartialJSON string `json:"partial_json,omitempty"`
		StopReason  string `json:"stop_reason,omitempty"`
	} `json:"delta,omitempty"`
	Usage *AnthropicUsage `json:"usage,omitempty"`
	Error *struct {
		Type    string `json:"type"`
		Message string `json:"message"`
	} `json:"error,omitempty"`
}

// StreamAnthropicToOpenAI translates a streaming Messages response into
// OpenAI chat completion chunks.
func StreamAnthropicToOpenAI(r io.Reader, w io.Writer, model string) error {
	br := bufio.NewReader(r)
	out := newSSEWriter(w)

	started := false
	id := ""
	respModel := model
	toolIndex := 0
	finish := "stop"
	usage := AnthropicUsage{}

	start := func() error {
		if started {
			return nil
		}
		started = true
		if id == "" {
			id = "chatcmpl-aswap"
		}
		return out.writeOpenAI(map[string]any{
			"id":      id,
			"object":  "chat.completion.chunk",
			"created": 0,
			"model":   respModel,
			"choices": []any{map[string]any{
				"index":         0,
				"delta":         map[string]any{"role": "assistant"},
				"finish_reason": nil,
			}},
		})
	}

	for {
		ev, err := readSSE(br)
		if err == io.EOF {
			break
		}
		if err != nil {
			return err
		}
		var chunk anthropicStreamChunk
		if err := json.Unmarshal([]byte(ev.Data), &chunk); err != nil {
			continue
		}
		switch chunk.Type {
		case "message_start":
			if chunk.Message != nil {
				id = "chatcmpl-" + strings.TrimPrefix(chunk.Message.ID, "msg_")
				usage = chunk.Message.Usage
			}
			if err := start(); err != nil {
				return err
			}
		case "content_block_start":
			if err := start(); err != nil {
				return err
			}
			if chunk.ContentBlock == nil {
				continue
			}
			if chunk.ContentBlock.Type == "tool_use" {
				b := chunk.ContentBlock
				if err := out.writeOpenAI(map[string]any{
					"id":      id,
					"object":  "chat.completion.chunk",
					"created": 0,
					"model":   respModel,
					"choices": []any{map[string]any{
						"index": 0,
						"delta": map[string]any{"tool_calls": []any{map[string]any{
							"index":    toolIndex,
							"id":       b.ID,
							"type":     "function",
							"function": map[string]any{"name": b.Name, "arguments": ""},
						}}},
						"finish_reason": nil,
					}},
				}); err != nil {
					return err
				}
				toolIndex++
			}
		case "content_block_delta":
			if chunk.Delta == nil {
				continue
			}
			switch chunk.Delta.Type {
			case "text_delta":
				if err := out.writeOpenAI(map[string]any{
					"id":      id,
					"object":  "chat.completion.chunk",
					"created": 0,
					"model":   respModel,
					"choices": []any{map[string]any{
						"index":         0,
						"delta":         map[string]any{"content": chunk.Delta.Text},
						"finish_reason": nil,
					}},
				}); err != nil {
					return err
				}
			case "input_json_delta":
				if err := out.writeOpenAI(map[string]any{
					"id":      id,
					"object":  "chat.completion.chunk",
					"created": 0,
					"model":   respModel,
					"choices": []any{map[string]any{
						"index": 0,
						"delta": map[string]any{"tool_calls": []any{map[string]any{
							"index":    maxInt(toolIndex-1, 0),
							"function": map[string]any{"arguments": chunk.Delta.PartialJSON},
						}}},
						"finish_reason": nil,
					}},
				}); err != nil {
					return err
				}
			}
		case "message_delta":
			if chunk.Delta != nil && chunk.Delta.StopReason != "" {
				finish = openAIStopReason(chunk.Delta.StopReason)
			}
			if u := chunk.Usage; u != nil {
				usage.OutputTokens = u.OutputTokens
				// Newer API versions repeat the input counts here.
				if u.InputTokens > 0 || u.CacheReadInputTokens > 0 || u.CacheCreationInputTokens > 0 {
					usage.InputTokens = u.InputTokens
					usage.CacheReadInputTokens = u.CacheReadInputTokens
					usage.CacheCreationInputTokens = u.CacheCreationInputTokens
				}
			}
		case "message_stop":
			if err := out.writeOpenAI(map[string]any{
				"id":      id,
				"object":  "chat.completion.chunk",
				"created": 0,
				"model":   respModel,
				"choices": []any{map[string]any{
					"index":         0,
					"delta":         map[string]any{},
					"finish_reason": finish,
				}},
			}); err != nil {
				return err
			}
			if err := out.writeOpenAI(map[string]any{
				"id":      id,
				"object":  "chat.completion.chunk",
				"created": 0,
				"model":   respModel,
				"choices": []any{},
				"usage":   openAIUsageFromAnthropic(usage),
			}); err != nil {
				return err
			}
			return out.write("", []byte("[DONE]"))
		case "error":
			msg := "upstream stream error"
			typ := ""
			if chunk.Error != nil {
				msg = chunk.Error.Message
				typ = chunk.Error.Type
			}
			if err := out.writeOpenAI(map[string]any{
				"error": map[string]any{
					"message": msg,
					"type":    OpenAIErrorType(0, typ),
				},
			}); err != nil {
				return err
			}
			return out.write("", []byte("[DONE]"))
		}
	}
	// Some upstreams close without message_stop: finish the stream anyway.
	if started {
		if err := out.writeOpenAI(map[string]any{
			"id":      id,
			"object":  "chat.completion.chunk",
			"created": 0,
			"model":   respModel,
			"choices": []any{map[string]any{
				"index":         0,
				"delta":         map[string]any{},
				"finish_reason": finish,
			}},
		}); err != nil {
			return err
		}
	}
	return out.write("", []byte("[DONE]"))
}

func maxInt(a, b int) int {
	if a > b {
		return a
	}
	return b
}
