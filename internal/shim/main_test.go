package shim

// The behaviour tests run the real binary. TestMain builds souffleur from ./cmd/souffleur once;
// each rig copies it into a temp directory next to a fake real CLI, a shell script that records
// its arguments, the two variables the shim sets, the filter's variables (which must never reach
// it), its pid and its parent's pid, and its stdin. HOME and SOUFFLEUR_DIR point into the rig, so
// nothing outside it is read or written.
//
// The shim execs the fake CLI, so the process a test starts is the CLI from then on. In rewrite
// mode the filter is a second process, the CLI's child; it writes its record before it lets go
// of the CLI's stdin, so a test whose fake CLI reads to EOF finds the record once the CLI exits.
// Tests whose CLI leaves first wait for the filter (waitGone, waitRecords).

import (
	"bufio"
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"math/rand/v2"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/swapxss/souffleur/internal/config"
	"github.com/swapxss/souffleur/internal/marker"
)

// testBuild is stamped into the test binary, so the marker's build can be checked.
const testBuild = "0.0.0+test"

var shimBin string // souffleur, built by TestMain

func TestMain(m *testing.M) { os.Exit(runTests(m)) }

func runTests(m *testing.M) int {
	if dir := os.Getenv(appendHelperEnv); dir != "" {
		return appendHelper(dir)
	}
	// A test binary cross-compiled with go test -c has no go command where it runs; it is given
	// a souffleur built for the same platform, with build.Version set to testBuild.
	if p := os.Getenv("SOUFFLEUR_SHIM_TEST_BIN"); p != "" {
		shimBin = p
		return m.Run()
	}
	dir, err := os.MkdirTemp("", "souffleur-shim-test-")
	if err != nil {
		fmt.Fprintln(os.Stderr, "shim tests: make temp dir:", err)
		return 1
	}
	defer os.RemoveAll(dir)
	shimBin = filepath.Join(dir, "souffleur")
	if err := buildSouffleur(shimBin); err != nil {
		fmt.Fprintln(os.Stderr, "shim tests: build ./cmd/souffleur:", err)
		return 1
	}
	return m.Run()
}

// buildSouffleur builds the binary with the test build stamp, with -race when the tests run
// with it, so a race in the shim's own goroutines shows up as a failed run.
func buildSouffleur(out string) error {
	root, err := filepath.Abs(filepath.Join("..", ".."))
	if err != nil {
		return err
	}
	module, err := modulePath(filepath.Join(root, "go.mod"))
	if err != nil {
		return err
	}
	args := []string{"build", "-o", out, "-ldflags", "-X " + module + "/internal/build.Version=" + testBuild}
	if raceEnabled {
		args = append(args, "-race")
	}
	cmd := exec.Command(goTool(), append(args, "./cmd/souffleur")...)
	cmd.Dir = root
	cmd.Env = append(os.Environ(), "GOTOOLCHAIN=local", "GOTELEMETRY=off")
	if !raceEnabled {
		cmd.Env = append(cmd.Env, "CGO_ENABLED=0") // as release builds are
	}
	if b, err := cmd.CombinedOutput(); err != nil {
		return fmt.Errorf("%v\n%s", err, b)
	}
	return nil
}

func modulePath(gomod string) (string, error) {
	b, err := os.ReadFile(gomod)
	if err != nil {
		return "", err
	}
	for line := range strings.Lines(string(b)) {
		if rest, ok := strings.CutPrefix(line, "module "); ok {
			return strings.TrimSpace(rest), nil
		}
	}
	return "", fmt.Errorf("%s: no module line", gomod)
}

// goTool finds the go command: go test puts its own GOROOT/bin first on PATH.
func goTool() string {
	if p, err := exec.LookPath("go"); err == nil {
		return p
	}
	return filepath.Join(runtime.GOROOT(), "bin", "go")
}

// fakeCLI stands in for the real CLI. FAKE_MODE: read (default) copies stdin to a file and exits
// with FAKE_EXIT; early exits 9 without reading; quick exits without reading or forking; wait
// reads in the background and turns SIGTERM into exit 143; selfkill dies of SIGUSR1; hold
// becomes a sleep that neither reads stdin nor forks; builtin copies stdin line by line without
// forking, for runs where fork fails. Only builtins run before the mode, so the records are
// written even there; pids comes last.
const fakeCLI = `#!/bin/sh
printf '%s\n' "$@" > "$OUT/args"
printf '%s\n' "${CLAUDE_CODE_ENABLE_APPEND_SUBAGENT_PROMPT-__unset__}" > "$OUT/gate"
printf '%s\n' "${SOUFFLEUR_SHIM-__unset__}" > "$OUT/marker"
printf '%s\n' "${CLAUDE_CODE_ARGS_FROM_ENV-__unset__}" > "$OUT/argsenv"
printf '%s|%s\n' "${SOUFFLEUR_FILTER-__unset__}" "${SOUFFLEUR_FILTER_RECORD-__unset__}" > "$OUT/filterenv"
printf '%s %s\n' "$$" "$PPID" > "$OUT/pids"
case "${FAKE_MODE:-read}" in
  early)    exit 9 ;;
  quick)    exit "${FAKE_EXIT:-0}" ;;
  selfkill) kill -USR1 $$ ;;
  hold)     exec sleep 60 ;;
  builtin)  while IFS= read -r l; do printf '%s\n' "$l"; done > "$OUT/stdin" ;;
  wait)     trap 'echo TERM > "$OUT/sig"; exit 143' TERM
            exec 3<&0                  # a background job's stdin is /dev/null unless given one
            cat <&3 > "$OUT/stdin" & wait $! ;;
  *)        cat > "$OUT/stdin"; exit "${FAKE_EXIT:-0}" ;;
esac
`

// rig is one installed shim: <root>/bin/<name> (souffleur) next to <name>.real (fakeCLI).
type rig struct {
	t    *testing.T
	root string
	bin  string // the shim
	out  string // what the fake CLI records
	conf string // SOUFFLEUR_DIR; created only by mkconf
	home string // HOME
}

func newRig(t *testing.T, name string) *rig { return newRigAt(t, name, name+".real") }

// newRigAt puts the shim at bin/<name> and the fake CLI at bin/<realName>; "" leaves it out.
func newRigAt(t *testing.T, name, realName string) *rig {
	t.Helper()
	root := t.TempDir()
	r := &rig{
		t:    t,
		root: root,
		bin:  filepath.Join(root, "bin", name),
		out:  filepath.Join(root, "out"),
		conf: filepath.Join(root, "conf"),
		home: filepath.Join(root, "home"),
	}
	for _, d := range []string{filepath.Dir(r.bin), r.out, r.home} {
		must(t, os.MkdirAll(d, 0o755))
	}
	b, err := os.ReadFile(shimBin)
	must(t, err)
	must(t, os.WriteFile(r.bin, b, 0o755))
	if realName != "" {
		must(t, os.WriteFile(filepath.Join(filepath.Dir(r.bin), realName), []byte(fakeCLI), 0o755))
	}
	return r
}

func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func (r *rig) mkconf() *rig {
	must(r.t, os.MkdirAll(r.conf, 0o755))
	return r
}

// write puts a file in the config directory.
func (r *rig) write(name, text string) {
	p := filepath.Join(r.conf, name)
	must(r.t, os.MkdirAll(filepath.Dir(p), 0o755))
	must(r.t, os.WriteFile(p, []byte(text), 0o644))
}

func (r *rig) confPath(elem ...string) string {
	return filepath.Join(append([]string{r.conf}, elem...)...)
}

// realPath is the fake CLI's path as the shim sees it, symlinks resolved (the temp directory
// sits behind /var -> /private/var on macOS).
func (r *rig) realPath() string {
	p, err := filepath.EvalSymlinks(r.bin + ".real")
	must(r.t, err)
	return p
}

// env is the test's environment without anything that would steer the shim, plus the rig's.
func (r *rig) env(extra ...string) []string {
	var env []string
	for _, kv := range os.Environ() {
		switch k, _, _ := strings.Cut(kv, "="); k {
		case gateVar, marker.Env, config.EnvDir, FilterEnv, filterRecordEnv, argsEnvVar, appendHelperEnv,
			"HOME", "OUT", "FAKE_MODE", "FAKE_EXIT", "GORACE":
			continue
		}
		env = append(env, kv)
	}
	env = append(env, "HOME="+r.home, "OUT="+r.out, config.EnvDir+"="+r.conf,
		"GORACE=halt_on_error=1") // a race fails the run instead of scrolling past
	return append(env, extra...)
}

// command prepares the shim with stdout and stderr going to files, so that waiting for it
// never waits on a grandchild that still holds a pipe.
func (r *rig) command(name string, args []string, extra ...string) *exec.Cmd {
	cmd := exec.Command(name, args...)
	cmd.Env = r.env(extra...)
	for _, dst := range []*io.Writer{&cmd.Stdout, &cmd.Stderr} {
		f, err := os.OpenFile(filepath.Join(r.root, "stdio"), os.O_WRONLY|os.O_CREATE|os.O_APPEND, 0o644)
		must(r.t, err)
		r.t.Cleanup(func() { f.Close() })
		*dst = f
	}
	return cmd
}

// result is how one shim run ended.
type result struct {
	code   int            // exit code, -1 when killed
	signal syscall.Signal // the signal that killed it, 0 otherwise
	took   time.Duration
}

func (r *rig) run(args []string, data []byte, chunked bool, extra ...string) result {
	r.t.Helper()
	return r.runCmd(r.command(r.bin, args, extra...), data, chunked)
}

func (r *rig) runCmd(cmd *exec.Cmd, data []byte, chunked bool) result {
	r.t.Helper()
	return r.runChunked(cmd, data, chunked, 60*time.Second)
}

// runWithin is runCmd with one write and a limit of its own, for runs that must not hang.
func (r *rig) runWithin(cmd *exec.Cmd, data []byte, limit time.Duration) result {
	r.t.Helper()
	return r.runChunked(cmd, data, false, limit)
}

func (r *rig) runChunked(cmd *exec.Cmd, data []byte, chunked bool, limit time.Duration) result {
	r.t.Helper()
	stdin, err := cmd.StdinPipe()
	must(r.t, err)
	start := time.Now()
	must(r.t, cmd.Start())
	go func() {
		if chunked {
			for i := 0; i < len(data); {
				n := min(rand.IntN(70000)+1, len(data)-i)
				if _, err := stdin.Write(data[i : i+n]); err != nil {
					break
				}
				i += n
				time.Sleep(500 * time.Microsecond)
			}
		} else {
			stdin.Write(data)
		}
		stdin.Close()
	}()
	return r.wait(cmd, start, limit)
}

// wait waits for cmd at most limit, killing it and failing the test after that.
func (r *rig) wait(cmd *exec.Cmd, start time.Time, limit time.Duration) result {
	r.t.Helper()
	done := make(chan struct{})
	go func() {
		cmd.Wait()
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(limit):
		cmd.Process.Kill()
		<-done
		r.t.Fatalf("%s did not exit within %s", cmd.Path, limit)
	}
	took := time.Since(start)
	r.checkStdio()
	ws := cmd.ProcessState.Sys().(syscall.WaitStatus)
	res := result{code: cmd.ProcessState.ExitCode(), took: took}
	if ws.Signaled() {
		res.signal = ws.Signal()
	}
	return res
}

// checkStdio fails on a race report. The fake CLI prints nothing itself.
func (r *rig) checkStdio() {
	r.t.Helper()
	b, _ := os.ReadFile(filepath.Join(r.root, "stdio"))
	if bytes.Contains(b, []byte("DATA RACE")) {
		r.t.Errorf("race detected:\n%s", b)
	}
}

func (r *rig) read(name string) string {
	b, _ := os.ReadFile(filepath.Join(r.out, name))
	return string(b)
}

func (r *rig) got() []byte { return []byte(r.read("stdin")) }

func (r *rig) args() []string {
	return strings.Split(strings.TrimSuffix(r.read("args"), "\n"), "\n")
}

func (r *rig) gate() string { return strings.TrimSpace(r.read("gate")) }

func (r *rig) marker() string { return strings.TrimSpace(r.read("marker")) }

// pids is the fake CLI's own pid and its parent's.
func (r *rig) pids() (pid, ppid int) {
	f := strings.Fields(r.read("pids"))
	if len(f) != 2 {
		r.t.Fatalf("fake CLI recorded no pids: %q", f)
	}
	pid, _ = strconv.Atoi(f[0])
	ppid, _ = strconv.Atoi(f[1])
	return pid, ppid
}

// filterPid is the filter's pid from the shim's "start filter=" line, waiting for it a while.
func (r *rig) filterPid() int {
	r.t.Helper()
	re := regexp.MustCompile(`start filter=(\d+) `)
	for deadline := time.Now().Add(5 * time.Second); time.Now().Before(deadline); time.Sleep(10 * time.Millisecond) {
		if m := re.FindStringSubmatch(r.log()); m != nil {
			pid, _ := strconv.Atoi(m[1])
			return pid
		}
	}
	r.t.Fatalf("no start filter= line in shim.log:\n%s", r.log())
	return 0
}

// waitPids waits until the fake CLI has recorded its pids.
func (r *rig) waitPids() (pid, ppid int) {
	r.t.Helper()
	for deadline := time.Now().Add(5 * time.Second); time.Now().Before(deadline); time.Sleep(10 * time.Millisecond) {
		if len(strings.Fields(r.read("pids"))) == 2 {
			return r.pids()
		}
	}
	r.t.Fatal("the fake CLI did not start")
	return 0, 0
}

// waitRecords waits until log/shim.jsonl holds n records, for a filter that ends after its CLI.
func (r *rig) waitRecords(n int, limit time.Duration) []Record {
	r.t.Helper()
	for deadline := time.Now().Add(limit); time.Now().Before(deadline); time.Sleep(20 * time.Millisecond) {
		if recs := r.records(); len(recs) >= n {
			return recs
		}
	}
	return r.records()
}

// alive is true while pid is a process that has not exited; a zombie counts as gone.
func alive(pid int) bool {
	if pid <= 0 || syscall.Kill(pid, 0) == syscall.ESRCH {
		return false
	}
	out, err := exec.Command("ps", "-o", "stat=", "-p", strconv.Itoa(pid)).Output()
	stat := strings.TrimSpace(string(out))
	return err == nil && stat != "" && !strings.HasPrefix(stat, "Z")
}

// waitGone waits at most limit for pid to be gone and says whether it went.
func waitGone(pid int, limit time.Duration) bool {
	for deadline := time.Now().Add(limit); time.Now().Before(deadline); time.Sleep(20 * time.Millisecond) {
		if !alive(pid) {
			return true
		}
	}
	return !alive(pid)
}

func (r *rig) log() string {
	b, _ := os.ReadFile(r.confPath("log", "shim.log"))
	return string(b)
}

// records reads log/shim.jsonl.
func (r *rig) records() []Record {
	f, err := os.Open(r.confPath("log", "shim.jsonl"))
	if err != nil {
		return nil
	}
	defer f.Close()
	var recs []Record
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		var rec Record
		if err := json.Unmarshal(sc.Bytes(), &rec); err != nil {
			r.t.Fatalf("shim.jsonl: %v: %s", err, sc.Bytes())
		}
		recs = append(recs, rec)
	}
	return recs
}

// oneRecord is the only record of a run.
func (r *rig) oneRecord() Record {
	r.t.Helper()
	recs := r.records()
	if len(recs) != 1 {
		r.t.Fatalf("shim.jsonl holds %d records, want 1", len(recs))
	}
	return recs[0]
}

// contentOriginals lists originals/ without latest.md and subagent-latest.md.
func (r *rig) contentOriginals() []string {
	entries, _ := os.ReadDir(r.confPath("originals"))
	var names []string
	for _, e := range entries {
		if isContentName(e.Name()) {
			names = append(names, e.Name())
		}
	}
	return names
}

// check is one assertion carried over from the former test_shim.py, or written in its style:
// it reports and carries on, so one run shows every failure.
func check(t *testing.T, name string, ok bool, detail ...any) {
	t.Helper()
	if !ok {
		d := fmt.Sprint(detail...)
		if len(d) > 400 {
			d = d[:400] + "..."
		}
		t.Errorf("FAIL %s  %s", name, d)
	}
}

// kv is one member of a JSON object written in a fixed order.
type kv struct {
	k string
	v any
}

// object writes pairs in the given order with Python's default separators, as the former suite
// did. Desktop does not sort keys and the shim sorts them when it re-encodes, so a line the shim
// should leave alone can be compared byte for byte.
func object(pairs ...kv) json.RawMessage {
	var b bytes.Buffer
	b.WriteByte('{')
	for i, p := range pairs {
		if i > 0 {
			b.WriteString(", ")
		}
		b.Write(jsonValue(p.k))
		b.WriteString(": ")
		b.Write(jsonValue(p.v))
	}
	b.WriteByte('}')
	return b.Bytes()
}

func jsonValue(v any) []byte {
	if raw, ok := v.(json.RawMessage); ok {
		return raw
	}
	var b bytes.Buffer
	enc := json.NewEncoder(&b)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(v); err != nil {
		panic(err)
	}
	return bytes.TrimSuffix(b.Bytes(), []byte("\n"))
}

// ctrl is a control_request line.
func ctrl(subtype string, fields ...kv) []byte {
	req := object(append([]kv{{"subtype", subtype}}, fields...)...)
	return object(kv{"type", "control_request"}, kv{"request_id", "r1"}, kv{"request", req})
}

// reqOf decodes a line's request, numbers kept as json.Number. A line that does not decode
// fails the test and yields nil, so the checks that follow fail too instead of stopping it.
func reqOf(t *testing.T, line []byte) map[string]any {
	t.Helper()
	dec := json.NewDecoder(bytes.NewReader(line))
	dec.UseNumber()
	var obj map[string]any
	if err := dec.Decode(&obj); err != nil {
		t.Errorf("decode %.200s: %v", line, err)
		return nil
	}
	req, _ := obj["request"].(map[string]any)
	return req
}

// lines joins parts with newlines and ends with one; joined leaves the last line open.
func lines(parts ...[]byte) []byte { return append(joined(parts...), '\n') }

func joined(parts ...[]byte) []byte { return bytes.Join(parts, []byte("\n")) }

func splitLines(b []byte) [][]byte { return bytes.Split(b, []byte("\n")) }
