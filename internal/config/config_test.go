package config

import (
	"os"
	"path/filepath"
	"syscall"
	"testing"
	"time"
)

func TestDir(t *testing.T) {
	t.Setenv("HOME", "/h")
	for _, c := range []struct{ env, want string }{
		{"", "/h/.claude/souffleur"},
		{"/x/y/", "/x/y"},
		{"~/s", "/h/s"},
		{"rel/dir", "/h/.claude/souffleur"},
		{"~", "/h/.claude/souffleur"},
		{"./x", "/h/.claude/souffleur"},
	} {
		t.Setenv(EnvDir, c.env)
		if got := Dir(); got != c.want {
			t.Errorf("SOUFFLEUR_DIR=%q: Dir() = %q, want %q", c.env, got, c.want)
		}
	}
}

func TestReadSchema(t *testing.T) {
	dir := t.TempDir()
	t.Setenv(EnvDir, dir)
	write := func(s string) { os.WriteFile(filepath.Join(dir, "schema"), []byte(s), 0o644) }
	if n, ok := ReadSchema(); n != 1 || !ok {
		t.Fatalf("missing: %d %v", n, ok)
	}
	for _, c := range []struct {
		text string
		n    int
		ok   bool
	}{{"", 1, true}, {" \n", 1, true}, {"2\n", 2, true}, {"\ufeff1\n", 1, true}, {"one", 0, false}} {
		write(c.text)
		if n, ok := ReadSchema(); ok != c.ok || (ok && n != c.n) {
			t.Errorf("%q: %d %v, want %d %v", c.text, n, ok, c.n, c.ok)
		}
	}
}

// A FIFO with no writer must read as missing at once instead of blocking the session.
func TestReadFileDoesNotBlockOnFIFO(t *testing.T) {
	p := filepath.Join(t.TempDir(), "append.md")
	if err := syscall.Mkfifo(p, 0o644); err != nil {
		t.Skip(err)
	}
	done := make(chan bool, 1)
	go func() { _, ok := ReadFile(p); done <- ok }()
	select {
	case ok := <-done:
		if ok {
			t.Fatal("a FIFO read as a file")
		}
	case <-time.After(2 * time.Second):
		t.Fatal("ReadFile blocked on a FIFO")
	}
}

func TestReadFileLimits(t *testing.T) {
	dir := t.TempDir()
	if _, ok := ReadFile(dir); ok {
		t.Error("a directory read as a file")
	}
	big := filepath.Join(dir, "big")
	os.WriteFile(big, make([]byte, MaxFile+1), 0o644)
	if _, ok := ReadFile(big); ok {
		t.Error("a file over MaxFile was read")
	}
	b := filepath.Join(dir, "bom")
	os.WriteFile(b, []byte("\ufeffhi"), 0o644)
	if got, ok := ReadFile(b); !ok || string(got) != "hi" {
		t.Errorf("BOM file: %q %v", got, ok)
	}
}
