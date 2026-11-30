package provider

import (
	"bytes"
	"os"
	"slices"
	"testing"

	"github.com/yetone/magpie/internal/catalog"
)

// A routing group's member "<provider>/<family>-latest" is the newest
// model of the family its provider serves now (latestIn): a group that
// tries GLM after Kimi moves from glm-5.3 to glm-5.4 the day a provider's
// list has it, in the member's place, without the group being saved
// again, while a provider that doesn't list it yet keeps its glm-5.3.

// latestHome is a sandbox with two providers serving what list gives
// them.
func latestHome(t *testing.T) (list func(pid string, ids ...string)) {
	t.Helper()
	azureHome(t)
	list = func(pid string, ids ...string) {
		t.Helper()
		var ms []catalog.Model
		for _, id := range ids {
			ms = append(ms, catalog.Model{ID: id})
		}
		if err := catalog.SaveLive(pid, "https://"+pid+".example.invalid/v1", ms); err != nil {
			t.Fatal(err)
		}
	}
	for _, pid := range []string{"wb", "tc"} {
		if err := Save(Provider{ID: pid, Name: pid, Key: "sk-x", Chat: "https://" + pid + ".example.invalid/v1"}); err != nil {
			t.Fatal(err)
		}
	}
	return list
}

// sentTo are the "provider/model" a group's members are sent to, in its
// order.
func sentTo(t *testing.T, gid string) []string {
	t.Helper()
	_, ms, ok := FindGroup(GroupPrefix + gid)
	if !ok {
		t.Fatalf("no group %s", gid)
	}
	var out []string
	for _, m := range ms {
		out = append(out, m.Provider.ID+"/"+m.Model)
	}
	return out
}

func TestLatestMemberFollowsTheList(t *testing.T) {
	list := latestHome(t)
	list("wb", "kimi-k3.1-pro", "glm-5.3", "glm-5.3-flash")
	list("tc", "glm-5.3", "deepseek-v4-pro")
	if err := SaveGroup(Group{ID: "frontier", Name: "Frontier", Members: []string{"wb/kimi-k3.1-pro", "wb/glm-latest", "tc/glm-latest", "tc/deepseek-v4-pro"}}); err != nil {
		t.Fatal(err)
	}
	if got, want := sentTo(t, "frontier"), []string{"wb/kimi-k3.1-pro", "wb/glm-5.3", "tc/glm-5.3", "tc/deepseek-v4-pro"}; !slices.Equal(got, want) {
		t.Fatalf("before 5.4: sent to %v, want %v", got, want)
	}
	saved, err := os.ReadFile(Path())
	if err != nil {
		t.Fatal(err)
	}

	list("wb", "kimi-k3.1-pro", "glm-5.3", "glm-5.3-flash", "glm-5.4")
	if got, want := sentTo(t, "frontier"), []string{"wb/kimi-k3.1-pro", "wb/glm-5.4", "tc/glm-5.3", "tc/deepseek-v4-pro"}; !slices.Equal(got, want) {
		t.Errorf("with 5.4 listed: sent to %v, want %v", got, want)
	}
	if now, err := os.ReadFile(Path()); err != nil || !bytes.Equal(now, saved) {
		t.Errorf("the group was written again (%v): it follows the list as it is read", err)
	}
	for _, id := range []string{"wb/glm-latest", "wb/GLM-Latest"} {
		if p, m, ok := Resolve(id); !ok || p.ID != "wb" || m != "glm-5.4" {
			t.Errorf("Resolve(%s) = %s %q %v, want wb glm-5.4", id, p.ID, m, ok)
		}
	}
	if p, m, ok := ResolveRoute("tc/glm-latest"); !ok || p.ID != "tc" || m != "glm-5.3" {
		t.Errorf("ResolveRoute(tc/glm-latest) = %s %q %v, want tc glm-5.3", p.ID, m, ok)
	}
	if id, ok := LatestModel("wb/glm-latest"); !ok || id != "wb/glm-5.4" {
		t.Errorf("LatestModel = %q %v, want wb/glm-5.4", id, ok)
	}

	// the list without it again: back to the newest there is
	list("wb", "kimi-k3.1-pro", "glm-5.3")
	if got, want := sentTo(t, "frontier"), []string{"wb/kimi-k3.1-pro", "wb/glm-5.3", "tc/glm-5.3", "tc/deepseek-v4-pro"}; !slices.Equal(got, want) {
		t.Errorf("5.4 gone: sent to %v, want %v", got, want)
	}
}

// The version numbers an alias gives hold it there, and an id the vendor
// lists itself, its own -latest, is that model, not one magpie picks.
func TestLatestMemberVersionAndOwnAlias(t *testing.T) {
	list := latestHome(t)
	list("wb", "glm-5.3", "glm-5.4", "glm-6", "gemini-pro-latest", "gemini-3.1-pro")
	for id, want := range map[string]string{
		"wb/glm-latest":        "glm-6",
		"wb/glm-5-latest":      "glm-5.4",
		"wb/glm-5.3-latest":    "glm-5.3",
		"wb/gemini-pro-latest": "gemini-pro-latest",
	} {
		if p, m, ok := ResolveRoute(id); !ok || p.ID != "wb" || m != want {
			t.Errorf("ResolveRoute(%s) = %s %q %v, want wb %s", id, p.ID, m, ok, want)
		}
	}
	if _, ok := LatestModel("wb/glm-7-latest"); ok {
		t.Error("LatestModel(wb/glm-7-latest) names a model no list has")
	}
	if _, ok := LatestModel("wb/glm-5.4"); ok {
		t.Error("LatestModel(wb/glm-5.4) took a model's own id for an alias")
	}

	// the vendor's own glm-latest, left unticked: that model, which a
	// group doesn't reach, never another the user ticked
	list("tc", "glm-5.3", "glm-5.4", "glm-latest")
	p, err := Find("tc")
	if err != nil {
		t.Fatal(err)
	}
	p.Models = []string{"glm-5.3", "glm-5.4"}
	if err := Save(*p); err != nil {
		t.Fatal(err)
	}
	if p, m, ok := Resolve("tc/glm-latest"); !ok || p.ID != "tc" || m != "glm-latest" {
		t.Errorf("Resolve(tc/glm-latest) = %s %q %v, want the vendor's own tc glm-latest", p.ID, m, ok)
	}
	if p, m, ok := ResolveRoute("tc/glm-latest"); ok {
		t.Errorf("ResolveRoute(tc/glm-latest) = %s %q: the vendor's own, unticked, is no group's", p.ID, m)
	}
	if id, ok := LatestModel("tc/glm-latest"); ok {
		t.Errorf("LatestModel(tc/glm-latest) = %s: the vendor lists that id itself", id)
	}
}

// A member that reaches a model the group names already is asked once,
// where it was met first, as any model met again is; one the user
// unticked in its provider's list is reached by none of them.
func TestLatestMemberOnceAndPicked(t *testing.T) {
	list := latestHome(t)
	list("wb", "glm-5.3", "glm-5.4")
	list("tc", "glm-5.3")
	if err := SaveGroup(Group{ID: "glm", Name: "GLM", Members: []string{"wb/glm-5.4", "wb/glm-latest", "tc/glm-latest"}}); err != nil {
		t.Fatal(err)
	}
	_, ms, ok := FindGroup("group/glm")
	var got []string
	for _, m := range ms {
		got = append(got, m.ID+"→"+m.Provider.ID+"/"+m.Model)
	}
	if !ok || len(ms) != 2 || ms[0].Model != "glm-5.4" || len(ms[0].Also) != 1 || ms[0].Also[0].ID != "wb/glm-latest" || ms[1].Provider.ID != "tc" {
		t.Fatalf("members %v, want wb/glm-5.4 once (wb/glm-latest with it), then tc/glm-5.3", got)
	}

	// picks that leave glm-5.4 out: the newest of those served
	p, err := Find("wb")
	if err != nil {
		t.Fatal(err)
	}
	p.Models = []string{"glm-5.3"}
	if err := Save(*p); err != nil {
		t.Fatal(err)
	}
	if got, want := sentTo(t, "glm"), []string{"wb/glm-5.3", "tc/glm-5.3"}; !slices.Equal(got, want) {
		t.Errorf("glm-5.4 unticked: sent to %v, want %v", got, want)
	}
}

// A provider's fallback may name one too: a request its own accounts
// can't take goes on to the newest of the family the fallback's provider
// lists then (FallbackModels, as the gateway reaches it).
func TestLatestFallback(t *testing.T) {
	list := latestHome(t)
	list("wb", "glm-5.3")
	list("tc", "kimi-k3.1-pro")
	tc, err := Find("tc")
	if err != nil {
		t.Fatal(err)
	}
	tc.Fallback = []string{"wb/glm-latest"}
	if err := Save(*tc); err != nil {
		t.Fatal(err)
	}
	reached := func() []string {
		tc, err := Find("tc")
		if err != nil {
			t.Fatal(err)
		}
		var out []string
		for _, m := range FallbackModels(*tc) {
			out = append(out, m.Provider.ID+"/"+m.Model)
		}
		return out
	}
	if got := reached(); !slices.Equal(got, []string{"wb/glm-5.3"}) {
		t.Errorf("fallback reaches %v, want [wb/glm-5.3]", got)
	}
	list("wb", "glm-5.3", "glm-5.4")
	if got := reached(); !slices.Equal(got, []string{"wb/glm-5.4"}) {
		t.Errorf("with glm-5.4 listed, fallback reaches %v, want [wb/glm-5.4]", got)
	}
}

// A request for the model a "-latest" member reaches, its own accounts
// out, goes on to the group as it would for a member naming it
// (GroupsAfter), and the provider's list says the model is in the group.
func TestLatestMemberGroupsAfter(t *testing.T) {
	list := latestHome(t)
	list("wb", "glm-5.3", "glm-5.4")
	list("tc", "glm-5.3")
	if err := SaveGroup(Group{ID: "frontier", Name: "Frontier", Members: []string{"wb/glm-latest", "tc/glm-latest"}}); err != nil {
		t.Fatal(err)
	}
	if got := MemberGroups()["wb/glm-5.4"]; !slices.Contains(got, "group/frontier") {
		t.Errorf("MemberGroups[wb/glm-5.4] = %v, want group/frontier", got)
	}
	if got := MemberGroups()["wb/glm-5.3"]; slices.Contains(got, "group/frontier") {
		t.Errorf("MemberGroups[wb/glm-5.3] = %v: the member is glm-5.4 now", got)
	}
	if got := GroupsAfter("wb/glm-5.4"); !slices.Equal(got, []string{"group/frontier"}) {
		t.Errorf("GroupsAfter(wb/glm-5.4) = %v, want [group/frontier]", got)
	}
}
