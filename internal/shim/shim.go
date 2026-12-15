// Package shim stands in for the Claude Code CLI inside the Desktop app and on a Desktop SSH
// host. docs/design.md, "The shim", is the contract.
//
// Desktop starts the CLI with --input-format stream-json and sends its system-prompt additions
// as control_request messages on stdin, which the CLI appends after the mod's prompt.compose has
// run, out of the mod's reach. So the shim sits where the CLI binary was (the real one renamed
// next to it) and always ends by exec'ing the real CLI: the CLI keeps the pid Desktop started,
// receives Desktop's signals itself and exits with its own status.
//
// To rewrite, the shim first starts a filter (its own binary again, SOUFFLEUR_FILTER=1) that
// reads Desktop's stdin and writes into a pipe, and hands the pipe's read end to the CLI as its
// stdin. The filter forwards stdin line by line; only initialize, claim_session and
// mcp_set_servers are parsed and rewritten (transform.go); every other line is forwarded byte for
// byte, and any failure falls back to forwarding the line unchanged.
//
// Everything else (not a stream-json session, arguments that cannot be read, no config directory, the off switch, a config
// schema newer than this build, a filter that cannot be started) execs the real CLI with stdin
// untouched. On every path the real CLI finds SOUFFLEUR_SHIM in its environment saying which one
// was taken.
package shim

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"sync"
	"syscall"
	"time"

	"github.com/swapxss/souffleur/internal/build"
	"github.com/swapxss/souffleur/internal/config"
	"github.com/swapxss/souffleur/internal/marker"
)

const gateVar = "CLAUDE_CODE_ENABLE_APPEND_SUBAGENT_PROMPT"

// FilterEnv set to "1" makes the binary the filter (docs/design.md, "Parts"). Only the filter's
// environment carries it: the shim removes it from its own, so the CLI and everything the CLI
// starts never see it.
const FilterEnv = "SOUFFLEUR_FILTER"

// filterRecordEnv hands the filter what the shim decided before it exec'd the CLI (the real
// path, the gate, the CLI's pid), as the JSON of a Record. Like FilterEnv it is never in the
// CLI's environment.
const filterRecordEnv = "SOUFFLEUR_FILTER_RECORD"

// Marker modes and reasons (docs/design.md, "The marker").
const (
	modeRewrite     = "rewrite"
	modePassthrough = "passthrough"

	whyOK          = "ok"
	whyOff         = "off"
	whyNoConfig    = "no-config"
	whySchema      = "schema"
	whyNotStream   = "not-stream"
	whyArgsEnv     = "args-env-unparsed"
	whySpawnFailed = "spawn-failed"
)

// FindReal decides whether self is the shim and where its real CLI is (docs/design.md, "Parts"):
// a binary named "souffleur" never is; any other is when a regular file <self>.real, or
// <its directory>/claude.real, exists and is not self. The first name covers both layouts,
// Desktop's bundled CLI (claude -> claude.real) and an SSH host's one file per version
// (2.1.345-abc -> 2.1.345-abc.real); the second is the name every earlier shim used, and lets the
// installer's preflight run claude.staged. A candidate that is the same file as self (a link back
// to the shim, or the shim itself running as claude.real) is skipped: exec'ing it would start the
// shim again, forever.
func FindReal(self string) (real string, ok bool) {
	if filepath.Base(self) == "souffleur" {
		return "", false
	}
	me, _ := os.Stat(self)
	for _, p := range []string{self + ".real", filepath.Join(filepath.Dir(self), "claude.real")} {
		fi, err := os.Stat(p)
		if err != nil || !fi.Mode().IsRegular() {
			continue
		}
		if me != nil && os.SameFile(me, fi) {
			continue
		}
		return p, true
	}
	return "", false
}

// shim is one shim process, or one filter process.
type shim struct {
	real     string      // the real CLI
	dir      string      // the config directory
	fileMode os.FileMode // for newly saved originals: 0666 minus umask, as the Swift original wrote them
	started  time.Time

	logMu sync.Mutex // serialises this process's appends; log/.lock serialises processes
	mu    sync.Mutex // guards rec, which the pump fills and the filter's end writes out
	rec   Record
}

func newShim(real string) *shim {
	dir := config.Dir()
	return &shim{
		real:    real,
		dir:     dir,
		started: time.Now(),
		rec:     Record{V: 1, Build: build.Version, Pid: os.Getpid(), Dir: dir, Real: real},
	}
}

// Run is the shim; it does not return. self is this binary, which the filter is started from;
// real comes from FindReal(self).
func Run(self, real string) {
	// An inherited role must not reach the CLI: a souffleur binary the CLI starts would become a
	// filter instead of doing its job.
	os.Unsetenv(FilterEnv)
	os.Unsetenv(filterRecordEnv)
	s := newShim(real)
	argv := os.Args
	args, fromEnv, err := cliArgs(argv)
	if fromEnv {
		s.rec.Args = "env"
	}
	switch {
	case err != nil:
		s.passthrough(argv, whyArgsEnv, err)
	case !wantsStreamJSON(args):
		s.passthrough(argv, whyNotStream, nil)
	case !isDir(s.dir):
		s.passthrough(argv, whyNoConfig, nil)
	case exists(s.path("off")):
		s.passthrough(argv, whyOff, nil)
	case !schemaSupported():
		s.passthrough(argv, whySchema, nil)
	}
	s.filterAndExec(self, argv)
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

// filterAndExec starts the filter on Desktop's stdin, puts the read end of the filter's pipe on fd 0
// and execs the real CLI. Any failure before the filter runs execs the CLI with stdin untouched.
func (s *shim) filterAndExec(self string, argv []string) {
	// On Linux the filter's Pdeathsig follows the thread that forked it, not the process: fork
	// and exec from one thread, or the filter is killed when Go retires the forking thread.
	runtime.LockOSThread()

	// Set on ourselves so that the CLI, exec'd on either path below, carries them.
	gateNote := s.setGate()
	s.setMarker(modeRewrite, whyOK)
	s.logLine(gateNote)

	pr, pw, err := os.Pipe()
	if err != nil {
		s.spawnFailed(argv, err)
	}
	pid, err := s.startFilter(self, pw)
	pw.Close() // the filter holds the write end; the CLI must see EOF when the filter goes
	if err != nil {
		pr.Close()
		s.spawnFailed(argv, err)
	}
	wd, _ := syscall.Getwd() // getcwd(3), like the Swift original; ignores $PWD
	s.logLine(fmt.Sprintf("start filter=%d cwd=%s", pid, wd))
	if err := dupStdin(int(pr.Fd())); err != nil {
		// The filter may already have read from Desktop's stdin, so nothing can be handed back;
		// two readers on one stdin would be worse than this session failing.
		syscall.Kill(pid, syscall.SIGKILL)
		s.logLine(fmt.Sprintf("dup stdin failed (%s)", errnoText(err)))
		s.passthrough(argv, whySpawnFailed, err)
	}
	pr.Close()
	s.execReal(argv)
}

// spawnFailed execs the real CLI with Desktop's stdin, as if there were no shim.
func (s *shim) spawnFailed(argv []string, err error) {
	s.logLine(fmt.Sprintf("spawn failed (%s), exec instead", errnoText(err)))
	s.passthrough(argv, whySpawnFailed, err)
}

// startFilter starts this binary as the filter: stdin is Desktop's, stdout the pipe, stderr
// /dev/null (a filter has nothing to say to Desktop), and the record so far rides along.
func (s *shim) startFilter(self string, pw *os.File) (int, error) {
	s.mu.Lock()
	seed, err := json.Marshal(&s.rec)
	s.mu.Unlock()
	if err != nil {
		return 0, err
	}
	null, _ := os.OpenFile(os.DevNull, os.O_WRONLY, 0) // nil leaves the filter's fd 2 closed
	if null != nil {
		defer null.Close()
	}
	env := append(os.Environ(), FilterEnv+"=1", filterRecordEnv+"="+string(seed))
	p, err := os.StartProcess(self, []string{self}, &os.ProcAttr{
		Env:   env,
		Files: []*os.File{os.Stdin, pw, null},
		Sys:   filterSysProcAttr(),
	})
	if err != nil {
		return 0, err
	}
	pid := p.Pid
	p.Release() // the CLI becomes its parent; nothing here waits for it
	return pid, nil
}

// setGate turns on the variable without which the CLI ignores appendSubagentSystemPrompt, but
// only when subagent-append.md has something to put there. The environment is fixed when the CLI
// starts, so a file added later applies from the next new CLI process on. A value Desktop chose
// is kept.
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
// session, so that the exec'd CLI carries it. Every path execs, so this pid is the CLI's.
func (s *shim) setMarker(mode, why string) {
	m := marker.Marker{
		V:      marker.Version,
		Build:  build.Version,
		Mode:   mode,
		Why:    why,
		Pid:    os.Getpid(),
		Schema: config.Schema,
		Dir:    config.DirHash(),
	}
	os.Setenv(marker.Env, m.String())
}

// argsEnvFlag, as the first argument, tells the CLI (2.1.343 and later) to read its arguments from
// argsEnvVar, which holds them as one JSON list of strings. Desktop can start the CLI that way, so
// that the arguments do not show in the process list.
const (
	argsEnvFlag = "--args-from-env"
	argsEnvVar  = "CLAUDE_CODE_ARGS_FROM_ENV"
)

// cliArgs is argv as the CLI will understand it: with argsEnvFlag first, the listed arguments
// take the flag's place and the rest of argv follows them. It only informs the shim's decision;
// the CLI gets argv and the variable exactly as they came. A value the CLI would refuse (2.1.345:
// anything but a list of strings, so null inside it too) is an error, and the CLI then says so
// itself.
func cliArgs(argv []string) (args []string, fromEnv bool, err error) {
	if len(argv) < 2 || argv[1] != argsEnvFlag {
		return argv, false, nil
	}
	var list []*string // pointers, because a plain string would take null for ""
	if err := json.Unmarshal([]byte(os.Getenv(argsEnvVar)), &list); err != nil {
		return nil, true, fmt.Errorf("%s: %w", argsEnvVar, err)
	}
	if list == nil {
		return nil, true, fmt.Errorf("%s: null, not a list", argsEnvVar)
	}
	args = append(args, argv[0])
	for i, a := range list {
		if a == nil {
			return nil, true, fmt.Errorf("%s: item %d is null, not a string", argsEnvVar, i)
		}
		args = append(args, *a)
	}
	return append(args, argv[2:]...), true, nil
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

func errnoText(err error) string {
	var errno syscall.Errno
	if errors.As(err, &errno) {
		return fmt.Sprint(int(errno))
	}
	return err.Error()
}
