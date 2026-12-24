package gateway

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/yetone/magpie/internal/plugin"
	"github.com/yetone/magpie/internal/provider"
	"github.com/yetone/magpie/internal/testenv"
)

// A plugin account whose proxy is down, HTTP or SOCKS5, never reached its
// vendor: as for a built-in's (TestProxyDownDoesNotRest), the next account
// answers and the first isn't set aside.
func TestPluginProxyDownDoesNotRest(t *testing.T) {
	bun := testenv.Bun(t)
	// serve signs the fake plugin's accounts a and b in, a asked first, and
	// sends their requests to base, each through its proxy
	serve := func(t *testing.T, base string, proxies map[string]string) *Server {
		t.Helper()
		fresh(t)
		for _, k := range []string{"HTTPS_PROXY", "https_proxy", "HTTP_PROXY", "http_proxy", "ALL_PROXY", "all_proxy", "NO_PROXY", "no_proxy"} {
			t.Setenv(k, "")
		}
		t.Setenv("MAGPIE_BUN", bun)
		t.Cleanup(plugin.Settle)
		t.Setenv("FAKE_BASE", base)

		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
		defer cancel()
		abs, _ := filepath.Abs("../plugin/testdata/fake/index.js")
		if _, err := plugin.Add(ctx, abs); err != nil {
			t.Fatal(err)
		}
		if _, err := plugin.Providers(ctx); err != nil {
			t.Fatal(err)
		}
		for _, team := range []string{"a", "b"} {
			st, err := provider.StartPluginSignIn("fakeco", 1, map[string]string{"where": "work", "team": team})
			if err != nil {
				t.Fatal(err)
			}
			if err := provider.SubmitSignInCallback(st.ID, "good"); err != nil {
				t.Fatal(err)
			}
		}
		if _, err := plugin.Providers(ctx); err != nil {
			t.Fatal(err)
		}
		if err := provider.SwitchLogin("fakeco", "a@fake"); err != nil {
			t.Fatal(err)
		}
		p, err := provider.Find("fakeco")
		if err != nil {
			t.Fatal(err)
		}
		p.AccountProxies = proxies
		if err := provider.Save(*p); err != nil {
			t.Fatal(err)
		}
		return New()
	}
	for _, scheme := range []string{"http", "socks5"} {
		t.Run(scheme, func(t *testing.T) {
			// the proxy b goes through, which answers as the vendor
			good := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				io.ReadAll(r.Body)
				who := strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer fresh-r-")
				w.Header().Set("Content-Type", "text/event-stream")
				fmt.Fprint(w, `data: {"id":"c","object":"chat.completion.chunk","model":"fake-1","choices":[{"index":0,"delta":{"role":"assistant","content":"from `+who+`"},"finish_reason":null}]}`+"\n\n")
				fmt.Fprint(w, `data: {"id":"c","object":"chat.completion.chunk","model":"fake-1","choices":[{"index":0,"delta":{},"finish_reason":"stop"}]}`+"\n\ndata: [DONE]\n\n")
			}))
			defer good.Close()
			down := deadAddr(t, good.Listener.Addr().String())
			s := serve(t, "http://vendor.invalid/v1", map[string]string{"a@fake": scheme + "://" + down, "b@fake": good.URL})
			for i := 0; i < 2; i++ {
				code, body := postAs(t, s, "", `{"model":"fakeco/fake-1","messages":[{"role":"user","content":"hi"}]}`)
				if code != 200 || !strings.Contains(body, "from b") {
					t.Fatalf("request %d: %d %s", i, code, body)
				}
				r := s.trace.routes[len(s.trace.routes)-1]
				if len(r.Tries) != 2 {
					t.Fatalf("request %d: tries %+v", i, r.Tries)
				}
				if f := r.Tries[0]; f.Fail != "proxy" || f.Rest != nil || !strings.Contains(f.Error, down) {
					t.Fatalf("request %d: a's try %+v", i, f)
				}
			}
			restingUntil.Lock()
			n := len(restingUntil.m)
			restingUntil.Unlock()
			if n != 0 {
				t.Fatalf("%d set aside over a proxy that was down", n)
			}
		})
	}
	// An https vendor is reached through a tunnel the proxy opens. The
	// loopback proxy in front of a SOCKS5 one that is down turns the tunnel
	// away (502), and a Bun from 1.4.4 on fails the fetch for it, where
	// 1.4.2 gave the 502 back as the answer: the proxy's failure either way.
	// b's proxy, an HTTP one, is down too, as no test server here can be
	// the https vendor at the tunnel's end; b, the last one left, is tried
	// again.
	t.Run("https", func(t *testing.T) {
		downSOCKS := deadAddr(t)
		downHTTP := deadAddr(t, downSOCKS)
		s := serve(t, "https://vendor.invalid/v1", map[string]string{"a@fake": "socks5://" + downSOCKS, "b@fake": "http://" + downHTTP})
		for i := 0; i < 2; i++ {
			code, body := postAs(t, s, "", `{"model":"fakeco/fake-1","messages":[{"role":"user","content":"hi"}]}`)
			if code == 200 {
				t.Fatalf("request %d: %d %s with both proxies down", i, code, body)
			}
			r := s.trace.routes[len(s.trace.routes)-1]
			if len(r.Tries) < 2 {
				t.Fatalf("request %d: tries %+v", i, r.Tries)
			}
			for j, f := range r.Tries {
				who, down := "b", downHTTP
				if j == 0 {
					who, down = "a", downSOCKS
				}
				if f.Fail != "proxy" || f.Rest != nil || !strings.Contains(f.Error, down) {
					t.Fatalf("request %d: %s's try %+v", i, who, f)
				}
			}
		}
		restingUntil.Lock()
		n := len(restingUntil.m)
		restingUntil.Unlock()
		if n != 0 {
			t.Fatalf("%d set aside over proxies that were down", n)
		}
	})
}
