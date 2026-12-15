package shim

import (
	"bufio"
	"encoding/json"
	"io"
	"os"
	"os/signal"
	"syscall"
	"time"
)

// Why the filter stopped, in its last log line and its record.
const (
	endStdin  = "stdin closed" // Desktop closed stdin; the CLI sees EOF once the filter is gone
	endPipe   = "pipe broken"  // the CLI closed its stdin or is gone
	endParent = "parent gone"  // the CLI exited while Desktop's stdin was still open
)

// parentPoll is how often the filter checks that the CLI it feeds is still its parent. On macOS
// this check is all that ends a filter whose CLI died while Desktop's stdin stays open.
const parentPoll = 250 * time.Millisecond

// Filter is the filter role (SOUFFLEUR_FILTER=1, docs/design.md "The shim"): it copies stdin to
// stdout through rewrite, writes its record, and exits. It does not return.
func Filter() {
	// The CLI decides what a signal means; the filter lives exactly as long as stdin flows and the
	// CLI is there. A terminal's Ctrl-C or a signal to the whole process group must not cut the
	// CLI's stdin off under it. SIGPIPE ignored turns a write to a gone CLI into an error.
	signal.Ignore(syscall.SIGPIPE, syscall.SIGINT, syscall.SIGTERM, syscall.SIGHUP, syscall.SIGQUIT)

	s := newShim("")
	s.fileMode = newFileMode()
	s.rec.Pid = os.Getppid() // the CLI, unless the seed says which pid the shim exec'd as
	if seed := os.Getenv(filterRecordEnv); seed != "" {
		json.Unmarshal([]byte(seed), &s.rec) // the real path, the gate and the CLI's pid
	}
	s.real = s.rec.Real
	s.rec.Dir, s.rec.Filter = s.dir, os.Getpid()
	s.rec.Mode, s.rec.Why = modeRewrite, whyOK
	parent := s.rec.Pid

	end := make(chan string, 3)
	notifyParentDeath(parent, end)
	go func() { end <- s.pump(os.Stdin, os.Stdout) }()
	go watchParent(parent, end)
	s.finish(<-end)
	// The pipe closes only now, so the CLI's EOF comes after the record is written: whoever
	// reads shim.jsonl once the CLI has exited finds it there.
	os.Exit(0)
}

// watchParent sends endParent once this process's parent is no longer pid: the CLI exited and
// the filter was handed to init. It checks at once, since the shim may have failed to exec and
// exited before the filter got going.
func watchParent(pid int, end chan<- string) {
	for os.Getppid() == pid {
		time.Sleep(parentPoll)
	}
	end <- endParent
}

// pump forwards in to out one line at a time, through rewrite, and says why it stopped. A last
// line without a newline is forwarded without one. A failed write ends it: nobody reads the pipe.
func (s *shim) pump(in io.Reader, out io.Writer) string {
	r := bufio.NewReaderSize(in, 1<<16)
	for {
		line, err := r.ReadBytes('\n')
		if err != nil { // EOF or read error: line is the unterminated tail, if any
			if len(line) > 0 {
				if b := s.rewrite(line); b != nil {
					line = b
				}
				if _, err := out.Write(line); err != nil {
					return endPipe
				}
			}
			return endStdin
		}
		if b := s.rewrite(line[:len(line)-1]); b != nil {
			line = append(b, '\n')
		}
		if _, err := out.Write(line); err != nil {
			return endPipe
		}
	}
}

// finish logs why the filter stopped and writes its record.
func (s *shim) finish(why string) {
	s.logLine("end: " + why)
	s.mu.Lock()
	s.rec.End = why
	s.mu.Unlock()
	s.writeRecord()
}
