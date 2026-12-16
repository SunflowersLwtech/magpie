package gateway

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/yetone/magpie/internal/provider"
	"github.com/yetone/magpie/internal/testenv"
)

// orgDisabledText is Anthropic's refusal of an account whose organization
// turned its Claude subscription access off, as Claude Code gives it and
// the gateway logged it 4,152 times (2026-12-01 → 12-12).
const orgDisabledText = "Your organization has disabled Claude subscription access for Claude Code · Use an Anthropic API key instead, or ask your admin to enable access"

// orgDisabledBody is that refusal as the Claude bridge answers it
// (writeError, Anthropic's shape).
var orgDisabledBody = `{"type":"error","error":{"type":"permission_error","message":"Claude Code: ` + orgDisabledText + `"}}`

// Claude Code's stream-json lines for a turn: one Anthropic refused as it
// refused the dead account, one out of its five hours, and one answered.
const (
	cliOrgDisabled = `    echo '{"type":"assistant","message":{"model":"<synthetic>","content":[{"type":"text","text":"` + orgDisabledText + `"}]},"error":"oauth_org_not_allowed","is_api_error_message":true}'
    echo '{"type":"result","subtype":"success","is_error":true,"api_error_status":403,"result":"` + orgDisabledText + `"}'
`
	cliSessionLimit = `    echo '{"type":"assistant","message":{"model":"<synthetic>","content":[{"type":"text","text":"You'"'"'ve hit your session limit · resets 8:50pm (Asia/Shanghai)"}]},"error":"rate_limit","is_api_error_message":true}'
    echo '{"type":"result","subtype":"success","is_error":true,"api_error_status":429,"result":"You'"'"'ve hit your session limit · resets 8:50pm (Asia/Shanghai)"}'
`
	cliPong = `    echo '{"type":"stream_event","event":{"type":"message_start","message":{"id":"m","model":"claude-opus-5-5","usage":{"input_tokens":1}}}}'
    echo '{"type":"stream_event","event":{"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"pong"}}}'
    echo '{"type":"stream_event","event":{"type":"message_delta","delta":{"stop_reason":"end_turn"},"usage":{"output_tokens":1}}}'
    echo '{"type":"stream_event","event":{"type":"message_stop"}}'
    echo '{"type":"result","subtype":"success","is_error":false,"result":"pong"}'
`
)

// claudeTwo signs in two Claude subscription accounts in order,
// me@example.com (Claude Code's own sign-in; its runs note "own") and
// spare@example.com (its runs note "tok-spare"), served through a claude
// CLI that answers each turn on me with own's lines and on spare with
// spare's — or, once the file switch names (in dir) exists, with
// switched's. It returns the file the runs note their account in, and
// switch's path.
func claudeTwo(t *testing.T, own, spare, switched string) (log, flip string) {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("a shell script stands in for Claude Code")
	}
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(home, ".config"))
	t.Setenv("XDG_CACHE_HOME", filepath.Join(home, ".cache"))
	restingUntil.Lock()
	restingUntil.m, restingUntil.note = map[string]time.Time{}, map[string]Rest{}
	restingUntil.Unlock()
	routed.Lock()
	routed.failures = map[string]int{}
	routed.Unlock()
	far := time.Now().Add(24 * time.Hour).UnixMilli()
	oauth := func(tok string) map[string]any {
		return map[string]any{"claudeAiOauth": map[string]any{"accessToken": tok, "refreshToken": "r-" + tok, "expiresAt": far, "subscriptionType": "max"}}
	}
	os.MkdirAll(filepath.Join(home, ".claude"), 0o755)
	os.WriteFile(filepath.Join(home, ".claude", ".credentials.json"), mustJSON(oauth("tok-primary")), 0o600)
	os.WriteFile(filepath.Join(home, ".claude.json"), mustJSON(map[string]any{
		"oauthAccount": map[string]any{"emailAddress": "me@example.com", "accountUuid": "u-me"}}), 0o600)
	os.MkdirAll(filepath.Dir(provider.Path()), 0o755)
	os.WriteFile(filepath.Join(filepath.Dir(provider.Path()), "logins.json"), mustJSON([]map[string]any{
		{"agent": "claude", "user": "me@example.com", "plan": "max", "on": true, "seen": time.Now(), "auth": oauth("tok-me")},
		{"agent": "claude", "user": "spare@example.com", "plan": "max", "on": true, "seen": time.Now(), "auth": oauth("tok-spare")},
	}), 0o600)
	dir := t.TempDir()
	log, flip = filepath.Join(dir, "log"), filepath.Join(dir, "switch")
	if switched == "" {
		switched = spare
	}
	script := `#!/bin/sh
if [ "$1" = auth ]; then echo '{"loggedIn":true,"authMethod":"oauth_token","apiProvider":"firstParty"}'; exit 0; fi
TOK=; [ -n "$CLAUDE_CONFIG_DIR" ] && TOK=$(sed -n 's/.*"accessToken": *"\([^"]*\)".*/\1/p' "$CLAUDE_CONFIG_DIR/.credentials.json")
echo "${TOK:-own}" >> ` + log + `
while read -r line; do
  if [ -z "$TOK" ] || [ "$TOK" = tok-me ]; then
` + own + `  elif [ -e ` + flip + ` ]; then
` + switched + `  else
` + spare + `  fi
done
`
	testenv.Program(t, filepath.Join(dir, "claude"), script)
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	provider.ForgetAccounts()
	t.Cleanup(provider.ForgetAccounts)
	goneAlertsReset(t)
	return log, flip
}

// runsOf is the accounts the fake Claude Code ran on since log was last
// removed, in order.
func runsOf(t *testing.T, log string) string {
	t.Helper()
	b, _ := os.ReadFile(log)
	return strings.Join(strings.Fields(string(b)), ",")
}

// goneAlertsReset forgets what was told, for the test and after it.
func goneAlertsReset(t *testing.T) {
	t.Helper()
	reset := func() {
		goneAlerts.Lock()
		goneAlerts.told, goneAlerts.sent = map[string]bool{}, nil
		goneAlerts.Unlock()
	}
	reset()
	t.Cleanup(reset)
}

// ntfyStub stands in for the ntfy topic (or relay) the gateway's checks
// push to, answering status, and keeps what it was sent.
type ntfyStub struct {
	mu     sync.Mutex
	pushes []map[string]any
	auth   []string
	status int
}

func newNtfyStub(t *testing.T) *ntfyStub {
	t.Helper()
	n := &ntfyStub{status: 200}
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		var v map[string]any
		_ = json.Unmarshal(b, &v)
		n.mu.Lock()
		n.pushes, n.auth = append(n.pushes, v), append(n.auth, r.Header.Get("Authorization"))
		status := n.status
		n.mu.Unlock()
		w.WriteHeader(status)
	}))
	t.Cleanup(up.Close)
	t.Setenv(alertURLVar, up.URL+"/magpie-test-topic")
	t.Setenv(alertTokenVar, "tk_test")
	return n
}

// waitPushes waits until the stub was sent n pushes, and gives them.
func (n *ntfyStub) waitPushes(t *testing.T, want int) []map[string]any {
	t.Helper()
	deadline := time.Now().Add(15 * time.Second)
	for {
		n.mu.Lock()
		got := append([]map[string]any(nil), n.pushes...)
		n.mu.Unlock()
		if len(got) >= want || time.Now().After(deadline) {
			if len(got) != want {
				t.Fatalf("pushes: want %d, got %d: %v", want, len(got), got)
			}
			return got
		}
		time.Sleep(20 * time.Millisecond)
	}
}

// pushesSettled waits until no push is under way and gives how many were
// sent: told marks what was pushed or is being pushed, so a push not
// started by now never will be.
func (n *ntfyStub) pushesSettled(t *testing.T) int {
	t.Helper()
	goneAlerts.Lock()
	want := len(goneAlerts.told)
	goneAlerts.Unlock()
	return len(n.waitPushes(t, want))
}

var claudeMe = candidate{p: provider.Provider{ID: "claude", Name: "Claude", Account: &provider.Account{Agent: "claude", User: "me@example.com"}},
	model: "claude-opus-5-5", rest: "claude"}

// Anthropic's 403 for an account whose organization turned its Claude
// subscription access off rests the account six hours as gone, not the
// backoff of a minute or ten an unknown failure gets. A plain 403, and
// the words in a reply that went through, stay as they were.
func TestOrgDisabledRestsSixHours(t *testing.T) {
	fresh(t)
	goneAlertsReset(t)
	s := New()
	for name, body := range map[string]string{
		"the bridge's error":        orgDisabledBody,
		"Claude Code's words alone": orgDisabledText,
		"with what follows escaped": `{"type":"error","error":{"type":"permission_error","message":"Your organization has disabled Claude subscription access for Claude Code \u00b7 Use an Anthropic API key instead"}}`,
	} {
		fresh(t)
		now := time.Now()
		rest := s.restAfter(claudeMe, 403, nil, []byte(body))
		if rest.Why != failGone || rest.By != "gone" {
			t.Fatalf("%s: rests %+v", name, rest)
		}
		if d := restedFor(rest, now); d < goneRest-time.Minute || d > goneRest+time.Minute {
			t.Fatalf("%s: rests %v", name, d)
		}
		if rest.Key != claudeMe.restKey() || rest.Model != "" {
			t.Fatalf("%s: rests %q (model %q), not the account %q", name, rest.Key, rest.Model, claudeMe.restKey())
		}
		if !goneResting(claudeMe) {
			t.Fatalf("%s: not resting as gone", name)
		}
		// lifted by hand, as the Routing page's Try now does
		if !s.Unrest(rest.Key) || goneResting(claudeMe) {
			t.Fatalf("%s: its rest can't be lifted", name)
		}
	}

	fresh(t)
	plain := s.restAfter(claudeMe, 403, nil, []byte(`{"type":"error","error":{"type":"permission_error","message":"Claude Code: forbidden"}}`))
	if plain.Why != failOther || plain.By != "backoff" || restedFor(plain, time.Now()) > longestRetry {
		t.Fatalf("a plain 403 rests %+v", plain)
	}
	if failure(200, []byte(orgDisabledText)) == failGone {
		t.Fatal("the words in a reply that went through read as gone")
	}
}

// Through the bridge, as the gateway's Claude pool served it: the account
// refused as gone rests six hours and the spare answers. When the spare is
// out of its five hours on the next request, the gone account isn't asked
// as the last one left: the agent has the spare's 429, which says when it
// is back, not the 403 that says "Please run /login" (61 of the 67 403s in
// the transcripts of one gateway's agents, 12-01 → 12-12). The last one
// left gone rests too.
func TestGoneAccountNotAskedWhileAnotherIsLeft(t *testing.T) {
	log, flip := claudeTwo(t, cliOrgDisabled, cliPong, cliSessionLimit)
	s := New()
	t.Cleanup(s.subscription.abortAll)
	ask := `{"model":"claude/claude-opus-5-5","max_tokens":50,"messages":[{"role":"user","content":"ping"}]}`

	code, body := sendTo(s, "/v1/messages", ask)
	if code != 200 || !strings.Contains(body, "pong") || runsOf(t, log) != "own,tok-spare" {
		t.Fatalf("status %d: %s (runs %q)", code, body, runsOf(t, log))
	}
	r := lastRoute(s)
	if len(r.Tries) != 2 || r.Tries[0].Fail != failGone || r.Tries[0].Rest == nil || r.Tries[0].Rest.By != "gone" {
		t.Fatalf("tries: %+v", r.Tries)
	}

	os.Remove(log)
	os.WriteFile(flip, nil, 0o600)
	code, body = sendTo(s, "/v1/messages", `{"model":"claude/claude-opus-5-5","max_tokens":50,"messages":[{"role":"user","content":"ping again"}]}`)
	if code != 429 || !strings.Contains(body, "resets 8:50pm") || runsOf(t, log) != "tok-spare" {
		t.Fatalf("status %d: %s (runs %q)", code, body, runsOf(t, log))
	}

	// the gone one the last left: [me 429, spare 403] rests spare
	fresh(t)
	log, _ = claudeTwo(t, cliSessionLimit, cliOrgDisabled, "")
	s2 := New()
	t.Cleanup(s2.subscription.abortAll)
	sendTo(s2, "/v1/messages", ask)
	r = lastRoute(s2)
	if runsOf(t, log) != "own,tok-spare" || len(r.Tries) != 2 || !strings.Contains(r.Tries[1].ID, "spare@example.com") {
		t.Fatalf("runs %q, tries: %+v", runsOf(t, log), r.Tries)
	}
	if last := r.Tries[1]; last.Fail != failGone || last.Rest == nil || last.Rest.By != "gone" {
		t.Fatalf("the last one left, gone: %+v", last)
	}
	if !goneResting(candidate{p: provider.Provider{ID: "claude", Account: &provider.Account{Agent: "claude", User: "spare@example.com"}}, model: "claude-opus-5-5"}) {
		t.Fatal("the last one left, gone, doesn't rest")
	}
}

// probeOne leaves a gone one out while anything else is left, resting or
// not; alone, or among the gone alone, it is still asked, so a request
// gets a real answer.
func TestProbeOneLeavesGoneOut(t *testing.T) {
	fresh(t)
	s := New()
	cand := func(user string) candidate {
		return candidate{p: provider.Provider{ID: "claude", Account: &provider.Account{Agent: "claude", User: user}}, model: "claude-opus-5-5", rest: "claude@" + user}
	}
	dead, week, ready, dead2 := cand("dead@x"), cand("week@x"), cand("ready@x"), cand("dead2@x")
	s.restAfter(dead, 403, nil, []byte(orgDisabledBody))
	// out for the week: back after the gone one's six hours
	restingUntil.Lock()
	restingUntil.m[week.restKey()] = time.Now().Add(5 * 24 * time.Hour)
	restingUntil.note[week.restKey()] = Rest{Why: failQuota, By: "window", Key: week.restKey()}
	restingUntil.Unlock()
	ids := func(cs []candidate) string {
		var out []string
		for _, c := range cs {
			out = append(out, c.p.Account.User)
		}
		return strings.Join(out, ",")
	}
	for _, x := range []struct {
		in   []candidate
		want string
	}{
		{[]candidate{ready, dead}, "ready@x"},
		{[]candidate{dead, ready}, "ready@x"},
		{[]candidate{week, dead}, "week@x"}, // the gone one back sooner, not asked
		{[]candidate{dead}, "dead@x"},
	} {
		if got := ids(probeOne(x.in)); got != x.want {
			t.Errorf("%s: kept %s, want %s", ids(x.in), got, x.want)
		}
	}
	s.restAfter(dead2, 403, nil, []byte(orgDisabledBody))
	if got := ids(probeOne([]candidate{dead, dead2})); got != "dead@x" && got != "dead2@x" {
		t.Errorf("two gone: kept %s, want one of them", got)
	}
}

// Someone is told once: the first refusal that reads gone pushes to the
// topic the host's checks use, with its bearer, who and what the vendor
// said; the next refusals of the same spell don't. Lifted (or answered)
// and gone again, it pushes again. A push the topic refused isn't counted,
// and with no topic set nothing is sent.
func TestGoneAlertsOnce(t *testing.T) {
	fresh(t)
	goneAlertsReset(t)
	n := newNtfyStub(t)
	s := New()
	s.restAfter(claudeMe, 403, nil, []byte(orgDisabledBody))
	s.restAfter(claudeMe, 403, nil, []byte(orgDisabledBody))
	pushes := n.waitPushes(t, 1)
	title, _ := pushes[0]["title"].(string)
	msg, _ := pushes[0]["message"].(string)
	if !strings.Contains(title, "claude (me@example.com)") || !strings.Contains(title, "gone") ||
		!strings.Contains(msg, "organization has disabled Claude subscription access") || !strings.Contains(msg, "6h") || pushes[0]["priority"] != float64(4) {
		t.Fatalf("push: %v", pushes[0])
	}
	if n.auth[0] != "Bearer tk_test" {
		t.Fatalf("pushed with %q", n.auth[0])
	}
	if got := n.pushesSettled(t); got != 1 {
		t.Fatalf("%d pushes for one spell", got)
	}

	// lifted, and gone again: a new spell
	s.Unrest(claudeMe.restKey())
	s.restAfter(claudeMe, 403, nil, []byte(orgDisabledBody))
	n.waitPushes(t, 2)

	// answered, and gone again: a new spell
	servedCandidate(claudeMe, 10)
	n.mu.Lock()
	n.status = 502 // the relay down
	n.mu.Unlock()
	s.restAfter(claudeMe, 403, nil, []byte(orgDisabledBody))
	n.waitPushes(t, 3)
	deadline := time.Now().Add(10 * time.Second)
	for {
		goneAlerts.Lock()
		told := goneAlerts.told[claudeMe.restKey()]
		goneAlerts.Unlock()
		if !told {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("a refused push counted as told")
		}
		time.Sleep(20 * time.Millisecond)
	}
	n.mu.Lock()
	n.status = 200
	n.mu.Unlock()
	s.restAfter(claudeMe, 403, nil, []byte(orgDisabledBody))
	n.waitPushes(t, 4)

	// no topic: nothing tried
	goneAlertsReset(t)
	t.Setenv(alertURLVar, "")
	s.Unrest(claudeMe.restKey())
	s.restAfter(claudeMe, 403, nil, []byte(orgDisabledBody))
	goneAlerts.Lock()
	tried := len(goneAlerts.told) + len(goneAlerts.sent)
	goneAlerts.Unlock()
	if tried != 0 {
		t.Fatal("pushed with no topic set")
	}
}

// At most alertsPerHour pushes go in an hour, however many accounts are
// gone at once.
func TestGoneAlertsBounded(t *testing.T) {
	fresh(t)
	goneAlertsReset(t)
	n := newNtfyStub(t)
	s := New()
	for i := 0; i < alertsPerHour+5; i++ {
		c := claudeMe
		c.p.Account = &provider.Account{Agent: "claude", User: "u" + string(rune('a'+i)) + "@example.com"}
		s.restAfter(c, 403, nil, []byte(orgDisabledBody))
	}
	if got := n.pushesSettled(t); got != alertsPerHour {
		t.Fatalf("%d pushes, want %d", got, alertsPerHour)
	}
}

// Another computer's magpie relaying a gone account of its own — one of
// its Claude seats whose organization turned subscription access off —
// rests only the model it was about (remoteModelRest, by restID), as that
// magpie's quota, restricted and verify refusals do: it serves its other
// models from its other accounts, and rests the gone one itself. Rested
// by its key, the whole remote would sit out goneRest's six hours and
// every model on it with it (the review on #5, issuecomment-7704108518:
// with failGone taken out of remoteModelRest, no test failed). Both shapes
// of a remote are held: a Remote magpie provider, and one added by hand,
// whose refusal names the provider that answered there (providerHeader,
// which keepRetry notes as answeredThereHeader).
func TestRemoteMagpieGoneRestsTheModel(t *testing.T) {
	for _, x := range []struct{ name, id, preset string }{
		{"remote magpie", "office", provider.RemoteMagpiePreset},
		{"added by hand", "desk", ""},
	} {
		t.Run(x.name, func(t *testing.T) {
			fresh(t)
			goneAlertsReset(t)
			t.Setenv(alertURLVar, "")
			var mu sync.Mutex
			var asked []string
			remote := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				var req struct {
					Model string `json:"model"`
				}
				json.NewDecoder(r.Body).Decode(&req)
				mu.Lock()
				asked = append(asked, req.Model)
				mu.Unlock()
				w.Header().Set("Content-Type", "application/json")
				if req.Model == "claude/claude-opus-5-5" {
					// its Claude pool's one seat, its org's access off, as
					// that magpie gives the bridge's refusal on
					w.Header().Set(providerHeader, "claude")
					w.WriteHeader(http.StatusForbidden)
					io.WriteString(w, `{"error":{"type":"permission_error","message":"Claude Code: `+orgDisabledText+`"}}`)
					return
				}
				w.Header().Set(providerHeader, "kimi")
				io.WriteString(w, `{"id":"x","choices":[{"index":0,"message":{"role":"assistant","content":"from `+req.Model+`"},"finish_reason":"stop"}]}`)
			}))
			t.Cleanup(remote.Close)
			if err := provider.Save(provider.Provider{ID: x.id, Name: strings.ToUpper(x.id), Preset: x.preset, Key: "k",
				Chat: remote.URL + "/v1", Models: []string{"claude/claude-opus-5-5", "kimi/kimi-k3"}}); err != nil {
				t.Fatal(err)
			}
			other := &keyed{}
			serveOn(t, "other", "ko", []string{"m"}, other)
			// the remote's gone model first, this computer's member behind
			// it; then its other model first, the same member behind it
			if err := provider.SaveGroup(provider.Group{Name: "G", Members: []string{x.id + "/claude/claude-opus-5-5", "other/m"}, Routing: provider.Ordered}); err != nil {
				t.Fatal(err)
			}
			if err := provider.SaveGroup(provider.Group{Name: "R", Members: []string{x.id + "/kimi/kimi-k3", "other/m"}, Routing: provider.Ordered}); err != nil {
				t.Fatal(err)
			}
			s := New()
			if code, body := postAs(t, s, "", `{"model":"group/g","messages":[{"role":"user","content":"hi"}]}`); code != 200 || !strings.Contains(body, "from ko") {
				t.Fatalf("the gone model on the remote: %d %s", code, body)
			}
			if r, ok := restOf(x.id); ok {
				t.Errorf("the whole remote magpie rests for one model's gone account: %+v", r)
			}
			id := x.id + "/claude/claude-opus-5-5"
			r, ok := restOf(id)
			if !ok || r.Key != id || r.Why != failGone || r.By != "gone" || r.Until.Before(time.Now().Add(goneRest-time.Minute)) {
				t.Errorf("the gone model doesn't rest as gone, by its own key, for %v: %+v (%v)", goneRest, r, rests())
			}
			// the remote's kimi, with nothing wrong with it there, is
			// asked where the group puts it: first, ahead of the member on
			// this computer
			if code, body := postAs(t, s, "", `{"model":"group/r","messages":[{"role":"user","content":"hi"}]}`); code != 200 || !strings.Contains(body, "from kimi/kimi-k3") {
				t.Fatalf("kimi on the remote after its claude was gone: %d %s", code, body)
			}
			mu.Lock()
			defer mu.Unlock()
			if strings.Join(asked, ",") != "claude/claude-opus-5-5,kimi/kimi-k3" || len(other.tried) != 1 {
				t.Errorf("the remote was asked %v and other %v, want claude once, kimi once, and other for the gone one", asked, other.tried)
			}
		})
	}
}
