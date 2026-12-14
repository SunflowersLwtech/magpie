package gateway

import (
	"io"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/yetone/magpie/internal/provider"
)

// Claude Code's stream-json lines of a reply begun with a Bash call whose
// command it was still streaming (2026-11-12 23:17Z, msg_011CgytHwM…:
// 8 tokens out, then nothing; the agent was handed the call with input
// {}).
var (
	cutGoneStart = `{"type":"stream_event","event":{"type":"message_start","message":{"id":"msg_011CgytHwM","model":"claude-opus-5-5","usage":{"input_tokens":3,"output_tokens":8}}}}`
	cutGoneCall  = []string{
		cutGoneStart,
		`{"type":"stream_event","event":{"type":"content_block_start","index":0,"content_block":{"type":"tool_use","id":"toolu_01gone","name":"mcp__magpie__Bash","input":{}}}}`,
		`{"type":"stream_event","event":{"type":"content_block_delta","index":0,"delta":{"type":"input_json_delta","partial_json":"{\"command\": \"cat <<'EOF' > big.sh\\n"}}}`,
	}
	cutGoneWords = []string{
		cutGoneStart,
		`{"type":"stream_event","event":{"type":"content_block_start","index":0,"content_block":{"type":"text","text":""}}}`,
		`{"type":"stream_event","event":{"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"half an ans"}}}`,
	}
)

// claudeGone runs lines through readOutput and relay, as Claude Code
// writes them and then goes (crashed, killed, out of processes): its
// output ends and its run is finished, as its exit finishes it. It
// returns what the client was told and the failure relay gave.
func claudeGone(t *testing.T, lines []string, stream bool) (*httptest.ResponseRecorder, string) {
	t.Helper()
	run := &subscriptionRun{}
	segment := run.attach()
	out := ""
	if len(lines) > 0 {
		out = strings.Join(lines, "\n") + "\n"
	}
	go func() {
		run.readOutput(strings.NewReader(out))
		run.finish()
	}()
	rec := httptest.NewRecorder()
	var usage Usage
	_, failed := relay(rec, httptest.NewRequest("POST", "/v1/messages", nil), provider.Anthropic, "Claude Code",
		&Request{Model: "claude-opus-5-5", Stream: stream}, segment, &usage, func() {}, nil, func(string, string, bool) {})
	return rec, failed
}

// Claude Code goes while a call's input streams: the client is told an
// error, not the call ended as if whole (its input {} or half a command,
// which the agent runs or rejects). The old relay ended the stream with
// stop_reason tool_use.
func TestClaudeGoneMidToolCallIsNoReply(t *testing.T) {
	rec, failed := claudeGone(t, cutGoneCall, true)
	raw := rec.Body.String()
	if failed == "" || !strings.Contains(raw, "event: error") || !strings.Contains(raw, "cut short") ||
		strings.Contains(raw, "message_delta") || strings.Contains(raw, "message_stop") {
		t.Fatalf("failed %q:\n%s", failed, raw)
	}
}

// Claude Code goes with only the reply's start written (its usage, no
// word): nothing of the answer was sent, so it is a 502 another account
// can take, not a 200 stream with nothing in it.
func TestClaudeGoneAfterStartIs502(t *testing.T) {
	rec, failed := claudeGone(t, []string{cutGoneStart}, true)
	if rec.Code != 502 || !strings.Contains(rec.Body.String(), "ended without an answer") || failed == "" {
		t.Fatalf("status %d, failed %q:\n%s", rec.Code, failed, rec.Body.String())
	}
}

// A whole (unstreamed) reply Claude Code went in the middle of, or before,
// is a 502: never a 200 with half an answer or none.
func TestClaudeWholeReplyGoneIs502(t *testing.T) {
	for name, x := range map[string]struct {
		lines []string
		says  string
	}{
		"nothing":   {nil, "ended without an answer"},
		"its start": {[]string{cutGoneStart}, "ended without an answer"},
		"words":     {cutGoneWords, "cut short"},
		"a call":    {cutGoneCall, "cut short"},
	} {
		t.Run(name, func(t *testing.T) {
			rec, failed := claudeGone(t, x.lines, false)
			body := rec.Body.String()
			if rec.Code != 502 || !strings.Contains(body, x.says) || strings.Contains(body, "half an ans") || failed == "" {
				t.Fatalf("status %d, failed %q:\n%s", rec.Code, failed, body)
			}
		})
	}
}

// A whole reply cut short after its words, Claude Code still running (it
// told so: "cut short after the reply had begun"): a 502, not a 200 with
// the half it had.
func TestClaudeWholeReplyCutAfterWordsIs502(t *testing.T) {
	lines := []string{
		cutStart,
		`{"type":"stream_event","event":{"type":"content_block_start","index":0,"content_block":{"type":"text","text":""}}}`,
		`{"type":"stream_event","event":{"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"half an ans"}}}`,
		`{"type":"stream_event","event":{"type":"content_block_stop","index":0}}`,
		`{"type":"stream_event","event":{"type":"message_stop"}}`,
	}
	run := &subscriptionRun{}
	segment := run.attach()
	pr, pw := io.Pipe()
	t.Cleanup(func() { pw.Close() })
	go run.readOutput(pr)
	go func() {
		pw.Write([]byte(strings.Join(lines, "\n") + "\n")) // its output stays open
	}()
	rec := httptest.NewRecorder()
	var usage Usage
	_, failed := relay(rec, httptest.NewRequest("POST", "/v1/messages", nil), provider.Anthropic, "Claude Code",
		&Request{Model: "claude-opus-5-5"}, segment, &usage, func() {}, nil, func(string, string, bool) {})
	body := rec.Body.String()
	if rec.Code != 502 || !strings.Contains(body, "cut short") || strings.Contains(body, "half an ans") || failed == "" {
		t.Fatalf("status %d, failed %q:\n%s", rec.Code, failed, body)
	}
}

// Claude Code aborts (Bun's SIGABRT, 2026-11-13) in the middle of a reply
// on one account: a whole request is answered by the other account, and a
// stream that had begun ends in an error, never a reply as if whole.
func TestClaudeAbortMidReplyTakenOver(t *testing.T) {
	crash := ""
	for _, l := range cutGoneCall {
		crash += "    echo '" + strings.ReplaceAll(l, "'", `'"'"'`) + "'\n"
	}
	crash += "    kill -ABRT $$\n"
	log, _ := claudeTwo(t, crash, cliPong, "")
	s := New()
	t.Cleanup(s.subscription.abortAll)

	rec := sendRec(s, "/v1/messages", `{"model":"claude/claude-opus-5-5","max_tokens":50,"messages":[{"role":"user","content":"ping"}]}`)
	if rec.Code != 200 || !strings.Contains(rec.Body.String(), "pong") || runsOf(t, log) != "own,tok-spare" {
		t.Fatalf("whole: status %d (runs %q):\n%s", rec.Code, runsOf(t, log), rec.Body.String())
	}

	restingUntil.Lock()
	clear(restingUntil.m)
	restingUntil.Unlock()
	os.Remove(log)
	rec = sendRec(s, "/v1/messages", `{"model":"claude/claude-opus-5-5","max_tokens":50,"stream":true,"messages":[{"role":"user","content":"ping, streamed"}]}`)
	raw := rec.Body.String()
	// its start and the call's first bytes had gone out: the reply ends in
	// an error, with no stop to take it as whole by
	if !strings.Contains(raw, "event: error") || !strings.Contains(raw, "cut short") ||
		strings.Contains(raw, "message_delta") || strings.Contains(raw, "message_stop") {
		t.Fatalf("streamed: status %d (runs %q):\n%s", rec.Code, runsOf(t, log), raw)
	}
}

// Claude Code that aborts as it starts, before it reads its input (Bun's
// SIGABRT, 2026-11-13: 21 of them on the gateway), on every account: a
// 5xx, whole or streamed, never a 200 with nothing in it.
func TestClaudeAbortBeforeInputIs5xx(t *testing.T) {
	log, _ := claudeTwo(t, cliPong, cliPong, "")
	bin := filepath.Join(filepath.Dir(log), "claude")
	b, _ := os.ReadFile(bin)
	os.WriteFile(bin, []byte(strings.Replace(string(b), "while read -r line; do", "kill -ABRT $$\nwhile read -r line; do", 1)), 0o755)
	s := New()
	t.Cleanup(s.subscription.abortAll)
	for _, body := range []string{
		`{"model":"claude/claude-opus-5-5","max_tokens":50,"messages":[{"role":"user","content":"ping"}]}`,
		`{"model":"claude/claude-opus-5-5","max_tokens":50,"stream":true,"messages":[{"role":"user","content":"ping, streamed"}]}`,
	} {
		restingUntil.Lock()
		clear(restingUntil.m)
		restingUntil.Unlock()
		rec := sendRec(s, "/v1/messages", body)
		if rec.Code < 500 || strings.Contains(rec.Body.String(), "message_stop") {
			t.Fatalf("status %d (runs %q):\n%s", rec.Code, runsOf(t, log), rec.Body.String())
		}
	}
}
