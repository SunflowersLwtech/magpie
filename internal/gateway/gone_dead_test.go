package gateway

import (
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/yetone/magpie/internal/provider"
)

// The vendors' words for an account, or a model on one, gone or signed out,
// each at the status it came with: the gateway's usage log as read on
// 2026-12-12 (Devin's, Zed's credits, the Claude bridge's), and the Zed,
// Devin and Copilot code that words the rest.
var deadSaid = []struct {
	name   string
	status int
	body   string
	model  bool
}{
	{"Devin model", 502, `{"error":{"type":"api_error","message":"Devin: This model is no longer available for your account. Please switch to a different model."}}`, true},
	{"Devin model, traced", 502, `{"error":{"type":"api_error","message":"Devin: This model is no longer available for your account. Please switch to a different model. (trace ID 0b9c)"}}`, true},
	{"Devin token", 401, `{"error":{"type":"authentication_error","message":"Devin: failed to get primary API key; try logging out and logging in again: failed to validate Devin token: Account unavailable — sign in to Devin again"}}`, false},
	{"Devin token, traced", 401, `{"error":{"type":"authentication_error","message":"Devin: failed to get primary API key; try logging out and logging in again: failed to validate Devin token: Account unavailable (trace ID 0b9c) — sign in to Devin again"}}`, false},
	{"Devin sign-in", 401, `{"error":{"message":"Devin's sign-in has expired — sign in again"}}`, false},
	{"Zed sign-in", 401, `{"error":{"message":"me@example.com: the Zed sign-in has expired — sign in again"}}`, false},
	{"Zed credits", 403, `{"error":{"message":"Zed: Student plan credits consumed."}}`, false},
	{"Zed credits, bare", 403, `{"error":{"message":"Student plan credits consumed."}}`, false},
	{"Copilot", 401, `{"error":{"message":"Copilot is signed out (Bad credentials); sign in to Copilot again"}}`, false},
	{"Copilot lapsed", 401, `{"error":{"message":"GitHub refused this Copilot sign-in; sign in again"}}`, false},
	{"Claude, from another magpie", 502, `{"type":"error","error":{"type":"api_error","message":"Claude Code could not authenticate this account; sign in again in magpie"}}`, false},
	{"Claude signed out, from another magpie", 502, `{"type":"error","error":{"type":"api_error","message":"Claude Code is no longer signed in; sign in again in magpie"}}`, false},
}

// Each is read as gone, before the credit words "Bad credentials" and
// "credits consumed" hold, and the model's alone as the model's; the
// failures beside them aren't.
func TestDeadAccountWordsAreGone(t *testing.T) {
	for _, x := range deadSaid {
		if got := failure(x.status, []byte(x.body)); got != failGone {
			t.Errorf("%s: %q, want gone", x.name, got)
		}
		if got := goneModel(x.status, []byte(x.body)); got != x.model {
			t.Errorf("%s: the model's alone %v, want %v", x.name, got, x.model)
		}
	}
	for _, x := range []struct {
		status int
		body   string
	}{
		{502, `{"error":{"message":"Copilot is signed out (502 Bad Gateway); sign in to Copilot again"}}`}, // the trade for a token failed, not refused
		{400, `{"error":{"message":"Your credit balance is too low to access the Anthropic API."}}`},
		{502, `{"error":{"message":"Devin: capacity issues, try again"}}`},
		{200, `{"choices":[{"message":{"content":"This model is no longer available for your account"}}]}`}, // an answer quoting it
	} {
		if got := failure(x.status, []byte(x.body)); got == failGone {
			t.Errorf("%d %s: read as gone", x.status, x.body)
		}
	}
}

// Every one left gone or signed out, the agent is told the last one's
// words at 400, or 404 for a model gone — never the vendor's 5xx ("a
// server-side issue, usually temporary" in Claude Code) or 401/403
// ("Please run /login") — and someone is told once; a gone model rests
// alone, its key's other models still asked.
func TestDeadAccountToldNeitherTemporaryNorLogin(t *testing.T) {
	for _, x := range deadSaid {
		t.Run(x.name, func(t *testing.T) {
			fresh(t)
			goneAlertsReset(t)
			restingUntil.Lock()
			restingUntil.m, restingUntil.note = map[string]time.Time{}, map[string]Rest{}
			restingUntil.Unlock()
			n := newNtfyStub(t)
			a := &scripted{replies: []reply{{x.status, "application/json", x.body}}}
			scriptedOn(t, "a", provider.Anthropic, a)
			s := New()
			rec := sendRec(s, "/v1/messages", `{"model":"a/m","max_tokens":10,"messages":[{"role":"user","content":"hi"}]}`)
			want := http.StatusBadRequest
			if x.model {
				want = http.StatusNotFound
			}
			said := x.body[strings.Index(x.body, `"message":"`)+len(`"message":"`):]
			said = said[:strings.Index(said, `"`)]
			if rec.Code != want || !strings.Contains(rec.Body.String(), strings.SplitN(said, " (trace", 2)[0][:30]) {
				t.Fatalf("status %d, want %d: %s", rec.Code, want, rec.Body)
			}
			if p := n.waitPushes(t, 1); !strings.Contains(p[0]["message"].(string), strings.SplitN(said, " (trace", 2)[0][:30]) {
				t.Fatalf("push: %v", p[0])
			}
			var rests []Rest
			restingUntil.Lock()
			for _, r := range restingUntil.note {
				rests = append(rests, r)
			}
			restingUntil.Unlock()
			if len(rests) != 1 || rests[0].Why != failGone || rests[0].Status != x.status || time.Until(rests[0].Until) < 5*time.Hour || (rests[0].Model != "") != x.model {
				t.Fatalf("rests %+v", rests)
			}
		})
	}
}

// cliAuthRevoked is Claude Code's lines for a turn whose sign-in Anthropic
// revoked.
const cliAuthRevoked = `    echo '{"type":"assistant","message":{"model":"<synthetic>","content":[{"type":"text","text":"OAuth token revoked · Please run /login"}]},"error":"authentication_failed","is_api_error_message":true}'
    echo '{"type":"result","subtype":"success","is_error":true,"api_error_status":401,"result":"OAuth token revoked · Please run /login"}'
`

// A Claude account signed out (failAuth) is no more told over a seat's
// 429 than a gone one: before it, the 429 that says when it resets is told
// (its error was kept as the one to tell, and went to the agent as "usually
// temporary" 4,763 times); after it, the same. Alone, its words go at 400;
// and someone is told once.
func TestSignedOutDoesNotCoverTheOthers(t *testing.T) {
	limit := cliLimit("You've hit your weekly limit · resets Dec 5, 6am (Asia/Shanghai)")
	for _, x := range []struct {
		name, own, spare string
		status           int
		says             string
	}{
		{"signed out, then 429", cliAuthRevoked, limit, 429, "resets Dec 5, 6am"},
		{"429, then signed out", limit, cliAuthRevoked, 429, "resets Dec 5, 6am"},
		{"both signed out", cliAuthRevoked, cliAuthRevoked, 400, "OAuth token revoked · sign in to this account again in magpie"},
	} {
		t.Run(x.name, func(t *testing.T) {
			log, _ := claudeTwo(t, x.own, x.spare, "")
			n := newNtfyStub(t)
			s := New()
			t.Cleanup(s.subscription.abortAll)
			rec := sendRec(s, "/v1/messages", `{"model":"claude/claude-opus-5-5","max_tokens":50,"messages":[{"role":"user","content":"ping"}]}`)
			if rec.Code != x.status || !strings.Contains(rec.Body.String(), x.says) || strings.Contains(rec.Body.String(), "Please run /login") {
				t.Fatalf("status %d: %s (runs %q)", rec.Code, rec.Body, runsOf(t, log))
			}
			p := n.waitPushes(t, 1)
			if title, _ := p[0]["title"].(string); !strings.Contains(title, "signed out") {
				t.Fatalf("push: %v", p[0])
			}
		})
	}
}
