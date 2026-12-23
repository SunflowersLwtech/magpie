package gateway

import (
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"

	"github.com/yetone/magpie/internal/provider"
)

// sendRec is sendTo with the whole recorded reply, its headers included.
func sendRec(s *Server, path, body string) *httptest.ResponseRecorder {
	rec := httptest.NewRecorder()
	s.Handler().ServeHTTP(rec, httptest.NewRequest("POST", path, strings.NewReader(body)))
	return rec
}

// cliLimit is Claude Code's lines for a turn Anthropic refused out of the
// account's allowance, in the words it gave.
func cliLimit(said string) string {
	q := strings.ReplaceAll(said, "'", `'"'"'`)
	return `    echo '{"type":"assistant","message":{"model":"<synthetic>","content":[{"type":"text","text":"` + q + `"}]},"error":"rate_limit","is_api_error_message":true}'
    echo '{"type":"result","subtype":"success","is_error":true,"api_error_status":429,"result":"` + q + `"}'
`
}

// cliCyberRefusal is Claude Code's lines for a turn Opus 5.5's cyber
// classifier refused before anything was said.
const cliCyberRefusal = `    echo '{"type":"stream_event","event":{"type":"message_start","message":{"id":"m","model":"claude-opus-5-5","usage":{"input_tokens":1}}}}'
    echo '{"type":"stream_event","event":{"type":"content_block_start","index":0,"content_block":{"type":"text","text":""}}}'
    echo '{"type":"stream_event","event":{"type":"content_block_stop","index":0}}'
    echo '{"type":"stream_event","event":{"type":"message_delta","delta":{"stop_reason":"refusal","stop_details":{"type":"refusal","category":"cyber","explanation":"This request triggered restrictions on violative cyber content and was blocked under Anthropic'"'"'s Usage Policy."}},"usage":{"output_tokens":2}}}'
    echo '{"type":"stream_event","event":{"type":"message_stop"}}'
    echo '{"type":"result","subtype":"success","is_error":true,"result":"API Error: Claude Code is unable to respond to this request, which appears to violate our Usage Policy"}'
`

// The six requests of 2026-12 whose tries were the dead account's 403 and
// then a Team seat's 429 (routes 1795538498615, 1795538499833,
// 1795538502987, 1795538505880, 1795538512433, 1795538513065, their 429s
// word for word), one with the two the other way round (1795538498556, the
// shape of 61 of the 67 403s in the transcripts of one gateway's agents),
// and the refused one (1796586282890): the agent is told the 429 with when
// it resets, or the refusal, never the gone account's 403. Claude Code
// shows that 403 as "Please run /login", and the seat's reset time was
// lost.
func TestGoneDoesNotCoverTheOthersError(t *testing.T) {
	for _, x := range []struct {
		name, own, spare string
		retries          int // RefusalRetries, -1 for every one left
		status           int
		says             string
	}{
		{"12-01 12:41 gone then 5h", cliOrgDisabled, cliLimit("You've hit your session limit · resets 8:50pm (Asia/Shanghai)"), -1, 429, "resets 8:50pm"},
		{"12-01 14:55 gone then 5h", cliOrgDisabled, cliLimit("You've hit your session limit · resets 1:50am (Asia/Shanghai)"), -1, 429, "resets 1:50am"},
		{"12-02 02:40 gone then week", cliOrgDisabled, cliLimit("You've hit your weekly limit · resets Dec 5, 6am (Asia/Shanghai)"), -1, 429, "resets Dec 5, 6am"},
		{"12-02 22:53 gone then week", cliOrgDisabled, cliLimit("You've hit your weekly limit · resets Dec 5, 6am (Asia/Shanghai)"), -1, 429, "resets Dec 5, 6am"},
		{"12-04 05:56 gone then week", cliOrgDisabled, cliLimit("You've hit your weekly limit · resets 6am (Asia/Shanghai)"), -1, 429, "resets 6am"},
		{"12-04 11:46 gone then week", cliOrgDisabled, cliLimit("You've hit your weekly limit · resets 6am (Asia/Shanghai)"), -1, 429, "resets 6am"},
		{"12-01 12:10 week then gone", cliLimit("You've hit your weekly limit · resets Dec 5, 6am (Asia/Shanghai)"), cliOrgDisabled, -1, 429, "resets Dec 5, 6am"},
		{"12-11 22:24 refused then gone", cliCyberRefusal, cliOrgDisabled, -1, 400, "refused this request"},
	} {
		t.Run(x.name, func(t *testing.T) {
			log, _ := claudeTwo(t, x.own, x.spare, "")
			refusalRetries(t, x.retries)
			s := New()
			t.Cleanup(s.subscription.abortAll)
			for _, ask := range []struct{ path, body string }{
				{"/v1/messages", `{"model":"claude/claude-opus-5-5","max_tokens":50,"messages":[{"role":"user","content":"ping"}]}`},
				{"/v1/messages", `{"model":"claude/claude-opus-5-5","max_tokens":50,"stream":true,"messages":[{"role":"user","content":"ping, streamed"}]}`},
				{"/v1/responses", `{"model":"claude/claude-opus-5-5","stream":true,"input":[{"role":"user","content":[{"type":"input_text","text":"ping from Codex"}]}]}`},
			} {
				restingUntil.Lock()
				clear(restingUntil.m) // each ask meets both accounts, as each of those requests did
				restingUntil.Unlock()
				goneAlertsReset(t)
				rec := sendRec(s, ask.path, ask.body)
				code, body := rec.Code, rec.Body.String()
				if code != x.status || !strings.Contains(body, x.says) || strings.Contains(body, "organization has disabled") {
					t.Fatalf("%s: status %d: %s (runs %q)", ask.path, code, body, runsOf(t, log))
				}
				r := lastRoute(s)
				if len(r.Tries) != 2 {
					t.Fatalf("%s: tries: %+v", ask.path, r.Tries)
				}
				var gone Try
				for _, try := range r.Tries {
					if try.Fail == failGone {
						gone = try
					}
				}
				if gone.Rest == nil || gone.Rest.By != "gone" {
					t.Fatalf("%s: the gone account's try: %+v", ask.path, r.Tries)
				}
				// told an earlier one's error, the gone one being the last
				if last := r.Tries[1]; last.Fail == failGone && !last.Earlier {
					t.Fatalf("%s: the last try, gone, isn't marked as told another's: %+v", ask.path, last)
				}
			}
		})
	}
}

// Every one gone: the agent is told the gone account's own words, as there
// is nothing else, at 400 (goneTold: not the 403 Claude Code shows as
// "Please run /login"); a gone one first and another failure after it is
// told that failure, not the 403.
func TestGoneAloneIsTold(t *testing.T) {
	log, _ := claudeTwo(t, cliOrgDisabled, cliOrgDisabled, "")
	s := New()
	t.Cleanup(s.subscription.abortAll)
	code, body := sendTo(s, "/v1/messages", `{"model":"claude/claude-opus-5-5","max_tokens":50,"messages":[{"role":"user","content":"ping"}]}`)
	if code != 400 || !strings.Contains(body, "organization has disabled Claude subscription access") || runsOf(t, log) != "own,tok-spare" {
		t.Fatalf("status %d: %s (runs %q)", code, body, runsOf(t, log))
	}

	log, _ = claudeTwo(t, cliOrgDisabled, `    echo '{"type":"assistant","message":{"model":"<synthetic>","content":[{"type":"text","text":"messages.0: the request is malformed"}]},"error":"invalid_request","is_api_error_message":true}'
    echo '{"type":"result","subtype":"success","is_error":true,"api_error_status":400,"result":"messages.0: the request is malformed"}'
`, "")
	s2 := New()
	t.Cleanup(s2.subscription.abortAll)
	code, body = sendTo(s2, "/v1/messages", `{"model":"claude/claude-opus-5-5","max_tokens":50,"messages":[{"role":"user","content":"ping"}]}`)
	if code != 400 || !strings.Contains(body, "the request is malformed") || strings.Contains(body, "organization has disabled") {
		t.Fatalf("status %d: %s (runs %q)", code, body, runsOf(t, log))
	}
}

// backSaid reads Claude Code's reset times in its words, and a quota
// refusal that names none isn't one.
func TestBackSaid(t *testing.T) {
	for said, want := range map[string]bool{
		"You've hit your session limit · resets 8:50pm (Asia/Shanghai)":    true,
		"You've hit your weekly limit · resets Dec 5, 6am (Asia/Shanghai)": true,
		"You've hit your weekly limit · resets 6am (Asia/Shanghai)":        true,
		"Usage limit reached. Your limit will reset at 2026-12-14 20:00":   true,
		"quota exceeded":                      false,
		"Too many requests, please slow down": false,
		"the reset button resets nothing":     false,
	} {
		if got := backSaid(Rest{By: "quota"}, []byte(said)); got != want {
			t.Errorf("%q: %v", said, got)
		}
	}
	if !backSaid(Rest{By: "window"}, []byte("quota exceeded")) {
		t.Error("a rest until the window renews says when it is back")
	}
}

// A group's member out of its allowance, its vendor's Retry-After an hour,
// and then a member gone: the agent is told the 429 with a Retry-After of
// when magpie asks the first of them again, the gone one's six hours not
// that.
func TestGoneLastToldTheEarlierQuotaWithItsRetryAfter(t *testing.T) {
	fresh(t)
	goneAlertsReset(t)
	a := &scripted{replies: []reply{{429, "", `{"type":"error","error":{"type":"rate_limit_error","message":"You've hit your weekly limit · resets Dec 5, 6am (Asia/Shanghai)"}}`}},
		limited: http.Header{"Retry-After": {"3600"}}}
	b := &scripted{replies: []reply{{403, "", orgDisabledBody}}}
	scriptedOn(t, "a", provider.Anthropic, a)
	scriptedOn(t, "b", provider.Anthropic, b)
	refusalGroup(t, "a/m", "b/m")
	rec := sendRec(New(), "/v1/messages", `{"model":"group/g","max_tokens":10,"messages":[{"role":"user","content":"hi"}]}`)
	after, _ := strconv.Atoi(rec.Header().Get("Retry-After"))
	if rec.Code != 429 || !strings.Contains(rec.Body.String(), "resets Dec 5, 6am") || a.n != 1 || b.n != 1 || after < 3500 || after > 3600 {
		t.Fatalf("status %d, Retry-After %q: %s (a %d, b %d)", rec.Code, rec.Header().Get("Retry-After"), rec.Body, a.n, b.n)
	}
}

// What stands for a gone last try: a 429 that said when it is back, then a
// refusal, then any other failure, then any try out of its allowance.
func TestOverGoneOrder(t *testing.T) {
	back, refused, other, spent := &Try{Error: "back"}, &Try{Error: "refused"}, &Try{Error: "other"}, &Try{Error: "spent"}
	for _, x := range []struct {
		in   [4]*Try
		want string
	}{
		{[4]*Try{back, refused, other, spent}, "back"},
		{[4]*Try{nil, refused, other, spent}, "refused"},
		{[4]*Try{nil, nil, other, spent}, "other"},
		{[4]*Try{nil, nil, nil, spent}, "spent"},
	} {
		if got := overGone(x.in[0], x.in[1], x.in[2], x.in[3]); got == nil || got.Error != x.want {
			t.Errorf("%v: %v, want %s", x.in, got, x.want)
		}
	}
	if overGone(nil, nil, nil, nil) != nil {
		t.Error("nothing before it, yet something stands for it")
	}
}
