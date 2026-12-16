# Changelog (SunflowersLwtech/magpie)

What this fork carries on top of upstream v0.1.2421, the line its gateway
runs (`seat-reset-always-2421`). Each entry names the code and the tests
that hold it; [docs/subsystems/gateway-routing.md](docs/subsystems/gateway-routing.md)
has the whole behavior.

## Error classification

How the gateway reads a vendor's refusal, and what it tells the agent.

- **An account its vendor says is gone rests six hours, and someone is
  told.** Anthropic's 403 "Your organization has disabled Claude
  subscription access for Claude Code" (`oauth_org_not_allowed`) was an
  unknown failure: a backoff of 1 to 10 minutes, then back in the order.
  It is now `gone` (`failGone`, `goneSaid` in `internal/gateway/gone.go`):
  the account rests 6 hours, the last one left included, it isn't asked
  while any other candidate is left (`probeOne`), and one push goes to the
  ntfy topic in `MAGPIE_ALERT_NTFY_URL` (bearer `MAGPIE_ALERT_NTFY_TOKEN`)
  per spell, at most 10 an hour. An answer, or Try now on the Routing page,
  ends the rest and the spell. Relayed by another computer's magpie, it
  rests that model there alone, as the remote's quota refusals do
  (`remoteModelRest`): the remote's other models are still asked.
- **A gone account's error no longer covers the others'.** When every
  try failed and the last one left was gone, the agent got the gone
  account's 403 ("Please run /login" in Claude Code) though a seat before
  it had said "You've hit your weekly limit · resets Dec 5, 6am". The
  agent is now told, in this order, an earlier try out of its allowance
  that said when it is back (with Retry-After), an earlier refusal, any
  other earlier failure, or any earlier try out of its allowance; the gone
  account's own words only when every try was gone (`overGone`).
- **A refusal by the vendor's safety filter is not asked of another
  account by default.** A 400 refusal (Claude's `refusal` stop, a
  `content_filter`, a policy refusal) was asked of every account and group
  member left, so one cyber refusal on a Team seat went on to the pool's
  next seat (2026-12-11 22:24, route 1796586282890), refused the same and
  counted against it too. With `refusalRetries` unset it now goes back to
  the agent at once (`refusalAsksAgain`); Settings › Replies › *Ask again
  after a refusal* still sets 1, 2, 3 or *All* (saved as -1). Upstream asks
  every one left when it is unset.
- **A Claude Code reply that ends before its stop is a failure, not a
  200.** When Claude Code went in the middle of a reply (crashed, killed,
  out of processes), the bridge ended the stream as if whole, so a tool
  call whose input was still streaming reached the agent as the call
  with input `{}` (three times on 2026-11-12), and a whole reply was a
  200 with the half or nothing. Now (`relay` in
  `internal/gateway/claude_subscription.go`): nothing of the answer yet
  is a 502 "ended without an answer" another account can take; a stream
  that had begun ends in an error event ("cut short: it ended before its
  stop"), and the try counts as failed; a whole reply is a 502. A Claude
  Code that can't start or aborts before its input stays a 502.
- **Other vendors' dead accounts and models are gone too, and the agent
  is told so plainly.** Devin's "This model is no longer available for
  your account" (1,903 rows, the model alone rests) and "failed to
  validate Devin token: Account unavailable", the Devin and Zed plugins'
  "sign-in has expired — sign in again", Zed's "Student plan credits
  consumed" (338), Copilot's "Copilot is signed out (Bad credentials)",
  and the bridge's "could not authenticate this account" relayed by
  another magpie, rest 6 hours, push once and are left out of the chain
  like Anthropic's org refusal. A signed-out Claude account (`failAuth`)
  pushes once ("signed out") and no longer stands for the others' errors.
  When every one asked was gone or signed out, the agent is told the last
  one's words at 400, or 404 for a model gone (`goneTold`): not the
  vendor's 502, which Claude Code shows as "a server-side issue, usually
  temporary", nor its 401/403, which it shows as "Please run /login"; the
  usage row keeps the vendor's status and words.
- **A failed probe's row says what the vendor said.** magpie's own
  requests (a model list, a Test, Detect APIs) were written to the request
  log with a status and no words unless the connection itself failed: 274
  rows of GitHub's 401 on a Copilot account's token trade, and Zed's 403
  on a Test, said nothing. An answer of 400 or over now keeps its error's
  message, else its text (secrets scrubbed, then cut to 300 characters
  at most, so a key the cut would split isn't left in part;
  `probelog.NoteResponse`), and the caller still reads the whole body.
  The gateway's own rows already kept the vendor's words.
- **A tool call id over 64 characters is bound for every upstream that
  checks it, and comes back as the client's.** Copilot refused a Claude
  Code session's compaction on 2026-11-12 ("Invalid 'input[2].call_id':
  string too long … length 71"), and the session was stuck. Only the
  ChatGPT backend paths bound call ids. Now a call id over 64 goes as its
  sha256 hex (`provider.BoundCallID`), the call and its result alike, to a
  Chat upstream, to a Responses upstream known to check ids (OpenAI,
  Azure, Codex, Copilot), and to any Responses upstream after it refuses
  one (asked again once, bound from then on); other Responses upstreams
  get the ids as they came. magpie keeps the last 8,192 ids it cut down, so
  a reply or an error naming a bound id names the client's own
  (`provider.UnboundCallID`). Ported from upstream f88664839 and
  b3cd16865.
