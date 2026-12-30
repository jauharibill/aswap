package proxy

import (
	"encoding/json"
	"reflect"
	"strings"
	"testing"
)

func TestFlattenToolSchemaAnyOf(t *testing.T) {
	raw := json.RawMessage(`{
	  "$schema":"http://json-schema.org/draft-07/schema#",
	  "anyOf":[
	    {"type":"object","properties":{"a":{"type":"string"},"shared":{"type":"integer"}},"required":["a","shared"]},
	    {"type":"object","properties":{"b":{"type":"string"},"shared":{"type":"number"}},"required":["b","shared"]}
	  ]}`)
	out, n := flattenToolSchema(raw)
	if n != 2 {
		t.Fatalf("variants = %d, want 2", n)
	}
	var s map[string]any
	if err := json.Unmarshal(out, &s); err != nil {
		t.Fatal(err)
	}
	if _, ok := s["anyOf"]; ok {
		t.Fatalf("anyOf still present: %s", out)
	}
	if s["type"] != "object" || s["$schema"] == nil {
		t.Fatalf("type/$schema: %s", out)
	}
	props := s["properties"].(map[string]any)
	if props["a"] == nil || props["b"] == nil {
		t.Fatalf("properties not merged: %s", out)
	}
	if props["shared"].(map[string]any)["type"] != "integer" {
		t.Fatalf("first definition should win: %s", out)
	}
	if !reflect.DeepEqual(s["required"], []any{"shared"}) {
		t.Fatalf("required = %v, want [shared]", s["required"])
	}
}

func TestFlattenToolSchemaAllOf(t *testing.T) {
	raw := json.RawMessage(`{"allOf":[
	  {"properties":{"a":{"type":"string"}},"required":["a"]},
	  {"properties":{"b":{"type":"string"}},"required":["b"]}]}`)
	out, n := flattenToolSchema(raw)
	if n != 0 {
		t.Fatalf("variants = %d, want 0", n)
	}
	var s map[string]any
	_ = json.Unmarshal(out, &s)
	if _, ok := s["allOf"]; ok {
		t.Fatalf("allOf still present: %s", out)
	}
	if !reflect.DeepEqual(s["required"], []any{"a", "b"}) {
		t.Fatalf("required = %v, want [a b]", s["required"])
	}
}

func TestFlattenToolSchemaLeavesFlatSchemaAlone(t *testing.T) {
	raw := json.RawMessage(`{"type":"object","properties":{"x":{"anyOf":[{"type":"string"},{"type":"null"}]}}}`)
	out, n := flattenToolSchema(raw)
	if n != 0 || string(out) != string(raw) {
		t.Fatalf("flat schema changed: %s", out)
	}
}

func TestOpenAIToAnthropicFlattensToolSchema(t *testing.T) {
	body := []byte(`{"model":"m","messages":[{"role":"user","content":"hi"}],
	  "tools":[{"type":"function","function":{"name":"pick","description":"d","parameters":{
	    "anyOf":[{"type":"object","properties":{"a":{"type":"string"}}},{"type":"object","properties":{"b":{"type":"string"}}}]}}}]}`)
	req, err := ParseOpenAIRequest(body)
	if err != nil {
		t.Fatal(err)
	}
	out, err := OpenAIToAnthropic(req, "claude-x")
	if err != nil {
		t.Fatal(err)
	}
	tool := out.Tools[0]
	if strings.Contains(string(tool.InputSchema), "anyOf") {
		t.Fatalf("input_schema keeps top-level anyOf: %s", tool.InputSchema)
	}
	if !strings.HasPrefix(tool.Description, "d") || !strings.Contains(tool.Description, "2 alternative shapes") {
		t.Fatalf("description: %q", tool.Description)
	}
}
