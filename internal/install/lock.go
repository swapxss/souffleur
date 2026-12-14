//go:build darwin || linux

package install

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/swapxss/souffleur--claude-code-prompt/internal/config"
)

func lockPath(key string) string { return config.Path("state", "locks", key+".lock") }

// lockTarget takes the per-target flock, waiting at most lockWait. The kernel drops a flock
// when its holder exits, so a crashed install never leaves the target locked; the file
// stays and only carries the holder's pid and start time for doctor.
func lockTarget(key string) (unlock func(), err error) {
	path := lockPath(key)
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return nil, err
	}
	f, err := os.OpenFile(path, os.O_RDWR|os.O_CREATE, 0o644)
	if err != nil {
		return nil, err
	}
	deadline := time.Now().Add(lockWait)
	for {
		err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB)
		if err == nil {
			break
		}
		if !errors.Is(err, syscall.EWOULDBLOCK) && !errors.Is(err, syscall.EINTR) {
			f.Close()
			return nil, fmt.Errorf("lock %s: %w", path, err)
		}
		if time.Now().After(deadline) {
			f.Close()
			return nil, ErrBusy
		}
		time.Sleep(25 * time.Millisecond)
	}
	// Best effort: the lock itself is what matters.
	if f.Truncate(0) == nil {
		f.WriteAt([]byte(fmt.Sprintf("%d %s\n", os.Getpid(), now())), 0)
	}
	return func() {
		syscall.Flock(int(f.Fd()), syscall.LOCK_UN)
		f.Close()
	}, nil
}

// lockHolder probes a lock without waiting. held is false when nobody holds it; otherwise
// pid and since come from what the holder wrote.
func lockHolder(path string) (held bool, pid int, since time.Time) {
	f, err := os.Open(path)
	if err != nil {
		return false, 0, time.Time{}
	}
	defer f.Close()
	if syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB) == nil {
		syscall.Flock(int(f.Fd()), syscall.LOCK_UN)
		return false, 0, time.Time{}
	}
	b := make([]byte, 128)
	n, _ := f.ReadAt(b, 0)
	fields := strings.Fields(string(b[:n]))
	if len(fields) == 2 {
		pid, _ = strconv.Atoi(fields[0])
		since, _ = time.Parse(time.RFC3339, fields[1])
	}
	return true, pid, since
}
