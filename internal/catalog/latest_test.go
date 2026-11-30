package catalog

import (
	"slices"
	"testing"
)

// An id whose last word is "latest" is read as a vendor's -latest alias
// is: the family before it, at the version numbers it gives. Any other id,
// one with no family before "latest" and one naming a dated snapshot is
// none.
func TestLatestOf(t *testing.T) {
	for _, c := range []struct {
		id      string
		ok      bool
		name    string
		version []int
	}{
		{"glm-latest", true, "glm", nil},
		{"GLM-5-Latest", true, "glm", []int{5}},
		{"glm-5.3-latest", true, "glm", []int{5, 3}},
		{"claude-sonnet-latest", true, "claude-sonnet", nil},
		{"kimi-k3-pro-latest", true, "kimi-k-pro", []int{3}},
		{"qwen-max-latest", true, "qwen-max", nil},
		{"z-ai/glm-latest", true, "z-ai/glm", nil},
		{"glm-5.4", false, "", nil},
		{"latest", false, "", nil},
		{"5-latest", false, "", nil},
		{"glmlatest", false, "", nil},
		{"glm-latest-preview", false, "", nil},
		{"claude-3-5-sonnet-20241022-latest", false, "", nil},
	} {
		l, ok := LatestOf(c.id)
		if ok != c.ok || ok && (l.fam.Name != c.name || !slices.Equal(l.fam.Version, c.version)) {
			t.Errorf("LatestOf(%q) = %q %v %v, want %q %v %v", c.id, l.fam.Name, l.fam.Version, ok, c.name, c.version, c.ok)
		}
	}
}

// The alias names the newest of its family at its numbers, by version
// number rather than by the id's text (glm-5.10 over glm-5.9), another
// size or tier of the model never (glm-5.3-flash, gpt-6.1-terra), and a
// family whose name isn't one piece of the id is still found (qwen-max is
// qwen3.8-max's, gpt-o gpt-4o's).
func TestLatestNewest(t *testing.T) {
	for _, c := range []struct {
		alias string
		in    []Model
		want  string // "" for none
	}{
		{"glm-latest", familyModels("glm-5.3", "glm-5.3-flash", "glm-5.4", "glm-5-turbo"), "glm-5.4"},
		{"glm-latest", familyModels("glm-5.3", "glm-5.3-flash"), "glm-5.3"},
		{"GLM-latest", familyModels("GLM-5.3", "GLM-5.4", "GLM-5.3-Flash"), "GLM-5.4"},
		{"glm-latest", familyModels("glm-5.9", "glm-5.10"), "glm-5.10"},
		{"glm-5-latest", familyModels("glm-6", "glm-5.4", "glm-5.3"), "glm-5.4"},
		{"glm-5.3-latest", familyModels("glm-5.4", "glm-5.3"), "glm-5.3"},
		{"glm-6-latest", familyModels("glm-5.4", "glm-5.3"), ""},
		{"glm-latest", familyModels("qwen3.8-max", "kimi-k3.1-pro"), ""},
		{"claude-sonnet-latest", familyModels("claude-sonnet-4-5-20250929", "claude-sonnet-5-5", "claude-opus-5-6"), "claude-sonnet-5-5"},
		{"kimi-k3-pro-latest", familyModels("kimi-k3-pro", "kimi-k3.1-pro", "kimi-k4-pro"), "kimi-k3.1-pro"},
		{"gpt-sol-latest", familyModels("gpt-6-sol", "gpt-6.1-sol", "gpt-6.1-terra"), "gpt-6.1-sol"},
		{"deepseek-pro-latest", familyModels("deepseek-v4.1-flash", "deepseek-v4-pro"), "deepseek-v4-pro"},
		{"qwen-max-latest", familyModels("qwen3.6-max", "qwen3.8-max", "qwen3.8-plus"), "qwen3.8-max"},
		{"gpt-4o-latest", []Model{{ID: "gpt-4o-2024-11-20", Released: "2024-11-20"}, {ID: "gpt-4o", Released: "2024-05-13"}}, "gpt-4o"},
		// at one version, a release over its preview
		{"gemini-pro-latest", familyModels("gemini-3.1-pro-preview", "gemini-3.1-pro", "gemini-3-pro"), "gemini-3.1-pro"},
		// a router's ids, its vendor's name before them
		{"z-ai/glm-latest", familyModels("z-ai/glm-5.3", "z-ai/glm-5.4", "zhipu/glm-5.5"), "z-ai/glm-5.4"},
		{"glm-latest", nil, ""},
	} {
		l, ok := LatestOf(c.alias)
		if !ok {
			t.Fatalf("LatestOf(%q) is no alias", c.alias)
		}
		got := ""
		if i := l.Newest(c.in); i >= 0 {
			got = c.in[i].ID
		}
		if got != c.want {
			t.Errorf("%s of %v = %q, want %q", c.alias, ids(c.in), got, c.want)
		}
	}
}

// Of two the alias can't tell apart, the first listed.
func TestLatestNewestTie(t *testing.T) {
	l, _ := LatestOf("glm-latest")
	if i := l.Newest(familyModels("glm-5.4", "GLM-5.4")); i != 0 {
		t.Errorf("Newest = %d, want the first listed", i)
	}
}
