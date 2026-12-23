package cli

import (
	"strings"
	"testing"

	"github.com/yetone/magpie/internal/gui"
)

// magpie web on loopback behind a reverse proxy (#1479) prints the proxy's
// link with the key when told the proxy's address, so nobody joins
// "/?k=…" onto it by hand: MAGPIE_WEB_URL, else MAGPIE_PUBLIC_URL with no
// port (one with a port isn't a proxy). None is printed without either.
func TestWebProxyLink(t *testing.T) {
	key := "/?k=0123456789abcdef"
	for _, c := range []struct{ env, want string }{
		{"https://magpie.example.com", "https://magpie.example.com/?k=0123456789abcdef"},
		{"https://magpie.example.com/", "https://magpie.example.com/?k=0123456789abcdef"},
		{"magpie.example.com", "http://magpie.example.com/?k=0123456789abcdef"},
		{"https://example.com/magpie/", "https://example.com/magpie/?k=0123456789abcdef"},
		{"http://192.168.1.20:3425", ""},
		{"", ""},
	} {
		t.Setenv("MAGPIE_PUBLIC_URL", c.env)
		if got := proxyLink(key); got != c.want {
			t.Errorf("MAGPIE_PUBLIC_URL=%q: %q, want %q", c.env, got, c.want)
		}
	}
	// the page's own proxy address, when the gateway's is elsewhere
	t.Setenv("MAGPIE_PUBLIC_URL", "https://api.example.com")
	for _, c := range []struct{ env, want string }{
		{"https://magpie.example.com/", "https://magpie.example.com/?k=0123456789abcdef"},
		{"magpie.example.com:8443", "https://magpie.example.com:8443/?k=0123456789abcdef"},
		{"https://magpie.example.com/?x=1", ""},
		{"ftp://magpie.example.com", ""},
	} {
		t.Setenv("MAGPIE_WEB_URL", c.env)
		if got := proxyLink(key); got != c.want {
			t.Errorf("MAGPIE_WEB_URL=%q: %q, want %q", c.env, got, c.want)
		}
	}
}

// `magpie web` opens the app's page when the app serves it on the port it
// would take, and starts its own on any other.
func TestWebSamePort(t *testing.T) {
	for _, c := range []struct {
		a, b string
		want bool
	}{
		{"127.0.0.1:3430", "127.0.0.1:3430", true},
		{"0.0.0.0:3430", "127.0.0.1:3430", true},
		{"127.0.0.1:3430", "0.0.0.0:3431", false},
		{"", "127.0.0.1:3430", false},
		{"127.0.0.1:3430", "3430", false},
	} {
		if got := samePort(c.a, c.b); got != c.want {
			t.Errorf("samePort(%q, %q) = %v", c.a, c.b, got)
		}
	}
}

// The start-up banner goes into a service's or a container's log, which
// outlives the run. A MAGPIE_WEB_KEY outlives it too, so every link the
// banner prints (the page's, the network's, the proxy's) names it by its
// first 4 characters; a run's own key, gone with the run, is printed
// whole, as the link is the only way in. One fixed key is shaped like a
// run's (32 hex digits, what `openssl rand -hex 16` makes), so the banner
// can't tell them apart by their look.
func TestWebBannerHidesAFixedKey(t *testing.T) {
	const run = "0123456789abcdef0123456789abcdef"
	for _, c := range []struct {
		name, addr, public, proxy, want string
	}{
		{"network", "0.0.0.0:3430", "http://192.168.1.20:3425", "", "  on the network http://192.168.1.20:3430/?k="},
		{"proxy", "127.0.0.1:3430", "", "https://magpie.example.com", "  through your proxy https://magpie.example.com/?k="},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Setenv("MAGPIE_PUBLIC_URL", c.public)
			t.Setenv("MAGPIE_WEB_URL", c.proxy)
			banner := func(env, key string) string {
				t.Setenv("MAGPIE_WEB_KEY", env)
				out, _ := stdoutOf(t, func() error {
					printWeb(&gui.Web{Addr: c.addr, Link: "http://127.0.0.1:3430/?k=" + key})
					return nil
				})
				return out
			}

			for _, fixed := range []string{"keep0123456789-fixed.web_key~", "fe110123456789abcdef0123456789ab"} {
				out := banner(fixed, fixed)
				if strings.Contains(out, fixed[:5]) {
					t.Errorf("MAGPIE_WEB_KEY %s printed past its first 4 characters:\n%s", fixed[:4], out)
				}
				shown := "?k=" + fixed[:4] + "…"
				for _, l := range []string{"magpie web on http://127.0.0.1:3430/?k=", c.want} {
					if !strings.Contains(out, l+fixed[:4]+"…\n") {
						t.Errorf("no %q naming MAGPIE_WEB_KEY %s by its first 4 characters:\n%s", l, fixed[:4], out)
					}
				}
				if n, hidden := strings.Count(out, "?k="), strings.Count(out, shown); n != 3 || hidden != 2 {
					// two links and the line saying how to open one
					t.Errorf("%d ?k= in the banner, %d of them %s, want 3 and 2:\n%s", n, hidden, shown, out)
				}
				if !strings.Contains(out, "?k=<MAGPIE_WEB_KEY>") {
					t.Errorf("the banner doesn't say how to open the page with MAGPIE_WEB_KEY:\n%s", out)
				}
			}

			out := banner("", run)
			for _, l := range []string{"magpie web on http://127.0.0.1:3430/?k=", c.want} {
				if !strings.Contains(out, l+run+"\n") {
					t.Errorf("no %q with this run's whole key:\n%s", l, out)
				}
			}
		})
	}
}
