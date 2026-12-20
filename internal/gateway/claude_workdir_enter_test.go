//go:build !windows

package gateway

import (
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"

	"github.com/yetone/magpie/internal/provider"
	"github.com/yetone/magpie/internal/testenv"
)

// cannotEnter says this test's user can't change into dir, as a shell
// finds by trying to: not by the check under test (enterable).
func cannotEnter(dir string) bool {
	return exec.Command("/bin/sh", "-c", `cd "$1"`, "sh", dir).Run() != nil
}

// othersShutFolder is a folder here of another user's that this test's
// user can't enter, as root's 0700 /root is to anyone else; "" when there
// is none.
func othersShutFolder() string {
	for _, dir := range []string{"/root", "/var/root"} {
		fi, err := os.Stat(dir)
		if err != nil || !fi.IsDir() {
			continue
		}
		if st, ok := fi.Sys().(*syscall.Stat_t); ok && int(st.Uid) != os.Getuid() && cannotEnter(dir) {
			return dir
		}
	}
	return ""
}

// A folder the caller names that is one here, but one the user magpie runs
// as can't enter, leaves the runs in magpie's own folder, told after the
// caller's instructions that they describe where the tools run: Claude
// Code can't start in it. A caller running as root in /root, of a gateway
// whose container has a /root of root's (0700) and runs magpie as another
// user (65532), had all 141 tries of its 14 requests fail, on every
// account, "fork/exec <claude>: permission denied", answered 502: the
// folder stats as one for anyone.
func TestClaudeCallersWorkDirItCannotEnterIsNotUsed(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root enters every folder")
	}
	for _, c := range []struct {
		name   string
		folder func(t *testing.T) string
	}{
		{"another user's 0700 folder", func(t *testing.T) string {
			dir := othersShutFolder()
			if dir == "" {
				t.Skip("no folder here of another user's that this one can't enter")
			}
			return dir
		}},
		{"a folder of ours it may list but not enter", func(t *testing.T) string {
			dir := filepath.Join(t.TempDir(), "shut")
			if err := os.Mkdir(dir, 0o700); err != nil {
				t.Fatal(err)
			}
			if err := os.Chmod(dir, 0o600); err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = os.Chmod(dir, 0o700) })
			if !cannotEnter(dir) {
				t.Fatalf("%s (0600) can be entered", dir)
			}
			return dir
		}},
		{"a folder of ours others may enter but it may not", func(t *testing.T) string {
			dir := filepath.Join(t.TempDir(), "others")
			if err := os.Mkdir(dir, 0o700); err != nil {
				t.Fatal(err)
			}
			if err := os.Chmod(dir, 0o011); err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = os.Chmod(dir, 0o700) })
			if !cannotEnter(dir) {
				t.Fatalf("%s (0011) can be entered", dir)
			}
			return dir
		}},
	} {
		t.Run(c.name, func(t *testing.T) {
			shut := c.folder(t)
			said := "# Environment\n - Primary working directory: " + shut + "\n - Is a git repository: false\n"
			dirs, work, _, _, told := claudeWorkDirsTold(t, nil, func(string) string { return said })
			if len(dirs) != 2 || dirs[0] != work || dirs[1] != work {
				t.Fatalf("working directories %q, want magpie's own %s: the caller's %s can't be entered", dirs, work, shut)
			}
			if got := strings.Count(told, "every tool runs in"); got != 2 {
				t.Fatalf("told the caller's instructions describe where the tools run in %d of 2 runs, want 2: %s", got, told)
			}
		})
	}
}

// A folder the caller names that anyone may enter, as the temp folder
// (1777) is, is still worked in, and the run told nothing more; one that
// isn't here still isn't, and the run is told its environment is the
// caller's.
func TestClaudeCallersWorkDirAnyoneEntersIsStillUsed(t *testing.T) {
	for _, c := range []struct {
		dir  string
		used bool
	}{
		{"/tmp", true},
		{"/no/such/folder/here", false},
	} {
		t.Run(c.dir, func(t *testing.T) {
			if c.used {
				fi, err := os.Stat(c.dir)
				if err != nil || fi.Mode()&os.ModeSticky == 0 || fi.Mode().Perm() != 0o777 {
					t.Skipf("%s is not a folder anyone may enter here (%v)", c.dir, err)
				}
			}
			said := "# Environment\n - Primary working directory: " + c.dir + "\n - Is a git repository: false\n"
			dirs, work, _, _, told := claudeWorkDirsTold(t, nil, func(string) string { return said })
			want := work
			if c.used {
				want = evalSymlinks(c.dir)
			}
			if len(dirs) != 2 || dirs[0] != want || dirs[1] != want {
				t.Fatalf("working directories %q, want %s", dirs, want)
			}
			if got, wantTold := strings.Count(told, "every tool runs in"), 2*btoi(!c.used); got != wantTold {
				t.Fatalf("told the environment is elsewhere in %d of 2 runs, want %d: %s", got, wantTold, told)
			}
		})
	}
}

// claudeStartIn answers one Claude subscription request through script,
// standing in for Claude Code, with a temp folder of the test's own whose
// work folder prepare may set up first. It gives the status, the error
// message and the reply's body, the work folder, and whether script ran.
func claudeStartIn(t *testing.T, prepare func(work string), script func(ran string) string) (code int, msg, body, work string, ran bool) {
	t.Helper()
	home := t.TempDir()
	testenv.SetHome(t, home)
	t.Setenv("XDG_CACHE_HOME", filepath.Join(home, ".cache"))
	t.Setenv("TMPDIR", t.TempDir())
	work = filepath.Join(os.TempDir(), claudeWorkName())
	if prepare != nil {
		prepare(work)
	}
	dir := t.TempDir()
	mark := filepath.Join(dir, "ran")
	testenv.Program(t, filepath.Join(dir, "claude"), script(mark))
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))

	s := New()
	p := provider.Provider{ID: "claude", Account: &provider.Account{Agent: "claude", User: "u"}}
	req := `{"model":"claude-sonnet-5","max_tokens":100,"system":"rules","messages":[{"role":"user","content":"one"}]}`
	rec := httptest.NewRecorder()
	var u Usage
	code, msg = s.serveClaudeSubscription(rec, httptest.NewRequest("POST", "/v1/messages", strings.NewReader(req)), provider.Anthropic, p, "claude-sonnet-5", []byte(req), &u)
	_, err := os.Stat(mark)
	return code, msg, rec.Body.String(), work, err == nil
}

// A run that can't start in its folder is said as the folder, a 400: not
// Go's "fork/exec <claude>: permission denied", which names the program
// and read as Claude Code's binary not being executable, nor a 502, which
// Claude Code tells as the server's trouble, usually temporary, and which
// is passed on to every account, each failing the same. Here it is
// magpie's own folder, which its owner took search permission from: it is
// checked for others writing to it, not for being entered.
func TestClaudeWorkDirItCannotEnterIsSaid(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root enters every folder")
	}
	var shut string
	code, msg, body, work, ran := claudeStartIn(t, func(work string) {
		shut = work
		if err := os.MkdirAll(work, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.Chmod(work, 0o600); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = os.Chmod(work, 0o700) })
	}, func(ran string) string {
		return "#!/bin/sh\ntouch " + ran + "\n"
	})
	if !cannotEnter(shut) {
		t.Fatalf("%s (0600) can be entered", shut)
	}
	want := "working directory not accessible: " + work
	if code != 400 || msg != want {
		t.Fatalf("answered %d %q, want 400 %q", code, msg, want)
	}
	if !strings.Contains(body, "Claude Code: "+want) || strings.Contains(body, "fork/exec") {
		t.Fatalf("the reply says: %s", body)
	}
	if retryable(code, []byte(body)) {
		t.Fatalf("passed on to the next account: %s", body)
	}
	if ran {
		t.Fatal("Claude Code ran")
	}
}

// A run that fails to start in a folder it can enter is not said as the
// folder: what failed is said as it was (here, a Claude Code whose
// interpreter isn't there).
func TestClaudeStartFailingElseIsNotSaidAsTheFolder(t *testing.T) {
	code, msg, body, work, ran := claudeStartIn(t, nil, func(string) string {
		return "#!/no/such/interpreter\n"
	})
	if code == 200 || strings.Contains(msg, "working directory") || strings.Contains(body, "working directory") {
		t.Fatalf("answered %d %q: %s", code, msg, body)
	}
	if !strings.Contains(msg, "fork/exec") {
		t.Fatalf("answered %d %q, want the start's own error", code, msg)
	}
	if cannotEnter(work) {
		t.Fatalf("magpie's folder %s can't be entered", work)
	}
	if ran {
		t.Fatal("Claude Code ran")
	}
}

// A start refused "permission denied" for the program itself (its
// interpreter not executable), in a folder it can enter, is not said as
// the folder.
func TestClaudeProgramDeniedIsNotSaidAsTheFolder(t *testing.T) {
	code, msg, body, _, ran := claudeStartIn(t, nil, func(ran string) string {
		interp := filepath.Join(filepath.Dir(ran), "notexec")
		if err := os.WriteFile(interp, []byte("x"), 0o644); err != nil {
			t.Fatal(err)
		}
		return "#!" + interp + "\n"
	})
	if strings.Contains(msg, "working directory") || strings.Contains(body, "working directory") {
		t.Fatalf("answered %d %q: %s", code, msg, body)
	}
	if !strings.Contains(msg, "permission denied") {
		t.Fatalf("answered %d %q, want the start's own permission denied", code, msg)
	}
	if ran {
		t.Fatal("Claude Code ran")
	}
}
