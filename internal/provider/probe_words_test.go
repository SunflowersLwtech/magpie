package provider

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/yetone/magpie/internal/probelog"
)

// A test's request a provider's Do sends (a plugin's fetch, a client of the
// account's own) is written down with what a failed answer said, as the
// transport writes the others (probelog.NoteResponse): Zed's 403 on a Test
// had a row with no words. The caller still reads the whole body.
func TestDoNotesTheFailedAnswersWords(t *testing.T) {
	var rows []probelog.Row
	old := probelog.Sink
	probelog.Sink = func(r probelog.Row) { rows = append(rows, r) }
	t.Cleanup(func() { probelog.Sink = old })
	const said = `{"error":{"message":"Zed: Student plan credits consumed."}}`
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusForbidden)
		io.WriteString(w, said)
	}))
	defer srv.Close()
	req, _ := http.NewRequestWithContext(probelog.With(context.Background(), probelog.KindTest, "zed", "me"), http.MethodPost, srv.URL+"/completion", nil)
	res, err := Provider{ID: "zed"}.Do(&http.Client{}, req)
	if err != nil {
		t.Fatal(err)
	}
	b, _ := io.ReadAll(res.Body)
	res.Body.Close()
	if string(b) != said {
		t.Fatalf("the caller read %q", b)
	}
	if len(rows) != 1 || rows[0].Status != 403 || rows[0].Error != "Zed: Student plan credits consumed." || rows[0].Provider != "zed" {
		t.Fatalf("%+v", rows)
	}
}
