package proxy

import (
	"encoding/json"
	"fmt"
)

// flattenToolSchema rewrites a tool input schema so Anthropic accepts it.
// The Messages API rejects oneOf/anyOf/allOf at the top level of
// input_schema, while OpenAI-style clients (and MCP servers behind them)
// send such schemas freely. Branches are merged into one object schema:
// properties are unioned (first definition wins), allOf requirements are
// unioned, and anyOf/oneOf keep only the fields every branch requires.
// It returns the schema and the number of alternative branches folded in
// (0 when the schema was already flat or not a JSON object).
func flattenToolSchema(raw json.RawMessage) (json.RawMessage, int) {
	var obj map[string]any
	if json.Unmarshal(raw, &obj) != nil || obj == nil {
		return raw, 0
	}
	_, a := obj["anyOf"]
	_, o := obj["oneOf"]
	_, l := obj["allOf"]
	if !a && !o && !l {
		return raw, 0
	}
	variants := flattenSchemaObject(obj)
	return rawJSON(obj), variants
}

func flattenSchemaObject(obj map[string]any) int {
	props, _ := obj["properties"].(map[string]any)
	if props == nil {
		props = map[string]any{}
	}
	required := stringList(obj["required"])
	variants := 0

	if branches, ok := obj["allOf"].([]any); ok {
		for _, b := range branches {
			bm, _ := b.(map[string]any)
			if bm == nil {
				continue
			}
			flattenSchemaObject(bm)
			mergeProps(props, bm)
			required = appendMissing(required, stringList(bm["required"])...)
		}
	}
	for _, key := range []string{"anyOf", "oneOf"} {
		branches, ok := obj[key].([]any)
		if !ok {
			continue
		}
		var common []string
		first := true
		for _, b := range branches {
			bm, _ := b.(map[string]any)
			if bm == nil {
				continue
			}
			n := flattenSchemaObject(bm)
			if n < 1 {
				n = 1
			}
			variants += n
			mergeProps(props, bm)
			req := stringList(bm["required"])
			if first {
				common, first = req, false
				continue
			}
			kept := common[:0]
			for _, r := range common {
				if hasString(req, r) {
					kept = append(kept, r)
				}
			}
			common = kept
		}
		required = appendMissing(required, common...)
	}

	delete(obj, "anyOf")
	delete(obj, "oneOf")
	delete(obj, "allOf")
	obj["type"] = "object"
	obj["properties"] = props
	if len(required) > 0 {
		obj["required"] = required
	} else {
		delete(obj, "required")
	}
	return variants
}

// variantsNote is appended to a tool description whose schema lost its
// top-level alternatives, so the model still knows not to mix them.
func variantsNote(n int) string {
	return fmt.Sprintf("\n\nInput accepts %d alternative shapes; supply only the fields of one of them.", n)
}

func mergeProps(into map[string]any, branch map[string]any) {
	p, _ := branch["properties"].(map[string]any)
	for k, v := range p {
		if _, ok := into[k]; !ok {
			into[k] = v
		}
	}
}

func stringList(v any) []string {
	if ss, ok := v.([]string); ok {
		return append([]string(nil), ss...)
	}
	arr, _ := v.([]any)
	out := make([]string, 0, len(arr))
	for _, x := range arr {
		if s, ok := x.(string); ok {
			out = append(out, s)
		}
	}
	return out
}

func appendMissing(list []string, items ...string) []string {
	for _, s := range items {
		if !hasString(list, s) {
			list = append(list, s)
		}
	}
	return list
}

func hasString(list []string, s string) bool {
	for _, x := range list {
		if x == s {
			return true
		}
	}
	return false
}
