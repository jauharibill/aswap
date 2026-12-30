package proxy

import (
	"encoding/json"
	"fmt"
	"strings"
	"time"
)

// ---- small JSON helpers ------------------------------------------------

func rawJSON(v any) json.RawMessage {
	b, err := json.Marshal(v)
	if err != nil {
		return json.RawMessage("null")
	}
	return b
}

func textParts(parts []map[string]any) string {
	var b strings.Builder
	for _, p := range parts {
		if t, _ := p["text"].(string); t != "" {
			if b.Len() > 0 {
				b.WriteString("\n")
			}
			b.WriteString(t)
		}
	}
	return b.String()
}

// ---- Anthropic request -> OpenAI request -------------------------------

// AnthropicToOpenAI converts an Anthropic Messages request into an
// OpenAI chat completions request for the given upstream model.
func AnthropicToOpenAI(req *AnthropicRequest, model string) (*OpenAIRequest, error) {
	system, err := decodeAnthropicSystem(req.System)
	if err != nil {
		return nil, err
	}
	out := &OpenAIRequest{
		Model:       model,
		Temperature: req.Temperature,
		TopP:        req.TopP,
		Stream:      req.Stream,
	}
	if req.Stream {
		out.StreamOptions = &StreamOptions{IncludeUsage: true}
	}
	if req.MaxTokens > 0 {
		if isReasoningModel(model) {
			out.MaxCompletionTokens = &req.MaxTokens
		} else {
			out.MaxTokens = &req.MaxTokens
		}
	}
	if len(req.StopSequences) > 0 {
		out.Stop = rawJSON(req.StopSequences)
	}
	for _, t := range req.Tools {
		var tool OpenAITool
		tool.Type = "function"
		tool.Function.Name = t.Name
		tool.Function.Description = t.Description
		tool.Function.Parameters = t.InputSchema
		if len(tool.Function.Parameters) == 0 {
			tool.Function.Parameters = json.RawMessage(`{"type":"object","properties":{}}`)
		}
		out.Tools = append(out.Tools, tool)
	}
	if tc := anthropicToolChoice(req.ToolChoice); len(tc) > 0 {
		out.ToolChoice = tc
	}

	if system != "" {
		out.Messages = append(out.Messages, OpenAIMessage{Role: "system", Content: rawJSON(system)})
	}
	for _, m := range req.Messages {
		blocks, err := decodeAnthropicContent(m.Content)
		if err != nil {
			return nil, err
		}
		if m.Role == "assistant" {
			var text strings.Builder
			var calls []OpenAIToolCall
			for _, b := range blocks {
				switch b.Type {
				case "text":
					text.WriteString(b.Text)
				case "thinking":
					// OpenAI has no portable thinking block; drop it.
				case "tool_use":
					calls = append(calls, OpenAIToolCall{
						ID:   b.ID,
						Type: "function",
						Function: OpenAIFunction{
							Name:      b.Name,
							Arguments: argumentsString(b.Input),
						},
					})
				}
			}
			msg := OpenAIMessage{Role: "assistant"}
			if s := text.String(); s != "" {
				msg.Content = rawJSON(s)
			}
			if len(calls) > 0 {
				msg.ToolCalls = calls
			}
			out.Messages = append(out.Messages, msg)
			continue
		}
		// A user turn may mix text, images and tool results. OpenAI wants
		// each tool_result as its own "tool" message, so they are split
		// out in order and the remaining parts become one user message.
		var parts []map[string]any
		flush := func() {
			if len(parts) == 0 {
				return
			}
			msg := OpenAIMessage{Role: "user"}
			if len(parts) == 1 {
				if t, ok := parts[0]["text"].(string); ok {
					msg.Content = rawJSON(t)
				}
			}
			if len(msg.Content) == 0 {
				msg.Content = rawJSON(parts)
			}
			out.Messages = append(out.Messages, msg)
			parts = nil
		}
		for _, b := range blocks {
			switch b.Type {
			case "text":
				if b.Text != "" {
					parts = append(parts, map[string]any{"type": "text", "text": b.Text})
				}
			case "image":
				if u := anthropicImageURL(b); u != "" {
					parts = append(parts, map[string]any{"type": "image_url", "image_url": map[string]any{"url": u}})
				}
			case "tool_result":
				flush()
				out.Messages = append(out.Messages, OpenAIMessage{
					Role:       "tool",
					ToolCallID: b.ToolUseID,
					Content:    rawJSON(toolResultText(b)),
				})
			}
		}
		flush()
	}
	return out, nil
}

func toolResultText(b AnthropicBlock) string {
	blocks, err := decodeAnthropicContent(b.Content)
	if err != nil {
		var s string
		if json.Unmarshal(b.Content, &s) == nil {
			return s
		}
		return string(b.Content)
	}
	var text strings.Builder
	for _, inner := range blocks {
		switch inner.Type {
		case "text":
			text.WriteString(inner.Text)
		case "image":
			text.WriteString("[image]")
		}
	}
	return text.String()
}

func anthropicImageURL(b AnthropicBlock) string {
	if b.Source == nil {
		return ""
	}
	switch b.Source.Type {
	case "base64":
		if b.Source.Data == "" {
			return ""
		}
		mt := b.Source.MediaType
		if mt == "" {
			mt = "image/png"
		}
		return "data:" + mt + ";base64," + b.Source.Data
	case "url":
		return b.Source.URL
	}
	return ""
}

func anthropicToolChoice(raw json.RawMessage) json.RawMessage {
	if len(raw) == 0 || string(raw) == "null" {
		return nil
	}
	var s string
	if json.Unmarshal(raw, &s) == nil {
		if s == "any" {
			return rawJSON("required")
		}
		return raw
	}
	var tc struct {
		Type string `json:"type"`
		Name string `json:"name"`
	}
	if err := json.Unmarshal(raw, &tc); err != nil {
		return nil
	}
	switch tc.Type {
	case "auto":
		return rawJSON("auto")
	case "any":
		return rawJSON("required")
	case "none":
		return rawJSON("none")
	case "tool":
		return rawJSON(map[string]any{"type": "function", "function": map[string]any{"name": tc.Name}})
	}
	return nil
}

func isReasoningModel(model string) bool {
	m := strings.ToLower(model)
	for _, p := range []string{"o1", "o3", "o4", "gpt-5", "deepseek-reasoner"} {
		if strings.HasPrefix(m, p) {
			return true
		}
	}
	return false
}

// argumentsString turns a tool_use input object into the JSON string that
// OpenAI's function calling expects.
func argumentsString(input json.RawMessage) string {
	if len(input) == 0 || string(input) == "null" {
		return "{}"
	}
	return string(input)
}

// ---- OpenAI request -> Anthropic request -------------------------------

// OpenAIToAnthropic converts a chat completions request into a Messages
// request for the given upstream model.
func OpenAIToAnthropic(req *OpenAIRequest, model string) (*AnthropicRequest, error) {
	out := &AnthropicRequest{
		Model:       model,
		Temperature: clampTemperature(req.Temperature),
		TopP:        req.TopP,
		Stream:      req.Stream,
	}
	if req.MaxTokens != nil && *req.MaxTokens > 0 {
		out.MaxTokens = *req.MaxTokens
	} else if req.MaxCompletionTokens != nil && *req.MaxCompletionTokens > 0 {
		out.MaxTokens = *req.MaxCompletionTokens
	} else {
		out.MaxTokens = 8192
	}
	if len(req.Stop) > 0 {
		var one string
		if json.Unmarshal(req.Stop, &one) == nil {
			if one != "" {
				out.StopSequences = []string{one}
			}
		} else {
			var many []string
			if json.Unmarshal(req.Stop, &many) == nil {
				out.StopSequences = many
			}
		}
	}
	for _, t := range req.Tools {
		if t.Type != "" && t.Type != "function" {
			continue
		}
		schema := t.Function.Parameters
		if len(schema) == 0 {
			schema = json.RawMessage(`{"type":"object","properties":{}}`)
		}
		desc := t.Function.Description
		schema, variants := flattenToolSchema(schema)
		if variants > 1 {
			desc += variantsNote(variants)
		}
		out.Tools = append(out.Tools, AnthropicTool{
			Name:        t.Function.Name,
			Description: desc,
			InputSchema: schema,
		})
	}
	if tc := openAIToolChoice(req.ToolChoice); len(tc) > 0 {
		out.ToolChoice = tc
	}

	var system []string
	var msgs []AnthropicMessage
	appendUser := func(blocks []AnthropicBlock) {
		if len(blocks) == 0 {
			return
		}
		if len(msgs) > 0 && msgs[len(msgs)-1].Role == "user" {
			existing, err := decodeAnthropicContent(msgs[len(msgs)-1].Content)
			if err == nil {
				blocks = append(existing, blocks...)
				msgs[len(msgs)-1].Content = rawJSON(blocks)
				return
			}
		}
		msgs = append(msgs, AnthropicMessage{Role: "user", Content: rawJSON(blocks)})
	}

	for _, m := range req.Messages {
		switch m.Role {
		case "system", "developer":
			text, _, err := decodeOpenAIContent(m.Content)
			if err != nil {
				return nil, err
			}
			if text != "" {
				system = append(system, text)
			}
		case "assistant":
			text, _, err := decodeOpenAIContent(m.Content)
			if err != nil {
				return nil, err
			}
			var blocks []AnthropicBlock
			if text != "" {
				blocks = append(blocks, AnthropicBlock{Type: "text", Text: text})
			}
			for _, c := range m.ToolCalls {
				input := json.RawMessage(c.Function.Arguments)
				if len(input) == 0 || !json.Valid(input) {
					input = json.RawMessage("{}")
				}
				blocks = append(blocks, AnthropicBlock{
					Type:  "tool_use",
					ID:    c.ID,
					Name:  c.Function.Name,
					Input: input,
				})
			}
			if len(blocks) > 0 {
				msgs = append(msgs, AnthropicMessage{Role: "assistant", Content: rawJSON(blocks)})
			}
		case "tool":
			text, _, err := decodeOpenAIContent(m.Content)
			if err != nil {
				return nil, err
			}
			appendUser([]AnthropicBlock{{
				Type:      "tool_result",
				ToolUseID: m.ToolCallID,
				Content:   rawJSON(text),
			}})
		default: // user
			text, parts, err := decodeOpenAIContent(m.Content)
			if err != nil {
				return nil, err
			}
			var blocks []AnthropicBlock
			if len(parts) > 0 {
				for _, p := range parts {
					switch p["type"] {
					case "text":
						if t, _ := p["text"].(string); t != "" {
							blocks = append(blocks, AnthropicBlock{Type: "text", Text: t})
						}
					case "image_url":
						if src := openAIImageSource(p); src != nil {
							blocks = append(blocks, AnthropicBlock{Type: "image", Source: src})
						}
					}
				}
			} else if text != "" {
				blocks = append(blocks, AnthropicBlock{Type: "text", Text: text})
			}
			appendUser(blocks)
		}
	}
	if len(system) > 0 {
		out.System = rawJSON([]AnthropicBlock{{
			Type:         "text",
			Text:         strings.Join(system, "\n\n"),
			CacheControl: ephemeral(),
		}})
	}
	out.Messages = msgs
	addCacheBreakpoints(out)
	return out, nil
}

// addCacheBreakpoints marks the prompt for Anthropic's prompt cache.
// OpenAI-dialect clients have no way to say where the cache should end,
// and without a cache_control marker Anthropic caches nothing, so every
// round of an agent loop pays for the whole prompt again. The system
// block (marked above), the last tool, the last message and the user
// message before it get a breakpoint: four, the API maximum. The last
// message moves the cache forward each round; the earlier user message
// keeps a hit when the last one changes.
func addCacheBreakpoints(req *AnthropicRequest) {
	if n := len(req.Tools); n > 0 {
		req.Tools[n-1].CacheControl = ephemeral()
	}
	marked := 0
	for i := len(req.Messages) - 1; i >= 0 && marked < 2; i-- {
		if marked == 1 && req.Messages[i].Role != "user" {
			continue
		}
		blocks, err := decodeAnthropicContent(req.Messages[i].Content)
		if err != nil {
			continue
		}
		j := len(blocks) - 1
		for j >= 0 && blocks[j].Type == "text" && blocks[j].Text == "" {
			j--
		}
		if j < 0 {
			continue
		}
		blocks[j].CacheControl = ephemeral()
		req.Messages[i].Content = rawJSON(blocks)
		marked++
	}
}

func openAIImageSource(part map[string]any) *AnthropicImageSource {
	raw, ok := part["image_url"]
	if !ok {
		return nil
	}
	obj, ok := raw.(map[string]any)
	if !ok {
		return nil
	}
	url, _ := obj["url"].(string)
	if strings.HasPrefix(url, "data:") {
		rest := strings.TrimPrefix(url, "data:")
		media, data, ok := strings.Cut(rest, ";base64,")
		if !ok {
			return nil
		}
		return &AnthropicImageSource{Type: "base64", MediaType: media, Data: data}
	}
	if url != "" {
		return &AnthropicImageSource{Type: "url", URL: url}
	}
	return nil
}

func openAIToolChoice(raw json.RawMessage) json.RawMessage {
	if len(raw) == 0 || string(raw) == "null" {
		return nil
	}
	var s string
	if json.Unmarshal(raw, &s) == nil {
		switch s {
		case "required":
			return rawJSON(map[string]any{"type": "any"})
		case "none":
			return rawJSON(map[string]any{"type": "none"})
		default:
			return rawJSON(map[string]any{"type": "auto"})
		}
	}
	var tc struct {
		Type     string `json:"type"`
		Function struct {
			Name string `json:"name"`
		} `json:"function"`
	}
	if err := json.Unmarshal(raw, &tc); err != nil {
		return nil
	}
	if tc.Type == "function" && tc.Function.Name != "" {
		return rawJSON(map[string]any{"type": "tool", "name": tc.Function.Name})
	}
	return nil
}

func clampTemperature(t *float64) *float64 {
	if t == nil {
		return nil
	}
	if *t > 1 {
		v := 1.0
		return &v
	}
	if *t < 0 {
		v := 0.0
		return &v
	}
	return t
}

// ---- responses ---------------------------------------------------------

// OpenAIToAnthropicResponse converts a chat completion into a Messages
// response.
func OpenAIToAnthropicResponse(resp *OpenAIResponse) *AnthropicResponse {
	out := &AnthropicResponse{
		ID:    "msg_" + strings.TrimPrefix(resp.ID, "chatcmpl-"),
		Type:  "message",
		Role:  "assistant",
		Model: resp.Model,
		Usage: AnthropicUsage{
			InputTokens:  resp.Usage.PromptTokens,
			OutputTokens: resp.Usage.CompletionTokens,
		},
	}
	if d := resp.Usage.PromptTokensDetails; d != nil && d.CachedTokens > 0 && d.CachedTokens <= resp.Usage.PromptTokens {
		out.Usage.InputTokens -= d.CachedTokens
		out.Usage.CacheReadInputTokens = d.CachedTokens
	}
	if out.ID == "msg_" {
		out.ID = fmt.Sprintf("msg_%d", time.Now().UnixNano())
	}
	if len(resp.Choices) > 0 {
		c := resp.Choices[0]
		if c.Message.Content != "" {
			out.Content = append(out.Content, AnthropicBlock{Type: "text", Text: c.Message.Content})
		}
		for _, tc := range c.Message.ToolCalls {
			out.Content = append(out.Content, AnthropicBlock{
				Type:  "tool_use",
				ID:    tc.ID,
				Name:  tc.Function.Name,
				Input: argumentsJSON(tc.Function.Arguments),
			})
		}
		if c.FinishReason != nil {
			reason := anthropicStopReason(*c.FinishReason)
			out.StopReason = &reason
		}
	}
	if len(out.Content) == 0 {
		out.Content = []AnthropicBlock{{Type: "text", Text: ""}}
	}
	return out
}

func argumentsJSON(args string) json.RawMessage {
	if args == "" {
		return json.RawMessage("{}")
	}
	if !json.Valid([]byte(args)) {
		return json.RawMessage("{}")
	}
	return json.RawMessage(args)
}

func anthropicStopReason(openai string) string {
	switch openai {
	case "length":
		return "max_tokens"
	case "tool_calls", "function_call":
		return "tool_use"
	case "stop":
		return "end_turn"
	case "content_filter":
		return "end_turn"
	default:
		if openai == "" {
			return "end_turn"
		}
		return openai
	}
}

func openAIStopReason(anthropic string) string {
	switch anthropic {
	case "max_tokens":
		return "length"
	case "tool_use":
		return "tool_calls"
	case "end_turn", "stop_sequence", "pause_turn", "refusal":
		return "stop"
	default:
		if anthropic == "" {
			return "stop"
		}
		return anthropic
	}
}

// AnthropicToOpenAIResponse converts a Messages response into a chat
// completion.
func AnthropicToOpenAIResponse(resp *AnthropicResponse) *OpenAIResponse {
	out := &OpenAIResponse{
		ID:      "chatcmpl-" + strings.TrimPrefix(resp.ID, "msg_"),
		Object:  "chat.completion",
		Created: time.Now().Unix(),
		Model:   resp.Model,
		Usage:   openAIUsageFromAnthropic(resp.Usage),
	}
	if out.ID == "chatcmpl-" {
		out.ID = fmt.Sprintf("chatcmpl-%d", time.Now().UnixNano())
	}
	var text strings.Builder
	var calls []OpenAIToolCall
	for _, b := range resp.Content {
		switch b.Type {
		case "text":
			text.WriteString(b.Text)
		case "tool_use":
			calls = append(calls, OpenAIToolCall{
				ID:   b.ID,
				Type: "function",
				Function: OpenAIFunction{
					Name:      b.Name,
					Arguments: argumentsString(b.Input),
				},
			})
		}
	}
	choice := OpenAIChoice{Index: 0, Message: OpenAIChoiceMsg{Role: "assistant", Content: text.String(), ToolCalls: calls}}
	if resp.StopReason != nil {
		reason := openAIStopReason(*resp.StopReason)
		choice.FinishReason = &reason
	}
	out.Choices = []OpenAIChoice{choice}
	out.Usage.TotalTokens = out.Usage.PromptTokens + out.Usage.CompletionTokens
	return out
}

// ---- errors ------------------------------------------------------------

// AnthropicErrorBody builds an Anthropic error envelope.
func AnthropicErrorBody(kind, message string) []byte {
	return rawJSON(AnthropicError{
		Type: "error",
		Error: struct {
			Type    string `json:"type"`
			Message string `json:"message"`
		}{Type: kind, Message: message},
	})
}

// OpenAIErrorEnvelope builds an OpenAI error envelope.
func OpenAIErrorBody(kind, message string) []byte {
	var e OpenAIError
	e.Error.Message = message
	e.Error.Type = kind
	return rawJSON(e)
}

// AnthropicErrorType maps an upstream status or error type to the
// Anthropic error type used in its envelope.
func AnthropicErrorType(status int, upstream string) string {
	u := strings.ToLower(upstream)
	switch {
	case status == 429 || strings.Contains(u, "rate") || strings.Contains(u, "quota"):
		return "rate_limit_error"
	case status == 401 || strings.Contains(u, "auth"):
		return "authentication_error"
	case status == 403 || strings.Contains(u, "permission"):
		return "permission_error"
	case status == 404 || strings.Contains(u, "not_found"):
		return "not_found_error"
	case status == 413 || strings.Contains(u, "too_large"):
		return "request_too_large"
	case status == 400 || status == 422:
		return "invalid_request_error"
	case status == 529 || strings.Contains(u, "overloaded"):
		return "overloaded_error"
	case status >= 500:
		return "api_error"
	case strings.Contains(u, "invalid") || strings.Contains(u, "bad_request"):
		return "invalid_request_error"
	}
	return "api_error"
}

// OpenAIErrorType maps an Anthropic error type to an OpenAI error type.
func OpenAIErrorType(status int, upstream string) string {
	u := strings.ToLower(upstream)
	switch {
	case status == 429 || strings.Contains(u, "rate"):
		return "rate_limit_error"
	case status == 401 || strings.Contains(u, "authentication"):
		return "authentication_error"
	case status == 403 || strings.Contains(u, "permission"):
		return "permission_error"
	case strings.Contains(u, "not_found"):
		return "not_found_error"
	case status >= 500:
		return "server_error"
	}
	return "invalid_request_error"
}

// EstimateAnthropicTokens approximates the input token count for an
// OpenAI-dialect upstream, which has no count_tokens endpoint.
func EstimateAnthropicTokens(req *AnthropicRequest) int {
	chars := 0
	if s, err := decodeAnthropicSystem(req.System); err == nil {
		chars += len(s)
	}
	for _, m := range req.Messages {
		blocks, err := decodeAnthropicContent(m.Content)
		if err != nil {
			chars += len(m.Content)
			continue
		}
		for _, b := range blocks {
			chars += len(b.Text) + len(b.Content) + len(b.Input) + len(b.Name)
		}
	}
	for _, t := range req.Tools {
		chars += len(t.Name) + len(t.Description) + len(t.InputSchema)
	}
	if chars < 4 {
		return chars
	}
	return chars / 4
}
