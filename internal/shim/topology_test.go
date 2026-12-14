package shim

// Tests for the topology in docs/design.md, "The shim": the shim execs the real CLI, which keeps
// the pid Desktop started, and a filter process rewrites the CLI's stdin; plus the rules the filter
// lives by (off and schema read for every control request, config reads that never block, logs
// rotated under one lock across processes).

import (
	"bytes"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/swapxss/souffleur/internal/config"
)

// openStdin gives cmd a stdin whose write end stays open until the test closes it or ends.
// exec.Cmd's StdinPipe would close it as soon as Wait sees the CLI exit, and then the filter
// would end on EOF instead of noticing that its CLI is gone, as it must when Desktop keeps
// stdin open.
func (r *rig) openStdin(cmd *exec.Cmd) *os.File {
	r.t.Helper()
	pr, pw, err := os.Pipe()
	must(r.t, err)
	cmd.Stdin = pr
	r.t.Cleanup(func() { pw.Close() })
	return pw
}

// startHeld starts the shim in rewrite mode with stdin held open, and returns it with the CLI's
// pid and the filter's. Whatever the test leaves running is killed when it ends.
func (r *rig) startHeld(mode string) (cmd *exec.Cmd, stdin *os.File, start time.Time, cli, filter int) {
	r.t.Helper()
	cmd = r.command(r.bin, stream, "FAKE_MODE="+mode)
	stdin = r.openStdin(cmd)
	start = time.Now()
	must(r.t, cmd.Start())
	cmd.Stdin.(*os.File).Close() // the filter holds the read end now
	cli, _ = r.waitPids()
	filter = r.filterPid()
	r.t.Cleanup(func() {
		for _, pid := range []int{cli, filter} {
			if alive(pid) {
				syscall.Kill(pid, syscall.SIGKILL)
			}
		}
	})
	return cmd, stdin, start, cli, filter
}

// Desktop's pid is the CLI's: the shim execs it, so the marker's pid, the record's pid and the
// pid Desktop holds are one, and the filter is the CLI's child.
func TestCLIKeepsTheShimsPid(t *testing.T) {
	r := newRig(t, "claude").mkconf()
	cmd := r.command(r.bin, stream)
	res := r.runCmd(cmd, lines(initLine, userLine), false)
	pid, _ := r.pids()
	check(t, "pid: the CLI runs as the process Desktop started", res.code == 0 && pid == cmd.Process.Pid, pid, " ", cmd.Process.Pid)
	rec := r.oneRecord()
	check(t, "pid: the record names the CLI's pid", rec.Pid == pid, rec.Pid)
	check(t, "pid: the filter is another process", rec.Filter > 0 && rec.Filter != pid, rec.Filter)
}

// Desktop's SDK escalates to SIGKILL when the CLI outlives SIGTERM. SIGKILL cannot be forwarded,
// so it must land on the CLI itself, and the filter must not stay behind.
func TestSigkillLeavesNoProcess(t *testing.T) {
	r := newRig(t, "claude").mkconf()
	cmd, stdin, start, cli, filter := r.startHeld("hold")
	stdin.Write(lines(userLine))
	check(t, "SIGKILL: the CLI holds the pid Desktop started", cli == cmd.Process.Pid, cli, " ", cmd.Process.Pid)
	check(t, "SIGKILL: the filter is running", alive(filter), filter)
	cmd.Process.Kill()
	res := r.wait(cmd, start, 5*time.Second)
	check(t, "SIGKILL: the CLI died of it", res.signal == syscall.SIGKILL, res)
	check(t, "SIGKILL: the CLI is gone within 2 seconds", waitGone(cli, 2*time.Second), cli)
	check(t, "SIGKILL: the filter is gone within 2 seconds", waitGone(filter, 2*time.Second), filter)
}

// SIGTERM goes to the CLI itself, not through anyone: TestCompat08SigtermReachesCLI. Here the
// filter's part: it ignores the signals a terminal or a process group would send it too, so the
// CLI is never cut off from its stdin by one, and goes when the CLI goes.
func TestFilterOutlivesGroupSignals(t *testing.T) {
	r := newRig(t, "claude").mkconf()
	cmd, stdin, start, cli, filter := r.startHeld("wait")
	// A line through first: once it is out, the filter is past its signal setup.
	stdin.Write(lines(userLine))
	for deadline := time.Now().Add(5 * time.Second); time.Now().Before(deadline) && len(r.got()) == 0; {
		time.Sleep(10 * time.Millisecond)
	}
	for _, sig := range []syscall.Signal{syscall.SIGINT, syscall.SIGHUP, syscall.SIGTERM, syscall.SIGQUIT} {
		syscall.Kill(filter, sig)
	}
	time.Sleep(200 * time.Millisecond)
	check(t, "group signals: the filter is still there", alive(filter), filter)
	stdin.Write(lines(userLine))
	time.Sleep(200 * time.Millisecond)
	syscall.Kill(cli, syscall.SIGTERM)
	res := r.wait(cmd, start, 10*time.Second)
	check(t, "group signals: the CLI chose to exit", res.code == 143, res)
	check(t, "group signals: both lines reached the CLI", bytes.Equal(r.got(), lines(userLine, userLine)), string(r.got()))
	check(t, "group signals: the filter followed the CLI", waitGone(filter, 2*time.Second), filter)
}

// The CLI exits on its own while Desktop keeps stdin open and sends nothing: the filter is blocked
// reading and has no write to fail, so its parent check is what ends it.
func TestFilterExitsWhenCLIExitsWithStdinOpen(t *testing.T) {
	r := newRig(t, "claude").mkconf()
	cmd := r.command(r.bin, stream, "FAKE_MODE=early")
	r.openStdin(cmd)
	start := time.Now()
	must(t, cmd.Start())
	cmd.Stdin.(*os.File).Close()
	res := r.wait(cmd, start, 5*time.Second)
	filter := r.filterPid()
	check(t, "stdin open: the CLI exited with its own code", res.code == 9, res)
	check(t, "stdin open: the filter is gone within 2 seconds", waitGone(filter, 2*time.Second), filter)
	if runtime.GOOS == "linux" {
		return // Pdeathsig kills the filter outright there, before it can write a record
	}
	recs := r.waitRecords(1, 2*time.Second)
	if check2(t, "stdin open: the filter wrote its record", len(recs) == 1, len(recs)) {
		check(t, "stdin open: it saw its parent go", recs[0].End == endParent, recs[0].End)
	}
}

// The filter's role and its seed are for the filter alone: a souffleur binary the CLI starts in
// turn must not become a filter, whatever the shim's own environment held.
func TestFilterVariablesNeverReachTheCLI(t *testing.T) {
	for _, c := range []struct {
		name string
		args []string
	}{{"rewrite", stream}, {"not-stream", []string{"--version"}}} {
		r := newRig(t, "claude").mkconf()
		r.run(c.args, lines(userLine), false, FilterEnv+"=0", filterRecordEnv+"={}")
		check(t, c.name+": the CLI sees neither variable", strings.TrimSpace(r.read("filterenv")) == "__unset__|__unset__",
			r.read("filterenv"))
	}
}

// One shim process outlives the moment it decided rewrite or passthrough by minutes: Desktop
// keeps a prewarmed CLI. off and schema are read again for each control request.
func TestOffAndSchemaReadForEachMessage(t *testing.T) {
	dir := t.TempDir()
	t.Setenv(config.EnvDir, dir) // schema is read through config, which looks at the variable
	s := &shim{dir: dir, fileMode: 0o644}
	write := func(name, text string) { must(t, os.WriteFile(filepath.Join(dir, name), []byte(text), 0o644)) }
	write("append.md", "MY APPEND\n")
	line := []byte(`{"type":"control_request","request_id":"r1","request":{"subtype":"initialize","appendSystemPrompt":"DESKTOP BLOCK"}}`)

	write("off", "")
	check(t, "off after start: line unchanged", s.rewrite(line) == nil)
	must(t, os.Remove(filepath.Join(dir, "off")))
	write("schema", "2\n")
	check(t, "schema after start: line unchanged", s.rewrite(line) == nil)
	must(t, os.Remove(filepath.Join(dir, "schema")))
	out := s.rewrite(line)
	check(t, "neither: rewritten again", bytes.Contains(out, []byte("MY APPEND")), string(out))

	log, _ := os.ReadFile(filepath.Join(dir, "log", "shim.log"))
	check(t, "logged", strings.Contains(string(log), "initialize passthrough (off)") &&
		strings.Contains(string(log), "initialize passthrough (schema)"), string(log))
	check(t, "recorded", slices.Equal(s.rec.Passed, []string{"initialize:off", "initialize:schema"}), s.rec.Passed)
	check(t, "nothing saved while passing through", len(s.rec.Originals["initialize.appendSystemPrompt"]) == 1)
}

// The same through the binary: the marker still says what the shim decided when it started, and
// the record says which messages went out unchanged.
func TestOffAfterStartBinary(t *testing.T) {
	r := newRig(t, "claude").mkconf()
	r.write("append.md", "MINE\n")
	cmd, stdin, start, _, _ := r.startHeld("read")
	waitLog := func(s string) {
		t.Helper()
		for deadline := time.Now().Add(5 * time.Second); time.Now().Before(deadline); time.Sleep(10 * time.Millisecond) {
			if strings.Contains(r.log(), s) {
				return
			}
		}
		t.Errorf("shim.log never said %q:\n%s", s, r.log())
	}
	r.write("off", "")
	stdin.Write(lines(claimLine))
	waitLog("claim_session passthrough (off)")
	must(t, os.Remove(r.confPath("off")))
	r.write("schema", "7\n")
	stdin.Write(lines(initLine))
	waitLog("initialize passthrough (schema)")
	must(t, os.Remove(r.confPath("schema")))
	stdin.Write(lines(claimLine))
	stdin.Close()
	res := r.wait(cmd, start, 10*time.Second)

	out := splitLines(r.got())
	if !check2(t, "off after start: three lines", res.code == 0 && len(out) == 4, len(out)) {
		return
	}
	check(t, "off after start: claim_session unchanged while off", bytes.Equal(out[0], claimLine))
	check(t, "off after start: initialize unchanged while schema is newer", bytes.Equal(out[1], initLine))
	check(t, "off after start: rewritten once both are gone", reqOf(t, out[2])["append_system_prompt"] == "MINE\n")
	check(t, "off after start: the marker keeps the start's decision", strings.Contains(r.marker(), ";mode=rewrite;why=ok;"), r.marker())
	rec := r.oneRecord()
	check(t, "off after start: recorded", slices.Equal(rec.Passed, []string{"claim_session:off", "initialize:schema"}) &&
		slices.Equal(rec.Replaced, []string{"claim_session.append_system_prompt"}), rec)
}

// A config file that is a FIFO without a writer, a device or larger than config.MaxFile reads as
// missing: the session starts and every line arrives.
func TestConfigReadsNeverBlock(t *testing.T) {
	fifo := func(r *rig, name string) { must(t, syscall.Mkfifo(r.confPath(name), 0o644)) }
	for _, c := range []struct {
		name  string
		setup func(r *rig)
		want  func(r *rig, out [][]byte) bool // the initialize line as the CLI got it
	}{
		// final#4: a schema file the reader refuses is missing, that is 1, so the line is
		// rewritten; it used to read as a schema this build does not know and pass through.
		{"schema FIFO", func(r *rig) { fifo(r, "schema") }, func(r *rig, out [][]byte) bool {
			return reqOf(t, out[0])["appendSystemPrompt"] == "MINE\n" && strings.Contains(r.marker(), ";why=ok;")
		}},
		{"schema a directory", func(r *rig) { must(t, os.Mkdir(r.confPath("schema"), 0o755)) }, func(r *rig, out [][]byte) bool {
			return reqOf(t, out[0])["appendSystemPrompt"] == "MINE\n" && strings.Contains(r.marker(), ";why=ok;")
		}},
		{"schema too large", func(r *rig) { r.write("schema", "2"+strings.Repeat(" ", config.MaxFile)) }, func(r *rig, out [][]byte) bool {
			return reqOf(t, out[0])["appendSystemPrompt"] == "MINE\n" && strings.Contains(r.marker(), ";why=ok;")
		}},
		{"subagent-append.md FIFO", func(r *rig) { fifo(r, "subagent-append.md") }, func(r *rig, out [][]byte) bool {
			_, has := reqOf(t, out[0])["appendSubagentSystemPrompt"]
			return !has && r.gate() == "__unset__" && reqOf(t, out[0])["appendSystemPrompt"] == "MINE\n"
		}},
		{"append.md FIFO", func(r *rig) { must(t, os.Remove(r.confPath("append.md"))); fifo(r, "append.md") },
			func(r *rig, out [][]byte) bool { return bytes.Equal(out[0], initLine) }},
		{"drop-servers FIFO", func(r *rig) { fifo(r, "drop-servers") },
			func(r *rig, out [][]byte) bool { return reqOf(t, out[0])["appendSystemPrompt"] == "MINE\n" }},
		{"append.md a device", func(r *rig) {
			must(t, os.Remove(r.confPath("append.md")))
			must(t, os.Symlink(os.DevNull, r.confPath("append.md")))
		}, func(r *rig, out [][]byte) bool { return bytes.Equal(out[0], initLine) }}, // not read as blank
		{"append.md too large", func(r *rig) { r.write("append.md", strings.Repeat("x", config.MaxFile+1)) },
			func(r *rig, out [][]byte) bool { return bytes.Equal(out[0], initLine) }},
	} {
		r := newRig(t, "claude").mkconf()
		r.write("append.md", "MINE\n")
		c.setup(r)
		cmd := r.command(r.bin, stream)
		res := r.runWithin(cmd, lines(initLine, userLine), 10*time.Second)
		out := splitLines(r.got())
		if !check2(t, c.name+": the CLI got every line", res.code == 0 && len(out) == 3 && bytes.Equal(out[1], userLine), res, len(out)) {
			continue
		}
		if c.want != nil {
			check(t, c.name+": read as missing", c.want(r, out), string(out[0]))
		}
	}
}

// Two writers cross the limit at the same moment, the way two processes would: separate logMu,
// one log directory. The rotated .1 must be the whole old file every time; without a lock across
// processes the second rename moved the first writer's fresh file over it.
func TestRotationKeepsDotOneWithTwoWriters(t *testing.T) {
	dir := t.TempDir()
	old := strings.Repeat("o", logLimit-10) + "\n"
	lost := 0
	const trials = 300
	for i := range trials {
		must(t, os.RemoveAll(filepath.Join(dir, "log")))
		must(t, os.MkdirAll(filepath.Join(dir, "log"), 0o755))
		must(t, os.WriteFile(filepath.Join(dir, "log", "shim.log"), []byte(old), 0o644))
		var wg sync.WaitGroup
		begin := make(chan struct{})
		for _, s := range []*shim{{dir: dir}, {dir: dir}} {
			wg.Go(func() {
				<-begin
				s.appendLog("shim.log", []byte(strings.Repeat("n", 64)+"\n"))
			})
		}
		close(begin)
		wg.Wait()
		dot1, _ := os.ReadFile(filepath.Join(dir, "log", "shim.log.1"))
		cur, _ := os.ReadFile(filepath.Join(dir, "log", "shim.log"))
		if string(dot1) != old || len(cur) != 2*65 {
			lost++
			if lost == 1 {
				t.Logf("trial %d: .1 is %d bytes (want %d), current %d bytes (want %d)", i, len(dot1), len(old), len(cur), 2*65)
			}
		}
	}
	if lost > 0 {
		t.Errorf("rotation lost the old file or a new line in %d of %d trials", lost, trials)
	}
}

// final#7: the log lock is waited for at most logLockWait. A process that does not get it in
// time (another one stopped while holding it) appends without it and leaves rotation to the
// holder, so a log never holds a session up; the price is that such a line can land in a file
// another process is renaming away.
func TestLogAppendsWithoutTheLockAfterTheWait(t *testing.T) {
	dir := t.TempDir()
	logDir := filepath.Join(dir, "log")
	must(t, os.MkdirAll(logDir, 0o755))
	full := strings.Repeat("o", logLimit-10) + "\n" // logLimit-9 bytes: the 18-byte line below takes it past the limit
	must(t, os.WriteFile(filepath.Join(logDir, "shim.log"), []byte(full), 0o644))
	// Another holder: flock locks belong to an open file, so a second open conflicts even in
	// this process.
	held, err := os.OpenFile(filepath.Join(logDir, ".lock"), os.O_RDWR|os.O_CREATE, 0o644)
	must(t, err)
	defer held.Close()
	must(t, syscall.Flock(int(held.Fd()), syscall.LOCK_EX))

	s := &shim{dir: dir}
	start := time.Now()
	s.appendLog("shim.log", []byte("a longer new line\n"))
	took := time.Since(start)
	check(t, "waited for the lock, then went on without it", took >= logLockWait && took < logLockWait+2*time.Second, took)
	cur, _ := os.ReadFile(filepath.Join(logDir, "shim.log"))
	check(t, "the line was appended", string(cur) == full+"a longer new line\n", len(cur))
	_, statErr := os.Lstat(filepath.Join(logDir, "shim.log.1"))
	check(t, "no rotation without the lock", os.IsNotExist(statErr), statErr)

	// Once the lock is free again, the next append takes it and rotates.
	must(t, held.Close())
	s.appendLog("shim.log", []byte("after\n"))
	dot1, _ := os.ReadFile(filepath.Join(logDir, "shim.log.1"))
	cur, _ = os.ReadFile(filepath.Join(logDir, "shim.log"))
	check(t, "the holder of the lock rotates", string(dot1) == full+"a longer new line\n" && string(cur) == "after\n", len(dot1), string(cur))
}

// appendHelperEnv makes the test binary one writer of TestRotationAcrossProcesses (runTests).
const appendHelperEnv = "SOUFFLEUR_SHIM_TEST_APPEND"

const appendLines = 40

// appendHelper waits for its stdin to close, so that all writers start together, then appends
// appendLines lines tagged with its pid to <dir>/log/shim.log.
func appendHelper(dir string) int {
	io.Copy(io.Discard, os.Stdin)
	s := &shim{dir: dir}
	for i := range appendLines {
		s.appendLog("shim.log", fmt.Appendf(nil, "%08d %04d %s\n", os.Getpid(), i, strings.Repeat("x", 80)))
	}
	return 0
}

// Real processes, as Desktop starts several CLIs at once: the old megabyte stays whole in .1 and
// every line every writer appended is in the current file exactly once.
func TestRotationAcrossProcesses(t *testing.T) {
	const writers, trials = 8, 10
	old := strings.Repeat("o", logLimit-40) + "\n" // the first line anyone appends rotates
	for trial := range trials {
		dir := t.TempDir()
		must(t, os.MkdirAll(filepath.Join(dir, "log"), 0o755))
		must(t, os.WriteFile(filepath.Join(dir, "log", "shim.log"), []byte(old), 0o644))
		var cmds []*exec.Cmd
		var gates []io.WriteCloser
		for range writers {
			cmd := exec.Command(os.Args[0], "-test.run=^$")
			cmd.Env = append(os.Environ(), appendHelperEnv+"="+dir)
			gate, err := cmd.StdinPipe()
			must(t, err)
			must(t, cmd.Start())
			cmds, gates = append(cmds, cmd), append(gates, gate)
		}
		for _, g := range gates {
			g.Close()
		}
		for _, cmd := range cmds {
			must(t, cmd.Wait())
		}
		dot1, _ := os.ReadFile(filepath.Join(dir, "log", "shim.log.1"))
		cur, _ := os.ReadFile(filepath.Join(dir, "log", "shim.log"))
		got := strings.Split(strings.TrimSuffix(string(cur), "\n"), "\n")
		seen := map[string]bool{}
		for _, l := range got {
			seen[l] = true
		}
		if string(dot1) != old || len(got) != writers*appendLines || len(seen) != len(got) {
			t.Errorf("trial %d: .1 is %d bytes (want %d); current has %d lines, %d distinct (want %d)",
				trial, len(dot1), len(old), len(got), len(seen), writers*appendLines)
		}
	}
}
