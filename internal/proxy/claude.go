package proxy

import (
	"crypto/rand"
	"encoding/json"
	"fmt"

	"github.com/jauharibill/aswap/internal/claudeoauth"
)

// billingSystem is the first system block Claude Code sends. Without it
// api.anthropic.com answers a subscription token with a bare 429.
func billingSystem() map[string]any {
	return map[string]any{
		"type": "text",
		"text": "x-anthropic-billing-header: cc_version=" + claudeoauth.Version +
			"; cc_entrypoint=sdk-cli;",
	}
}

// injectBillingHeader puts the billing block in front of the system
// prompt. The API rejects the block anywhere but the start.
func injectBillingHeader(body []byte) []byte {
	var req map[string]any
	if err := json.Unmarshal(body, &req); err != nil {
		return body
	}
	switch sys := req["system"].(type) {
	case nil:
		req["system"] = []any{billingSystem()}
	case string:
		req["system"] = []any{billingSystem(), map[string]any{"type": "text", "text": sys}}
	case []any:
		req["system"] = append([]any{billingSystem()}, sys...)
	default:
		return body
	}
	out, err := json.Marshal(req)
	if err != nil {
		return body
	}
	return out
}

// newSessionID is the id Claude Code sends with each request.
func newSessionID() string {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "00000000-0000-4000-8000-000000000000"
	}
	b[6] = (b[6] & 0x0f) | 0x40
	b[8] = (b[8] & 0x3f) | 0x80
	return fmt.Sprintf("%x-%x-%x-%x-%x", b[0:4], b[4:6], b[6:8], b[8:10], b[10:16])
}
