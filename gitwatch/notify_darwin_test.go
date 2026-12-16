package gitwatch

import (
	"testing"

	"golang.org/x/sys/unix"
)

// A child process must not get the folder handles.
func TestKqueueWatchCloseOnExec(t *testing.T) {
	n, err := newNotifier()
	if err != nil {
		t.Fatal(err)
	}
	k := n.(*kqueue)
	defer unix.Close(k.fd)
	k.Watch([]string{t.TempDir(), t.TempDir()})
	defer k.Watch(nil)
	if len(k.fds) != 2 {
		t.Fatalf("watched %d folders, want 2", len(k.fds))
	}
	for d, fd := range k.fds {
		flags, err := unix.FcntlInt(uintptr(fd), unix.F_GETFD, 0)
		if err != nil {
			t.Fatal(err)
		}
		if flags&unix.FD_CLOEXEC == 0 {
			t.Errorf("%s: fd %d has no FD_CLOEXEC", d, fd)
		}
	}
}
