package config

import (
	"os"
	"path/filepath"
	"strings"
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

// final#4: a schema file the reader refuses read as "not a schema I understand", which made
// the shim pass through (why=schema) and the hook install nothing. Like every config file,
// it reads as missing, that is 1.
func TestReadSchemaRefusedFileIsMissing(t *testing.T) {
	dir := t.TempDir()
	t.Setenv(EnvDir, dir)
	p := filepath.Join(dir, "schema")
	for _, c := range []struct {
		name string
		make func() error
	}{
		{"a directory", func() error { return os.Mkdir(p, 0o755) }},
		{"a FIFO", func() error { return syscall.Mkfifo(p, 0o644) }},
		{"over MaxFile", func() error { return os.WriteFile(p, []byte("2"+strings.Repeat(" ", MaxFile)), 0o644) }},
		{"a link to a device", func() error { return os.Symlink(os.DevNull, p) }},
	} {
		os.RemoveAll(p)
		if err := c.make(); err != nil {
			t.Fatalf("%s: %v", c.name, err)
		}
		done := make(chan [2]any, 1)
		go func() { n, ok := ReadSchema(); done <- [2]any{n, ok} }()
		select {
		case got := <-done:
			if got[0] != 1 || got[1] != true {
				t.Errorf("%s: ReadSchema() = %v, %v; want 1, true (missing)", c.name, got[0], got[1])
			}
		case <-time.After(2 * time.Second):
			t.Fatalf("%s: ReadSchema blocked", c.name)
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
