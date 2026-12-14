package install

import (
	"bufio"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestBusyLockGivesUp(t *testing.T) {
	home, _ := sandbox(t)
	tg := fakeDesktop(t, home, "9.9.9", "abcdef012345")
	before := snapshot(t, tg.Root)
	unlock, err := lockTarget(tg.Key)
	if err != nil {
		t.Fatal(err)
	}
	defer unlock()

	lockWait = 150 * time.Millisecond
	start := time.Now()
	_, err = Install(tg, fakeSelf(t, home), nil)
	if !errors.Is(err, ErrBusy) {
		t.Fatalf("Install = %v, want ErrBusy", err)
	}
	if waited := time.Since(start); waited < lockWait {
		t.Errorf("gave up after %s, before the %s wait", waited, lockWait)
	}
	if err := Uninstall(tg, nil); !errors.Is(err, ErrBusy) {
		t.Errorf("Uninstall = %v, want ErrBusy", err)
	}
	sameTree(t, "while busy", before, snapshot(t, tg.Root))

	held, pid, since := lockHolder(lockPath(tg.Key))
	if !held || pid == 0 || since.IsZero() {
		t.Errorf("lockHolder = %v, %d, %v", held, pid, since)
	}
	unlock()
	if held, _, _ := lockHolder(lockPath(tg.Key)); held {
		t.Error("lock still held after unlock")
	}
}

func TestLockWaitsForTheHolder(t *testing.T) {
	sandbox(t)
	unlock, err := lockTarget("k")
	if err != nil {
		t.Fatal(err)
	}
	time.AfterFunc(100*time.Millisecond, unlock)
	start := time.Now()
	unlock2, err := lockTarget("k")
	if err != nil {
		t.Fatalf("second lock: %v", err)
	}
	unlock2()
	if time.Since(start) < 100*time.Millisecond {
		t.Error("second lock did not wait")
	}
}

func TestConcurrentInstallsOfOneTarget(t *testing.T) {
	home, tools := sandbox(t)
	tg := fakeDesktop(t, home, "9.9.9", "abcdef012345")
	self := fakeSelf(t, home)
	pristine := snapshot(t, tg.Root)
	tools.delay = 20 * time.Millisecond // keep the first install inside its lock for a while

	const n = 4
	actions := make([]string, n)
	errs := make([]error, n)
	var wg sync.WaitGroup
	for i := range n {
		wg.Add(1)
		go func() {
			defer wg.Done()
			actions[i], errs[i] = Install(tg, self, nil)
		}()
	}
	wg.Wait()
	for i, err := range errs {
		if err != nil {
			t.Fatalf("install %d: %v", i, err)
		}
	}
	slices.Sort(actions)
	if want := []string{actionInstalled, actionNone, actionNone, actionNone}; !slices.Equal(actions, want) {
		t.Fatalf("actions %v, want exactly one install: %v", actions, want)
	}
	if lines := logLines(t); len(lines) != 1 || lines[0].Action != actionInstalled {
		t.Errorf("installs.jsonl %+v", lines)
	}
	if rec, ok, _ := tg.Installed(); !ok || rec.Layout != LayoutResign {
		t.Fatalf("record %+v", rec)
	}
	if err := Uninstall(tg, nil); err != nil {
		t.Fatal(err)
	}
	sameTree(t, "after uninstall", pristine, snapshot(t, tg.Root))
}

// TestLockHelperProcess is not a test: TestLockAcrossProcesses starts the test binary
// with it to hold a lock from another process.
func TestLockHelperProcess(t *testing.T) {
	key := os.Getenv("SOUFFLEUR_TEST_HOLD_LOCK")
	if key == "" {
		t.Skip("helper for TestLockAcrossProcesses")
	}
	if _, err := lockTarget(key); err != nil {
		fmt.Println("error:", err)
		os.Exit(1)
	}
	fmt.Println("locked")
	io.Copy(io.Discard, os.Stdin) // hold the lock until killed
	os.Exit(0)
}

// Two Desktop sessions starting at once run two hook processes. A process that dies
// holding the lock (the hook's time limit kills it) must not leave the target locked.
func TestLockAcrossProcesses(t *testing.T) {
	sandbox(t)
	cmd := exec.Command(os.Args[0], "-test.run=^TestLockHelperProcess$")
	cmd.Env = append(os.Environ(), "SOUFFLEUR_TEST_HOLD_LOCK=k")
	stdin, err := cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	defer stdin.Close()
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	line, err := bufio.NewReader(stdout).ReadString('\n')
	if err != nil || strings.TrimSpace(line) != "locked" {
		cmd.Process.Kill()
		t.Fatalf("helper said %q, %v", line, err)
	}

	lockWait = 100 * time.Millisecond
	if _, err := lockTarget("k"); !errors.Is(err, ErrBusy) {
		t.Errorf("lock held by another process: %v, want ErrBusy", err)
	}
	if held, pid, _ := lockHolder(lockPath("k")); !held || pid != cmd.Process.Pid {
		t.Errorf("lockHolder = %v, pid %d, want the helper's %d", held, pid, cmd.Process.Pid)
	}

	cmd.Process.Kill()
	cmd.Wait()
	unlock, err := lockTarget("k")
	if err != nil {
		t.Fatalf("lock after its holder was killed: %v", err)
	}
	unlock()
}

func TestLockFailureIsAStepError(t *testing.T) {
	home, _ := sandbox(t)
	tg := fakeDesktop(t, home, "9.9.9", "abcdef012345")
	// A config directory that is a file cannot hold state/locks.
	blocker := filepath.Join(home, "not-a-dir")
	write(t, blocker, "x", 0o644)
	t.Setenv("SOUFFLEUR_DIR", blocker)
	_, err := Install(tg, fakeSelf(t, home), nil)
	if err == nil || errors.Is(err, ErrBusy) || stepOf(t, err) != "lock" {
		t.Fatalf("Install = %v, want a lock step error", err)
	}
}
