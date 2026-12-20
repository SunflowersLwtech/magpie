//go:build !windows

package gateway

import (
	"os"
	"strconv"
	"syscall"

	"golang.org/x/sys/unix"
)

// ownedByMe says the file belongs to the user magpie runs as.
func ownedByMe(fi os.FileInfo) bool {
	st, ok := fi.Sys().(*syscall.Stat_t)
	return ok && int(st.Uid) == os.Getuid()
}

// enterable says the user magpie runs as may enter the folder, as the
// Claude Code it starts there must: search (x) permission, which is what
// changing into a folder takes. Being able to stat it says nothing of it:
// root's 0700 /root stats as a folder for anyone. Reading its names (r)
// is not it either: a folder may be listed by those who can't enter it.
func enterable(dir string) bool { return unix.Access(dir, unix.X_OK) == nil }

// othersCanWrite says the group or anyone else may write in the folder.
func othersCanWrite(fi os.FileInfo) bool { return fi.Mode().Perm()&0o022 != 0 }

// claudeWorkName is the work folder's name in the temp folder, which on
// Linux every user shares.
func claudeWorkName() string { return "magpie-claude-work-" + strconv.Itoa(os.Getuid()) }
