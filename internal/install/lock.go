//go:build darwin || linux

package install

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"
)

// lockPath is <root>/.souffleur.lock beside .souffleur.json (F.souffleur.lock on an SSH
// host). It lives with the version directory rather than in the config directory, so two
// processes that use different config directories still take the same lock.
func lockPath(t Target) string {
	if t.Kind == KindSSH {
		return t.Exe + lockSuffix
	}
	return filepath.Join(t.Root, lockName)
}

// lockTarget takes the target's flock, waiting at most lockWait or what is left of
// Deadline. The kernel drops a flock when its holder exits, so a crashed install never
// leaves the target locked.
func lockTarget(t Target) (unlock func(), err error) { return lockFile(lockPath(t)) }

func lockFile(path string) (unlock func(), err error) {
	deadline := time.Now().Add(timeLeft(lockWait))
	for {
		// Never MkdirAll here: the directory is Desktop's, and a missing one means Desktop
		// removed this version.
		f, err := os.OpenFile(path, os.O_RDWR|os.O_CREATE, 0o644)
		if errors.Is(err, fs.ErrNotExist) {
			return nil, fmt.Errorf("%s is gone (Desktop may have removed this version)", filepath.Dir(path))
		}
		if err != nil {
			return nil, err
		}
		if err := flockUntil(f, deadline); err != nil {
			f.Close()
			return nil, err
		}
		// The holder before us removes the file as it unlocks, so the file we locked may no
		// longer be the one at path, and a third process may hold a lock on a new file there.
		// Only a lock on the file still at path counts; otherwise start over.
		if sameFileAt(f, path) {
			// Best effort: the lock itself is what matters.
			if f.Truncate(0) == nil {
				f.WriteAt([]byte(fmt.Sprintf("%d %s\n", os.Getpid(), now())), 0)
			}
			return func() {
				// Removing the file before unlocking leaves the version directory as Desktop
				// made it; a waiter that then locks the removed file sees that and retries.
				os.Remove(path)
				syscall.Flock(int(f.Fd()), syscall.LOCK_UN)
				f.Close()
			}, nil
		}
		f.Close()
		if time.Now().After(deadline) {
			return nil, ErrBusy
		}
	}
}

// flockUntil polls for an exclusive flock on f until deadline.
func flockUntil(f *os.File, deadline time.Time) error {
	for {
		err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB)
		if err == nil {
			return nil
		}
		if !errors.Is(err, syscall.EWOULDBLOCK) && !errors.Is(err, syscall.EINTR) {
			return fmt.Errorf("lock %s: %w", f.Name(), err)
		}
		if time.Now().After(deadline) {
			return ErrBusy
		}
		time.Sleep(25 * time.Millisecond)
	}
}

func sameFileAt(f *os.File, path string) bool {
	held, err := f.Stat()
	if err != nil {
		return false
	}
	cur, err := os.Lstat(path)
	return err == nil && os.SameFile(held, cur)
}

// lockHolder probes a lock without waiting. held is false when nobody holds it; otherwise
// pid and since come from what the holder wrote. exists says whether the file is there at
// all: a file nobody holds was left by a holder that was killed.
func lockHolder(path string) (held, exists bool, pid int, since time.Time) {
	f, err := os.Open(path)
	if err != nil {
		return false, false, 0, time.Time{}
	}
	defer f.Close()
	if syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB) == nil {
		syscall.Flock(int(f.Fd()), syscall.LOCK_UN)
		return false, true, 0, time.Time{}
	}
	b := make([]byte, 128)
	n, _ := f.ReadAt(b, 0)
	fields := strings.Fields(string(b[:n]))
	if len(fields) == 2 {
		pid, _ = strconv.Atoi(fields[0])
		since, _ = time.Parse(time.RFC3339, fields[1])
	}
	return true, true, pid, since
}
