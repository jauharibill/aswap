package codex

import (
	"fmt"
	"testing"
	"time"
)

// The records below follow codex's rollout format: a JSON line with a
// timestamp and a flattened RolloutItem, whose event_msg payload is
// tagged by "type". Only token_count and the error on a finished turn
// are persisted by codex; its live Error events are not.

// tokenCount is the usage snapshot codex writes after every response.
func tokenCount(primary, secondary string) string { return counted(primary, secondary, "null") }

// refused is the same snapshot once the backend has turned a request
// down: rate_limit_reached_type is set.
func refused(primary, secondary string) string {
	return counted(primary, secondary, `"rate_limit_reached"`)
}

func counted(primary, secondary, reached string) string {
	return fmt.Sprintf(`{"timestamp":"`+time.Now().Format(time.RFC3339)+`","type":"event_msg","payload":{"type":"token_count","info":null,"rate_limits":{"limit_id":null,"limit_name":null,"primary":%s,"secondary":%s,"credits":null,"individual_limit":null,"spend_control_reached":null,"plan_type":"plus","rate_limit_reached_type":%s}}}`, primary, secondary, reached)
}

func win(used float64, mins int64, resetsAt int64) string {
	return fmt.Sprintf(`{"used_percent":%v,"window_minutes":%d,"resets_at":%d}`, used, mins, resetsAt)
}

func TestAFullWindowAloneDoesNotSwitch(t *testing.T) {
	// codex writes a usage snapshot after every response. Acting on a
	// full window would stop codex mid-turn, and on some plans a full
	// window still works and bills credits. aswap waits for the
	// backend to actually refuse a request.
	reset := time.Now().Add(2 * time.Hour).Unix()
	h, ok := parseLine([]byte(tokenCount(win(100, 300, reset), "null")))
	if !ok {
		t.Fatal("the snapshot should still be read")
	}
	if h.limit {
		t.Error("a full window on its own must not trigger a switch")
	}
	if !h.snapshot || h.resetsAt.Unix() != reset {
		t.Errorf("it should still date the reset, got %+v", h)
	}
}

func TestARefusedRequestIsALimit(t *testing.T) {
	reset := time.Now().Add(2 * time.Hour).Unix()
	h, ok := parseLine([]byte(refused(win(100, 300, reset), "null")))
	if !ok || !h.limit {
		t.Fatalf("a refused request should be a limit, got %+v", h)
	}
	if h.kind != "five_hour" {
		t.Errorf("kind = %q, want five_hour", h.kind)
	}
	if h.resetsAt.Unix() != reset {
		t.Errorf("resetsAt = %v, want %v", h.resetsAt.Unix(), reset)
	}
}

func TestPartlyUsedWindowIsOnlyASnapshot(t *testing.T) {
	h, ok := parseLine([]byte(tokenCount(win(42, 300, time.Now().Unix()+600), "null")))
	if !ok {
		t.Fatal("a usage snapshot should still be read")
	}
	if h.limit {
		t.Error("42% used must not count as a limit")
	}
	if !h.snapshot {
		t.Error("want a snapshot so a later error can be dated")
	}
}

func TestTheWindowThatResetsLastWins(t *testing.T) {
	soon := time.Now().Add(time.Hour).Unix()
	late := time.Now().Add(72 * time.Hour).Unix()
	h, ok := parseLine([]byte(refused(win(100, 300, soon), win(100, 10080, late))))
	if !ok || !h.limit {
		t.Fatal("want a limit")
	}
	if h.resetsAt.Unix() != late || h.kind != "weekly" {
		t.Errorf("want the weekly window (%v), got kind %q at %v", late, h.kind, h.resetsAt.Unix())
	}
}

func TestTurnCompleteWithUsageLimit(t *testing.T) {
	// CodexErrorInfo has unit variants and variants with fields, so it
	// may be written in any of these ways.
	for _, info := range []string{
		`"usage_limit_exceeded"`,
		`{"type":"usage_limit_exceeded"}`,
		`{"usage_limit_exceeded":{}}`,
	} {
		line := fmt.Sprintf(`{"timestamp":"2026-12-12T10:00:00.000Z","type":"event_msg","payload":{"type":"turn_complete","turn_id":"t1","last_agent_message":null,"error":{"message":"You've hit your usage limit.","codex_error_info":%s}}}`, info)
		h, ok := parseLine([]byte(line))
		if !ok || !h.limit {
			t.Errorf("codex_error_info %s should be a limit, got %+v", info, h)
		}
	}
}

func TestTransientErrorsAreNotLimits(t *testing.T) {
	for _, info := range []string{
		`"rate_limit_exceeded"`, `"server_overloaded"`, `"unauthorized"`,
		`{"response_stream_disconnected":{"http_status_code":429}}`,
	} {
		line := fmt.Sprintf(`{"timestamp":"2026-12-12T10:00:00.000Z","type":"event_msg","payload":{"type":"turn_complete","turn_id":"t1","error":{"message":"temporary trouble","codex_error_info":%s}}}`, info)
		if h, ok := parseLine([]byte(line)); ok && h.limit {
			t.Errorf("%s must not trigger a switch", info)
		}
	}
}

func TestOrdinaryRecordsAreIgnored(t *testing.T) {
	for _, line := range []string{
		`{"timestamp":"2026-12-12T10:00:00.000Z","type":"response_item","payload":{"type":"message","role":"user"}}`,
		`{"timestamp":"2026-12-12T10:00:00.000Z","type":"event_msg","payload":{"type":"turn_started","turn_id":"t1"}}`,
		`not json at all`,
		``,
	} {
		if h, ok := parseLine([]byte(line)); ok && h.limit {
			t.Errorf("%q must not be read as a limit", line)
		}
	}
}

func TestSessionMeta(t *testing.T) {
	m, ok := readMeta([]byte(`{"timestamp":"2026-12-12T10:00:00.000Z","type":"session_meta","payload":{"session_id":"11111111-2222-3333-4444-555555555555","id":"11111111-2222-3333-4444-555555555555","timestamp":"2026-12-12T10:00:00.000Z","cwd":"/work/app","originator":"codex_cli_rs"}}`))
	if !ok {
		t.Fatal("want the session meta line to parse")
	}
	if m.ID != "11111111-2222-3333-4444-555555555555" || m.CWD != "/work/app" {
		t.Fatalf("got %+v", m)
	}
}
