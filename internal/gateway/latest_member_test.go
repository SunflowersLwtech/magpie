package gateway

import (
	"encoding/json"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/yetone/magpie/internal/access"
	"github.com/yetone/magpie/internal/provider"
)

// A routing group's "<provider>/<family>-latest" member, and a request
// naming one, go to the newest model of the family the provider serves
// (provider's latestIn): the vendor is asked for glm-5.4 once its list
// has it, never for "glm-latest". A gateway key held to some models is
// held by the model the alias reaches, not by the alias: one given
// glm-5.3 alone isn't given glm-5.4 by asking for wb/glm-latest.
func TestLatestMemberAsksTheNewest(t *testing.T) {
	fresh(t)
	up := &fake{t: t, ctype: "application/json", reply: `{"id":"from-wb","choices":[]}`}
	srv := httptest.NewServer(up)
	t.Cleanup(srv.Close)
	wb := provider.Provider{ID: "wb", Name: "WB", Key: "k", Models: []string{"glm-5.3", "glm-5.3-flash"}, Chat: srv.URL + "/v1"}
	if err := provider.Save(wb); err != nil {
		t.Fatal(err)
	}
	if err := provider.SaveGroup(provider.Group{ID: "frontier", Name: "Frontier", Members: []string{"wb/glm-latest"}, Routing: provider.Ordered}); err != nil {
		t.Fatal(err)
	}
	asked := func() string {
		var b struct{ Model string }
		if err := json.Unmarshal(up.got, &b); err != nil {
			return "nothing"
		}
		return b.Model
	}
	req := func(model string) string {
		return `{"model":"` + model + `","messages":[{"role":"user","content":"hi"}]}`
	}
	if code, body := post(t, "/v1/chat/completions", req("group/frontier")); code != 200 || asked() != "glm-5.3" {
		t.Fatalf("before 5.4: %d %s, vendor asked for %q", code, body, asked())
	}
	wb.Models = append(wb.Models, "glm-5.4")
	if err := provider.Save(wb); err != nil {
		t.Fatal(err)
	}
	for _, model := range []string{"group/frontier", "wb/glm-latest"} {
		if code, body := post(t, "/v1/chat/completions", req(model)); code != 200 || !strings.Contains(body, "from-wb") || asked() != "glm-5.4" {
			t.Fatalf("%s: %d %s, vendor asked for %q", model, code, body, asked())
		}
	}

	keys, secrets := newCaller(t, "Old", "New")
	for i, m := range []string{"wb/glm-5.3", "wb/glm-5.4"} {
		if _, err := access.Update("models-key", access.Change{Key: keys[i].ID, Models: []string{m}}); err != nil {
			t.Fatal(err)
		}
	}
	h := New().Handler()
	chat := func(secret, model string) *httptest.ResponseRecorder {
		r := httptest.NewRequest("POST", "/v1/chat/completions", strings.NewReader(req(model)))
		r.Header.Set("Authorization", "Bearer "+secret)
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		return w
	}
	calls := up.calls
	if w := chat(secrets[0], "wb/glm-latest"); w.Code != 403 || up.calls != calls {
		t.Fatalf("a key given glm-5.3 alone: %d %s, vendor asked %d times more", w.Code, w.Body.String(), up.calls-calls)
	}
	if w := chat(secrets[1], "wb/glm-latest"); w.Code != 200 || asked() != "glm-5.4" {
		t.Fatalf("a key given glm-5.4: %d %s, vendor asked for %q", w.Code, w.Body.String(), asked())
	}
}
