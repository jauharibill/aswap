package proxy

import (
	"bytes"
	"strings"
	"testing"
)

func TestStreamOpenAIToAnthropic(t *testing.T) {
	in := strings.Join([]string{
		`data: {"id":"chatcmpl-1","model":"m","choices":[{"index":0,"delta":{"role":"assistant"},"finish_reason":null}]}`,
		``,
		`data: {"id":"chatcmpl-1","model":"m","choices":[{"index":0,"delta":{"content":"Hel"},"finish_reason":null}]}`,
		``,
		`data: {"id":"chatcmpl-1","model":"m","choices":[{"index":0,"delta":{"content":"lo"},"finish_reason":null}]}`,
		``,
		`data: {"id":"chatcmpl-1","model":"m","choices":[{"index":0,"delta":{"tool_calls":[{"index":0,"id":"call_1","type":"function","function":{"name":"get","arguments":"{\"a\""}}]},"finish_reason":null}]}`,
		``,
		`data: {"id":"chatcmpl-1","model":"m","choices":[{"index":0,"delta":{"tool_calls":[{"index":0,"function":{"arguments":":1}"}}]},"finish_reason":"tool_calls"}]}`,
		``,
		`data: {"id":"chatcmpl-1","model":"m","choices":[],"usage":{"prompt_tokens":5,"completion_tokens":7,"total_tokens":12}}`,
		``,
		`data: [DONE]`,
		``,
	}, "\n")

	var out bytes.Buffer
	if err := StreamOpenAIToAnthropic(strings.NewReader(in), &out, "claude-x"); err != nil {
		t.Fatal(err)
	}
	got := out.String()
	for _, want := range []string{
		"event: message_start",
		`"model":"claude-x"`,
		"event: content_block_start",
		`"text":"Hel"`,
		`"text":"lo"`,
		`"type":"text_delta"`,
		`"type":"tool_use"`,
		`"name":"get"`,
		`"partial_json":"{\"a\":1}"`,
		`"stop_reason":"tool_use"`,
		`"output_tokens":7`,
		"event: message_stop",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("stream missing %q\n%s", want, got)
		}
	}
	if strings.Contains(got, "[DONE]") {
		t.Error("Anthropic streams must not carry an OpenAI [DONE] marker")
	}
	if strings.Index(got, "content_block_start") > strings.Index(got, "tool_use") {
		t.Error("blocks must start before their deltas")
	}
}

func TestStreamAnthropicToOpenAI(t *testing.T) {
	in := strings.Join([]string{
		`event: message_start`,
		`data: {"type":"message_start","message":{"id":"msg_1","model":"claude-x","usage":{"input_tokens":3,"output_tokens":0}}}`,
		``,
		`event: content_block_start`,
		`data: {"type":"content_block_start","index":0,"content_block":{"type":"text","text":""}}`,
		``,
		`event: content_block_delta`,
		`data: {"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"Hi"}}`,
		``,
		`event: content_block_start`,
		`data: {"type":"content_block_start","index":1,"content_block":{"type":"tool_use","id":"tu_1","name":"get","input":{}}}`,
		``,
		`event: content_block_delta`,
		`data: {"type":"content_block_delta","index":1,"delta":{"type":"input_json_delta","partial_json":"{\"a\":1}"}}`,
		``,
		`event: message_delta`,
		`data: {"type":"message_delta","delta":{"stop_reason":"tool_use"},"usage":{"output_tokens":9}}`,
		``,
		`event: message_stop`,
		`data: {"type":"message_stop"}`,
		``,
	}, "\n")

	var out bytes.Buffer
	if err := StreamAnthropicToOpenAI(strings.NewReader(in), &out, "claude-x"); err != nil {
		t.Fatal(err)
	}
	got := out.String()
	for _, want := range []string{
		`"object":"chat.completion.chunk"`,
		`"role":"assistant"`,
		`"content":"Hi"`,
		`"id":"tu_1"`,
		`"name":"get"`,
		`"arguments":"{\"a\":1}"`,
		`"finish_reason":"tool_calls"`,
		`"total_tokens":12`,
		`data: [DONE]`,
	} {
		if !strings.Contains(got, want) {
			t.Errorf("stream missing %q\n%s", want, got)
		}
	}
}

func TestStreamErrorEventIsTranslated(t *testing.T) {
	in := "data: {\"id\":\"c1\",\"choices\":[],\"error\":{\"message\":\"rate limited\",\"type\":\"rate_limit\"}}\n\ndata: [DONE]\n\n"
	var out bytes.Buffer
	if err := StreamOpenAIToAnthropic(strings.NewReader(in), &out, "m"); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), `event: error`) || !strings.Contains(out.String(), "rate_limit_error") {
		t.Fatalf("error not translated:\n%s", out.String())
	}
}

func TestStreamAnthropicToOpenAIReportsCache(t *testing.T) {
	in := strings.Join([]string{
		`event: message_start`,
		`data: {"type":"message_start","message":{"id":"msg_1","model":"claude-x","usage":{"input_tokens":4,"cache_read_input_tokens":1000,"cache_creation_input_tokens":20,"output_tokens":0}}}`,
		``,
		`event: content_block_start`,
		`data: {"type":"content_block_start","index":0,"content_block":{"type":"text","text":""}}`,
		``,
		`event: content_block_delta`,
		`data: {"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"OK"}}`,
		``,
		`event: message_delta`,
		`data: {"type":"message_delta","delta":{"stop_reason":"end_turn"},"usage":{"output_tokens":2}}`,
		``,
		`event: message_stop`,
		`data: {"type":"message_stop"}`,
		``,
	}, "\n")
	var out bytes.Buffer
	if err := StreamAnthropicToOpenAI(strings.NewReader(in), &out, "claude-x"); err != nil {
		t.Fatal(err)
	}
	got := out.String()
	for _, want := range []string{`"prompt_tokens":1024`, `"cached_tokens":1000`, `"total_tokens":1026`} {
		if !strings.Contains(got, want) {
			t.Errorf("stream missing %q\n%s", want, got)
		}
	}
}
