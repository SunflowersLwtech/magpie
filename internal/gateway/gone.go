package gateway

// An account, or a model on one, its vendor says is gone (failGone): not
// busy, rate limited or out of an allowance that renews, but refused until
// someone mends it at the vendor. In 2026-12 a personal Max account whose
// organization had its Claude subscription access turned off sat in a
// gateway's Claude pool for 11 days: each refusal read as an unknown
// failure, it rested a backoff of 10 minutes at most, was back in the
// order once that ran out, and was asked 4,672 times, 4,585 of them the
// agent's answer, its 403 over a Team seat's 429 that said when it reset.
// Now such a refusal rests goneRest, the account is asked again only when
// nothing else is left (probeOne), and someone is told once (goneAlert).

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"log"
	"net/http"
	"os"
	"regexp"
	"strings"
	"sync"
	"time"
)

// goneWord is what a vendor says of an account, or of the model on it,
// that is gone, as the gateway reads it in an error's words.
type goneWord struct {
	words string
	// model: the model alone is gone on the account; its others still answer
	model bool
}

// goneWords are the vendors' words for an account or model gone, taken
// from the refusals as the gateway logged them.
var goneWords = []goneWord{
	// Anthropic's 403 as Claude Code gives it (its error kind
	// oauth_org_not_allowed): "Your organization has disabled Claude
	// subscription access for Claude Code · Use an Anthropic API key
	// instead, or ask your admin to enable access"
	{words: "organization has disabled Claude subscription access"},
	// Devin's plugin, of a model the account had (502 api_error, 1,903
	// rows of the gateway's usage log read 2026-12-12, told to Claude Code
	// as "a server-side issue, usually temporary"): "Devin: This model is
	// no longer available for your account. Please switch to a different
	// model."
	{words: "This model is no longer available for your account", model: true},
	// Devin's plugin when Devin refuses its token (401, 36 rows): "Devin:
	// failed to get primary API key; try logging out and logging in again:
	// failed to validate Devin token: Account unavailable — sign in to
	// Devin again", a trace ID before the dash in 3 of them
	{words: "failed to validate Devin token: Account unavailable"},
	// the Devin and Zed plugins' own words for a sign-in their vendor
	// refused: "Devin's sign-in has expired — sign in again", "<user>: the
	// Zed sign-in has expired — sign in again"
	{words: "sign-in has expired — sign in again"},
	// Zed's plan with no credits left for the period (403, 338 rows):
	// "Zed: Student plan credits consumed.", 2 of them without "Zed: "
	{words: "plan credits consumed"},
	// GitHub refusing a Copilot account's token (copilotToken: its 401
	// "Bad credentials"), and a Copilot account marked so (copilot_lapsed.go)
	{words: "Copilot is signed out (Bad credentials)"},
	{words: "GitHub refused this Copilot sign-in"},
	// a Claude account's sign-in Anthropic refused, as the bridge words it
	// (provider/claude_auth.go, claude_dirs.go): a Claude account reads it
	// as failAuth first (failureOf); this is another magpie relaying it
	// (the gateway's Claude pool told it 4,763 times, as a 502)
	{words: "could not authenticate this account; sign in again in magpie"},
	{words: "is no longer signed in; sign in again in magpie"},
}

// goneTold is the status a gone account's, or a signed-out one's, error is
// told to the agent at, when it is the one told: 404 for a model gone (Claude
// Code 2.1.346 holds "There's an issue with the selected model … Run /model to
// pick a different model" for one; read from its binary, not tried), else
// 400, which it shows as the API error it is (Copilot's 400 of 11-12 was).
// Not the vendor's 5xx, which Claude Code told as "a server-side issue,
// usually temporary — try again in a moment" (93 times in the transcripts
// of one gateway's agents), nor its 401 or 403, which it prefixed "Please
// run /login" (61): no wait mends either, and no /login does, the account
// being magpie's to sign in again, top up or take out.
func goneTold(status int, body []byte) int {
	if goneModel(status, body) {
		return http.StatusNotFound
	}
	return http.StatusBadRequest
}

// goneSaid is the goneWord an error says, if any: an error status (or an
// error a 200 carried, carriedStatus) whose words hold one.
func goneSaid(status int, body []byte) (goneWord, bool) {
	if status = carriedStatus(status, body); status < 400 {
		return goneWord{}, false
	}
	return goneIn(wordsOf(body))
}

// goneIn is the goneWord words, an error's decoded words, hold.
func goneIn(words []byte) (goneWord, bool) {
	for _, g := range goneWords {
		if bytes.Contains(words, []byte(g.words)) {
			return g, true
		}
	}
	return goneWord{}, false
}

// gone says an error, its status carried and its words decoded as failure
// has them, is a vendor's word that the account, or the model on it, is
// gone (goneWords).
func gone(status int, words []byte) bool {
	if status < 400 {
		return false
	}
	_, ok := goneIn(words)
	return ok
}

// goneModel says an error is a vendor's word that the model alone is gone
// on the account, its other models still served: it rests by restID.
func goneModel(status int, body []byte) bool {
	g, ok := goneSaid(status, body)
	return ok && g.model
}

// signInInMagpie is a refusal's words with Claude Code's own advice, to
// run /login, made magpie's: the account is signed in to again in magpie,
// not in the agent ("OAuth token revoked · Please run /login", as the
// bridge's Claude Code says it).
func signInInMagpie(msg string) string {
	return strings.ReplaceAll(msg, "Please run /login", "sign in to this account again in magpie")
}

// goneOrSignedOut says a failure is an account, or model, gone at its
// vendor (failGone) or a sign-in refused for good (failAuth).
func goneOrSignedOut(why string) bool {
	return why == failGone || why == failAuth
}

// goneResting says c rests as gone, by its own key or its model's.
func goneResting(c candidate) bool {
	for _, k := range []string{c.restKey(), c.restID()} {
		if r, ok := restOf(k); ok && r.Why == failGone {
			return true
		}
	}
	return false
}

// The ntfy push a gone account is told in. The gateway's own checks on the
// host push to a topic through MAGPIE_ALERT_NTFY_URL — an ntfy topic's
// URL, or a relay's that publishes ntfy's JSON — with
// MAGPIE_ALERT_NTFY_TOKEN as its bearer when set; unset, nothing is sent.
const (
	alertURLVar   = "MAGPIE_ALERT_NTFY_URL"
	alertTokenVar = "MAGPIE_ALERT_NTFY_TOKEN"
	// alertsPerHour bounds the pushes: a pool whose every account went at
	// once is told of the first ten in the hour, the rest in the log
	alertsPerHour = 10
	alertTimeout  = 20 * time.Second
)

// goneAlerts is what was told: each rest key once a spell, until it
// answers again or its rest is lifted (goneForget), and when each push
// of the last hour went.
var goneAlerts = struct {
	sync.Mutex
	told map[string]bool
	sent []time.Time
}{told: map[string]bool{}}

// alertClient sends the pushes; the transport is the default one, which
// a test binary keeps on this computer (testenv.Offline).
var alertClient = &http.Client{Timeout: alertTimeout}

// goneAlert tells, once a spell, that c is gone and rests r: the first
// refusal of an account or model so read pushes, and the ones after it
// don't until it answers again (or its rest is lifted by hand). A push
// that fails is not counted as told, so the next refusal pushes again.
func goneAlert(c candidate, status int, said string, r Rest) {
	url := strings.TrimSpace(os.Getenv(alertURLVar))
	if url == "" || r.Key == "" {
		return
	}
	now := time.Now()
	goneAlerts.Lock()
	if goneAlerts.told[r.Key] {
		goneAlerts.Unlock()
		return
	}
	kept := goneAlerts.sent[:0]
	for _, at := range goneAlerts.sent {
		if now.Sub(at) < time.Hour {
			kept = append(kept, at)
		}
	}
	goneAlerts.sent = kept
	if len(goneAlerts.sent) >= alertsPerHour {
		goneAlerts.Unlock()
		log.Printf("gateway: %s is %s (%s); not pushed, %d pushes this hour already", goneWho(c), goneWhat(r), clipRunes(said, 200), alertsPerHour)
		return
	}
	goneAlerts.told[r.Key] = true
	goneAlerts.sent = append(goneAlerts.sent, now)
	goneAlerts.Unlock()
	title, message := goneAlertText(c, status, said, r)
	token := strings.TrimSpace(os.Getenv(alertTokenVar))
	go func() {
		if err := pushAlert(url, token, title, message); err != nil {
			log.Printf("gateway: telling that %s is %s failed: %v", goneWho(c), goneWhat(r), err)
			goneAlerts.Lock()
			delete(goneAlerts.told, r.Key)
			goneAlerts.Unlock()
			return
		}
		log.Printf("gateway: told that %s is %s", goneWho(c), goneWhat(r))
	}()
}

// authAlert tells, once a spell, that c's sign-in is gone (failAuth): no
// rest is kept for it, it is passed over until signed in again, and the
// spell ends when it answers (servedCandidate's clearRest).
func authAlert(c candidate, status int, said string) {
	goneAlert(c, status, said, Rest{Key: c.restKey(), Why: failAuth, Status: status})
}

// goneWhat is what a rest says of its account: gone, or signed out.
func goneWhat(r Rest) string {
	if r.Why == failAuth {
		return "signed out"
	}
	return "gone"
}

// goneForget ends key's spell: it answered, or its rest was lifted, and
// the next time it is gone is told again.
func goneForget(key string) {
	goneAlerts.Lock()
	delete(goneAlerts.told, key)
	goneAlerts.Unlock()
}

// goneWho is the account or key c is, as a person reads it: the
// account's user even for the one an agent is signed in to, whose
// candidate is labelled by its provider alone (the dead Max account of
// 2026-12 was "claude" in the gateway's order).
func goneWho(c candidate) string {
	if a := c.p.Account; a != nil && a.User != "" {
		return c.p.ID + " (" + a.User + ")"
	}
	return c.label()
}

// goneAlertText is the push's title and message: who, what the vendor
// said, and what magpie does about it.
func goneAlertText(c candidate, status int, said string, r Rest) (string, string) {
	who := goneWho(c)
	if r.Model != "" {
		who += " · " + r.Model
	}
	if r.Why == failAuth {
		return "magpie: " + who + " is " + goneWhat(r), fmt.Sprintf("%s answered %d: %s\nmagpie passes it over and asks the others until it is signed in again in magpie.",
			who, status, clipRunes(strings.TrimSpace(said), 300))
	}
	title := "magpie: " + who + " is gone"
	message := fmt.Sprintf("%s answered %d: %s\nmagpie sets it aside for %s and asks the others; it is back when it answers again, or when Try now lifts its rest on the Routing page.",
		who, status, clipRunes(strings.TrimSpace(said), 300), restSpan(time.Until(r.Until)))
	return title, message
}

// restSpan is a rest's length, in whole hours or minutes.
func restSpan(d time.Duration) string {
	if d >= time.Hour {
		return fmt.Sprintf("%dh", int((d+30*time.Minute)/time.Hour))
	}
	return fmt.Sprintf("%dm", max(int((d+30*time.Second)/time.Minute), 1))
}

// pushAlert publishes title and message as ntfy's JSON, the shape the
// host's checks push in.
func pushAlert(url, token, title, message string) error {
	body, _ := json.Marshal(map[string]any{"title": title, "message": message, "tags": []string{"magpie", "warning"}, "priority": 4})
	ctx, cancel := context.WithTimeout(context.Background(), alertTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, url, bytes.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	res, err := alertClient.Do(req)
	if err != nil {
		return err
	}
	defer res.Body.Close()
	if res.StatusCode/100 != 2 {
		return fmt.Errorf("%s answered %s", cmp.Or(req.URL.Host, "the push"), res.Status)
	}
	return nil
}

// backSaid says a try out of its allowance, or rate limited, said when it
// is back: its rest is until a time the vendor named or the window it
// filled renews, or its words name one, as Claude Code's do ("You've hit
// your session limit · resets 8:50pm (Asia/Shanghai)", "… · resets Dec 5,
// 6am").
func backSaid(r Rest, body []byte) bool {
	switch r.By {
	case "resets", "window", "retry-after":
		return true
	}
	return backWords.Match(wordsOf(body))
}

// backWords: a refusal's words naming when it resets.
var backWords = regexp.MustCompile(`(?i)\bresets? (?:at |in |on )?(?:\d|(?:jan|feb|mar|apr|may|jun|jul|aug|sep|oct|nov|dec)[a-z]*\.? \d|(?:mon|tue|wed|thu|fri|sat|sun)[a-z]*\b|tomorrow)`)

// noteSpent keeps a try that failed with status and msg, and rested r, as
// the first out of its allowance, and the first of those that said when
// it is back.
func noteSpent(first, back **Try, status int, msg string, r Rest, body []byte) {
	if r.Why != failQuota && r.Why != failCredit && r.Why != failRate {
		return
	}
	t := &Try{Status: status, Error: msg}
	if *first == nil {
		*first = t
	}
	if *back == nil && backSaid(r, body) {
		*back = t
	}
}

// overGone is what the agent is told in place of a gone account's refusal
// when it was the last one left: the first try out of its allowance that
// said when it is back, else the first refusal, else the first other
// failure, else the first out of its allowance; nil when every one before
// it was gone too.
func overGone(spentBack, refused, other, spent *Try) *Try {
	for _, t := range []*Try{spentBack, refused, other, spent} {
		if t != nil {
			return t
		}
	}
	return nil
}
