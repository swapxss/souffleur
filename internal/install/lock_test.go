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
	unlock, err := lockTarget(tg)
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
	// Only the holder's lock file is new.
	busy := snapshot(t, tg.Root)
	delete(busy, ".souffleur.lock")
	sameTree(t, "while busy", before, busy)

	held, _, pid, since := lockHolder(lockPath(tg))
	if !held || pid == 0 || since.IsZero() {
		t.Errorf("lockHolder = %v, %d, %v", held, pid, since)
	}
	if lockPath(tg) != filepath.Join(tg.Root, ".souffleur.lock") {
		t.Errorf("lock path %s, want <root>/.souffleur.lock", lockPath(tg))
	}
	unlock()
	if held, exists, _, _ := lockHolder(lockPath(tg)); held || exists {
		t.Errorf("after unlock: held %v, file there %v; want neither", held, exists)
	}
	sameTree(t, "after unlock", before, snapshot(t, tg.Root))
}

func TestLockWaitsForTheHolder(t *testing.T) {
	home, _ := sandbox(t)
	path := filepath.Join(home, "k.lock")
	unlock, err := lockFile(path)
	if err != nil {
		t.Fatal(err)
	}
	time.AfterFunc(100*time.Millisecond, unlock)
	start := time.Now()
	unlock2, err := lockFile(path)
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
	path := os.Getenv("SOUFFLEUR_TEST_HOLD_LOCK")
	if path == "" {
		t.Skip("helper for TestLockAcrossProcesses")
	}
	if _, err := lockFile(path); err != nil {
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
	home, _ := sandbox(t)
	path := filepath.Join(home, "k.lock")
	cmd := exec.Command(os.Args[0], "-test.run=^TestLockHelperProcess$")
	cmd.Env = append(os.Environ(), "SOUFFLEUR_TEST_HOLD_LOCK="+path)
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
	if _, err := lockFile(path); !errors.Is(err, ErrBusy) {
		t.Errorf("lock held by another process: %v, want ErrBusy", err)
	}
	if held, _, pid, _ := lockHolder(path); !held || pid != cmd.Process.Pid {
		t.Errorf("lockHolder = %v, pid %d, want the helper's %d", held, pid, cmd.Process.Pid)
	}

	cmd.Process.Kill()
	cmd.Wait()
	// The killed holder never removed its file; the next holder takes it over and removes it.
	if held, exists, _, _ := lockHolder(path); held || !exists {
		t.Errorf("after the kill: held %v, file there %v; want a file nobody holds", held, exists)
	}
	unlock, err := lockFile(path)
	if err != nil {
		t.Fatalf("lock after its holder was killed: %v", err)
	}
	unlock()
	if exists(path) {
		t.Error("the lock file survived its holder's unlock")
	}
}

func TestLockFailureIsAStepError(t *testing.T) {
	home, _ := sandbox(t)
	tg := fakeDesktop(t, home, "9.9.9", "abcdef012345")
	// The lock lives in the version directory; one Desktop has removed cannot hold it, and
	// taking the lock must not create it again.
	if err := os.RemoveAll(filepath.Dir(tg.Root)); err != nil {
		t.Fatal(err)
	}
	_, err := Install(tg, fakeSelf(t, home), nil)
	if err == nil || errors.Is(err, ErrBusy) || stepOf(t, err) != "lock" || !strings.Contains(err.Error(), "is gone") {
		t.Fatalf("Install = %v, want a lock step error saying the directory is gone", err)
	}
	if exists(tg.Root) {
		t.Error("taking the lock recreated the version directory")
	}
}
