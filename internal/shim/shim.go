// Package shim stands in for the Claude Code CLI inside the Desktop app and on a Desktop SSH
// host. docs/design.md, "The shim", is the contract.
//
// Desktop starts the CLI with --input-format stream-json and sends its system-prompt additions
// as control_request messages on stdin, which the CLI appends after the mod's prompt.compose has
// run, out of the mod's reach. So the shim sits where the CLI binary was (the real one renamed
// next to it), starts the real CLI as a child with stdout and stderr passed straight through, and
// forwards stdin line by line. Only initialize, claim_session and mcp_set_servers are parsed and
// rewritten (transform.go); every other line is forwarded byte for byte, and any failure falls
// back to forwarding the line unchanged.
//
// Everything else (not a stream-json session, no config directory, the off switch, a config
// schema newer than this build) execs the real CLI directly. On every path the real CLI finds
// SOUFFLEUR_SHIM in its environment saying which one was taken.
package shim

import (
	"bufio"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sync"
	"syscall"
	"time"

	"github.com/swapxss/souffleur--claude-code-prompt/internal/build"
	"github.com/swapxss/souffleur--claude-code-prompt/internal/config"
	"github.com/swapxss/souffleur--claude-code-prompt/internal/marker"
)

const gateVar = "CLAUDE_CODE_ENABLE_APPEND_SUBAGENT_PROMPT"

// Marker modes and reasons (docs/design.md, "The marker").
const (
	modeRewrite     = "rewrite"
	modePassthrough = "passthrough"

	whyOK          = "ok"
	whyOff         = "off"
	whyNoConfig    = "no-config"
	whySchema      = "schema"
	whyNotStream   = "not-stream"
	whySpawnFailed = "spawn-failed"
)

// FindReal decides the personality (docs/design.md, "Parts"): self is the shim when a regular
// file <self>.real exists, or when its base name is not "souffleur" and <its directory>/claude.real
// exists. The first rule covers both layouts, Desktop's bundled CLI (claude -> claude.real) and an
// SSH host's one file per version (2.1.345-abc -> 2.1.345-abc.real); the second is the name every
// earlier shim used, and the name check keeps the manager a manager wherever it is unpacked.
func FindReal(self string) (real string, ok bool) {
	if isRegular(self + ".real") {
		return self + ".real", true
	}
	if filepath.Base(self) == "souffleur" {
		return "", false
	}
	if p := filepath.Join(filepath.Dir(self), "claude.real"); isRegular(p) {
		return p, true
	}
	return "", false
}

// shim is one shim process.
type shim struct {
	real     string      // the real CLI
	dir      string      // the config directory
	fileMode os.FileMode // for newly saved originals: 0666 minus umask, as the Swift original wrote them
	started  time.Time

	logMu sync.Mutex // the pump and the exit goroutine both log
	mu    sync.Mutex // guards rec, which the pump fills and the exit goroutine writes out
	rec   Record
}

func newShim(real string) *shim {
	return &shim{
		real:    real,
		dir:     config.Dir(),
		started: time.Now(),
		rec:     Record{V: 1, Build: build.Version, Pid: os.Getpid(), Real: real},
	}
}

// Run is the shim; it does not return. real comes from FindReal(self), which is all self is for.
func Run(self, real string) {
	s := newShim(real)
	argv := os.Args
	switch {
	case !wantsStreamJSON(argv):
		s.passthrough(argv, whyNotStream, nil)
	case !isDir(s.dir):
		s.passthrough(argv, whyNoConfig, nil)
	case exists(s.path("off")):
		s.passthrough(argv, whyOff, nil)
	case !schemaSupported():
		s.passthrough(argv, whySchema, nil)
	}
	s.spawn(argv)
}

// schemaSupported is false when the schema file holds a number this build does not know, or
// something that is not a number: a config written for a newer souffleur is better left alone.
func schemaSupported() bool {
	n, ok := config.ReadSchema()
	return ok && n <= config.Schema
}

// passthrough replaces this process with the real CLI, after telling it why through the marker
// and recording the decision in shim.jsonl.
func (s *shim) passthrough(argv []string, why string, cause error) {
	s.setMarker(modePassthrough, why)
	s.mu.Lock()
	s.rec.Mode, s.rec.Why = modePassthrough, why
	if cause != nil {
		s.rec.Error = cause.Error()
	}
	s.mu.Unlock()
	s.writeRecord()
	s.execReal(argv)
}

// spawn starts the real CLI as a child, pumps stdin into it and leaves with its status.
func (s *shim) spawn(argv []string) {
	s.fileMode = newFileMode()
	s.rec.Mode, s.rec.Why = modeRewrite, whyOK

	pr, pw, err := os.Pipe()
	if err != nil {
		s.passthrough(argv, whySpawnFailed, err)
	}
	// Set on ourselves so that the spawn-failed fallback execs with the same environment.
	gateNote := s.setGate()
	s.setMarker(modeRewrite, whyOK)

	child, err := os.StartProcess(s.real, realArgs(s.real, argv), &os.ProcAttr{
		Env:   os.Environ(),
		Files: []*os.File{pr, inherited(os.Stdout), inherited(os.Stderr)},
	})
	if err != nil {
		s.logLine(fmt.Sprintf("spawn failed (%s), exec instead", errnoText(err)))
		s.passthrough(argv, whySpawnFailed, err)
	}
	pr.Close()
	wd, _ := syscall.Getwd() // getcwd(3), like the Swift original; ignores $PWD
	s.logLine(fmt.Sprintf("start child=%d cwd=%s", child.Pid, wd))
	s.logLine(gateNote)
	s.rec.Child = child.Pid

	forwardSignals(child)

	// When the child goes, leave with its status.
	go func() {
		st, err := child.Wait()
		s.exitLike(st, err)
	}()

	s.pump(os.Stdin, pw)
	pw.Close()
	select {} // stdin is done; the goroutine above exits when the child does
}

// setGate turns on the variable without which the CLI ignores appendSubagentSystemPrompt, but
// only when subagent-append.md has something to put there. The environment is fixed at spawn, so
// a file added later applies from the next new CLI process on. A value Desktop chose is kept.
func (s *shim) setGate() string {
	if had, ok := os.LookupEnv(gateVar); ok {
		s.rec.Gate = "already-set"
		return fmt.Sprintf("env %s already set (=%s)", gateVar, had)
	}
	if _, ok, why := s.subagentAppend(); !ok {
		s.rec.Gate = "not-added"
		return fmt.Sprintf("env %s not added (%s)", gateVar, why)
	}
	os.Setenv(gateVar, "1")
	s.rec.Gate = "added"
	return fmt.Sprintf("env %s=1 added", gateVar)
}

// setMarker puts SOUFFLEUR_SHIM into our own environment, replacing one inherited from a parent
// session, so that both the child and an exec'd CLI carry it.
func (s *shim) setMarker(mode, why string) {
	m := marker.Marker{
		V:      marker.Version,
		Build:  build.Version,
		Mode:   mode,
		Why:    why,
		Pid:    os.Getpid(),
		Schema: config.Schema,
	}
	os.Setenv(marker.Env, m.String())
}

// pump forwards stdin to the child one line at a time. A last line without a newline is
// forwarded without one. If the child stops reading, writing stops but stdin is still read
// (and rewritten, so originals are still saved) to EOF.
func (s *shim) pump(in io.Reader, out io.Writer) {
	r := bufio.NewReaderSize(in, 1<<16)
	gone := false
	send := func(b []byte) {
		if !gone {
			if _, err := out.Write(b); err != nil {
				gone = true
			}
		}
	}
	for {
		line, err := r.ReadBytes('\n')
		if err != nil { // EOF or read error: line is the unterminated tail, if any
			if len(line) > 0 {
				if b := s.rewrite(line); b != nil {
					line = b
				}
				send(line)
			}
			return
		}
		if b := s.rewrite(line[:len(line)-1]); b != nil {
			send(append(b, '\n'))
		} else {
			send(line)
		}
	}
}

func wantsStreamJSON(argv []string) bool {
	for i, a := range argv { // argv[0] included, as the Swift original did
		if a == "--input-format=stream-json" {
			return true
		}
		if a == "--input-format" && i+1 < len(argv) && argv[i+1] == "stream-json" {
			return true
		}
	}
	return false
}

// realArgs is argv with argv[0] replaced by the real binary's path.
func realArgs(real string, argv []string) []string {
	args := []string{real}
	if len(argv) > 1 {
		args = append(args, argv[1:]...)
	}
	return args
}

// inherited passes one of our own stdio files to the child, or leaves the child's fd closed
// when ours is closed (posix_spawn in the Swift original just inherited whatever was there).
func inherited(f *os.File) *os.File {
	if _, err := f.Stat(); err != nil {
		return nil
	}
	return f
}

func errnoText(err error) string {
	var errno syscall.Errno
	if errors.As(err, &errno) {
		return fmt.Sprint(int(errno))
	}
	return err.Error()
}
