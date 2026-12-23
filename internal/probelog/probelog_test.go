package probelog

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
	"unicode/utf8"
)

func catch(t *testing.T) *[]Row {
	t.Helper()
	var rows []Row
	old := Sink
	Sink = func(r Row) { rows = append(rows, r) }
	t.Cleanup(func() { Sink = old })
	return &rows
}

// A row keeps a URL's host and path, never its query (Gemini's ?key=) or
// its user:password; a GET says so; a provider not yet saved goes by its
// host; a context with no mark writes nothing.
func TestNoteKeepsNoSecret(t *testing.T) {
	rows := catch(t)
	ctx := WithModel(With(context.Background(), KindList, "", ""), "m")
	Note(ctx, "https://user:pw@api.example/v1beta/models?key=sk-1#x", http.MethodGet, time.Now(), 200, nil)
	Note(context.Background(), "https://api.example/v1", http.MethodPost, time.Now(), 200, nil)
	Note(With(context.Background(), KindTest, "relay", "me"), "https://api.example", http.MethodPost, time.Now(), 0, errors.New("dial: refused"))
	if len(*rows) != 2 {
		t.Fatalf("%+v", *rows)
	}
	a, b := (*rows)[0], (*rows)[1]
	if a.Host != "api.example" || a.Endpoint != "GET /v1beta/models" || a.Provider != "api.example" || a.Kind != KindList || a.Model != "m" {
		t.Errorf("%+v", a)
	}
	if b.Endpoint != "/" || b.Provider != "relay" || b.Account != "me" || b.Error != "dial: refused" || b.Model != "" {
		t.Errorf("%+v", b)
	}
}

// The transport writes a marked request down once, and none that a caller
// took or that has no mark; a kind set inside another replaces it and
// keeps the model.
func TestTransportOnce(t *testing.T) {
	rows := catch(t)
	srv := httptest.NewServer(http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) { rw.WriteHeader(http.StatusTeapot) }))
	defer srv.Close()
	c := &http.Client{Transport: Transport(http.DefaultTransport)}
	marked := WithModel(With(context.Background(), KindTest, "p", ""), "m")
	inner := With(marked, KindList, "p", "")
	for _, ctx := range []context.Context{marked, Taken(marked), context.Background(), inner} {
		req, _ := http.NewRequestWithContext(ctx, http.MethodPost, srv.URL+"/x", nil)
		res, err := c.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		res.Body.Close()
	}
	if len(*rows) != 2 || (*rows)[0].Status != http.StatusTeapot || (*rows)[0].Kind != KindTest || (*rows)[1].Kind != KindList || (*rows)[1].Model != "m" {
		t.Fatalf("%+v", *rows)
	}
	if Pending(Taken(marked)) || !Pending(inner) || Kind(inner) != KindList {
		t.Fatal("marks")
	}
}

// A failed answer is written down with its own words — the error's message
// when it has one, else its text, else the status's name — scrubbed of any
// secret and clipped, and the caller still reads the whole body; an answer
// under 400 is written with none, its body unread. GitHub's 401 on a
// Copilot account's token trade, 274 rows of a gateway's request log, had
// no words at all.
func TestFailedAnswerKeepsItsWords(t *testing.T) {
	long := strings.Repeat("overloaded ", 60)
	for _, x := range []struct {
		name, ctype, body string
		status            int
		want              string
	}{
		{"GitHub's", "application/json", `{"message":"Bad credentials","documentation_url":"https://docs.github.com/rest"}`, 401, "Bad credentials"},
		{"an error object", "application/json", `{"error":{"message":"Zed: Student plan credits consumed.","type":"forbidden"}}`, 403, "Zed: Student plan credits consumed."},
		{"a detail", "application/json", `{"detail":{"error":"This request exceeds your plan's set usage limit"}}`, 432, "This request exceeds your plan's set usage limit"},
		{"text", "text/html", "<html><body>\n  502   Bad\tGateway </body></html>", 502, "<html><body> 502 Bad Gateway </body></html>"},
		{"nothing", "", "", 500, "Internal Server Error"},
		{"a key in it", "application/json", `{"error":{"message":"invalid x-api-key sk-ant-api03-AbCdEfGhIjKlMnOpQrStUvWxYz0123456789abcdEFGHijklMNOPqrstUVWXyz-AbCdEf_GhIjKlAA"}}`, 401, "invalid x-api-key [REDACTED"},
		{"long", "text/plain", long, 503, strings.TrimSpace(long)[:299]},
		{"answered", "application/json", `{"data":[{"id":"m"}],"token":"tid=secret"}`, 200, ""},
	} {
		t.Run(x.name, func(t *testing.T) {
			rows := catch(t)
			srv := httptest.NewServer(http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) {
				if x.ctype != "" {
					rw.Header().Set("Content-Type", x.ctype)
				}
				rw.WriteHeader(x.status)
				io.WriteString(rw, x.body)
			}))
			defer srv.Close()
			c := &http.Client{Transport: Transport(http.DefaultTransport)}
			req, _ := http.NewRequestWithContext(With(context.Background(), KindList, "copilot", "me"), http.MethodGet, srv.URL+"/copilot_internal/v2/token", nil)
			res, err := c.Do(req)
			if err != nil {
				t.Fatal(err)
			}
			b, _ := io.ReadAll(res.Body)
			res.Body.Close()
			if string(b) != x.body {
				t.Fatalf("the caller read %q", b)
			}
			if len(*rows) != 1 || (*rows)[0].Status != x.status || !strings.HasPrefix((*rows)[0].Error, x.want) || x.want == "" && (*rows)[0].Error != "" {
				t.Fatalf("%+v, want %q", *rows, x.want)
			}
			if strings.Contains((*rows)[0].Error, "AbCdEfGh") || utf8.RuneCountInString((*rows)[0].Error) > 301 {
				t.Fatalf("kept %q", (*rows)[0].Error)
			}
		})
	}
}

// A key that straddles failedWords' 300-character cut is still scrubbed:
// none of its secret part is left in the row's words. Cut first, the part
// before the cut was too short for the scrubber to know, and up to 33 of a
// GitHub token's 40 characters went into the log (the review on #5,
// issuecomment-7704108518: 26 of the 35 places the cut can fall in it).
func TestKeyAcrossTheClipIsScrubbed(t *testing.T) {
	key := "ghp_" + strings.Repeat("A1b2C3d4E5", 4)[:36]
	for keep := 8; keep <= len(key)+2; keep++ {
		msg := strings.Repeat("x", 300-keep-1) + " " + key + " and the rest"
		res := &http.Response{StatusCode: 401, Body: io.NopCloser(strings.NewReader(`{"message":"` + msg + `"}`))}
		if got := failedWords(res); strings.Contains(got, key[:8]) {
			t.Errorf("keep %d: %q of the key left in %q", keep, key[:8], got[max(0, len(got)-60):])
		}
	}
}

// A secret the scrubber knows only whole is scrubbed wherever the cut
// falls in it: a URL's password, which its @ ends, and a private key,
// which its END line does. The whole text is scrubbed before the cut, not
// the part kept and a margin, nor the part kept with a split word left out.
// The key has an RSA-2048 key's 26 lines, 1,821 characters with its line
// breaks made spaces, so a scrub of the first 2,080 characters or fewer
// leaves part of it; and what is looked for is the secret's first 12
// characters, so a cut that keeps 12 of them is seen. A 6-line key looked
// for by characters 20 to 30 let a 703-character scrub pass (the review on
// #5, issuecomment-7979388728).
func TestWholeSecretAcrossTheClipIsScrubbed(t *testing.T) {
	pw := "Zq7Wm2Xp9KcR4tLv8Hs1Nd6Fb3Gj5Ye0Ua2Ei7Ok9Pw4Ql1Mz8Xr6Tc3Vh5Bn0Sd"
	line := "MIIEvQIBADANBgkqhkiG9w0BAQEFAASCBKcwggSjAgEAAoIBAQC7V" + "n3kQ8pXc2LwT0a"
	for _, x := range []struct{ name, secret, part string }{
		{"a URL's password", "https://deploy:" + pw + "@db.example.com/x", pw[:12]},
		{"a private key", "-----BEGIN PRIVATE KEY-----\\n" + strings.Repeat(line+"\\n", 26) + "-----END PRIVATE KEY-----", line[:12]},
	} {
		for keep := 1; keep <= min(len(x.secret)+2, 299); keep++ {
			msg := strings.Repeat("x", 300-keep-1) + " " + x.secret + " and the rest"
			res := &http.Response{StatusCode: 401, Body: io.NopCloser(strings.NewReader(`{"message":"` + msg + `"}`))}
			if got := failedWords(res); strings.Contains(got, x.part) {
				t.Errorf("%s, keep %d: %q left in %q", x.name, keep, x.part, got[max(0, len(got)-60):])
				break
			}
		}
	}
}
