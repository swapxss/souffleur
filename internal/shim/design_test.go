package shim

// Tests for what docs/design.md, "The shim", changed: the role rule, the marker on every path,
// the schema check, the opt-in gate, logs under log/ with a JSON summary and rotation, and the cap
// on originals/. topology_test.go covers the exec'd CLI and its filter.

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"runtime"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/swapxss/souffleur--claude-code-prompt/internal/config"
	"github.com/swapxss/souffleur--claude-code-prompt/internal/marker"
)

// staleMarker is what a CLI started from a Desktop session's Bash tool inherits; the shim must
// replace it, never pass it on.
const staleMarker = marker.Env + "=v=1;build=0.0.0+stale;mode=rewrite;why=ok;pid=1;schema=1"

func fixture(t *testing.T, name string) []byte {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("..", "..", "test", "fixtures", name))
	must(t, err)
	return b
}

// fixtureLine is a one-line fixture without its newline.
func fixtureLine(t *testing.T, name string) []byte {
	return bytes.TrimSuffix(fixture(t, name), []byte("\n"))
}

func sha12Of(text string) string {
	sum := sha256.Sum256([]byte(text))
	return hex.EncodeToString(sum[:])[:12]
}

func TestFindReal(t *testing.T) {
	dir := t.TempDir()
	touch := func(name string) string {
		p := filepath.Join(dir, name)
		must(t, os.MkdirAll(filepath.Dir(p), 0o755))
		must(t, os.WriteFile(p, []byte(name), 0o755))
		return p
	}
	must(t, os.MkdirAll(filepath.Join(dir, "dirreal", "claude.real"), 0o755))
	touch("own/claude.real")
	touch("own/2.1.999-0123456789ab.real")
	touch("own/souffleur.real")
	touch("fallback/claude.real")
	// A shim that is its own claude.real: linked back, or running under that name.
	touch("loop/claude")
	must(t, os.Symlink("claude", filepath.Join(dir, "loop", "claude.real")))
	must(t, os.Link(touch("hard/claude"), filepath.Join(dir, "hard", "claude.real")))
	touch("self/claude.real")
	touch("mixed/2.1.999-0123456789ab")
	must(t, os.Symlink("2.1.999-0123456789ab", filepath.Join(dir, "mixed", "2.1.999-0123456789ab.real")))
	touch("mixed/claude.real")

	cases := []struct {
		self, real string
		ok         bool
	}{
		{"own/claude", "own/claude.real", true},
		{"own/2.1.999-0123456789ab", "own/2.1.999-0123456789ab.real", true},
		{"fallback/claude.staged", "fallback/claude.real", true}, // the installer's preflight
		{"fallback/anything", "fallback/claude.real", true},
		{"own/souffleur", "", false},      // named souffleur: the manager, whatever sits beside it
		{"fallback/souffleur", "", false}, // the same with only claude.real there
		{"dirreal/claude", "", false},     // claude.real must be a file
		{"empty/claude", "", false},
		{"loop/claude", "", false},                                // claude.real is a symlink back to the shim
		{"hard/claude", "", false},                                // claude.real is a hard link to the shim
		{"self/claude.real", "", false},                           // the shim running as claude.real is not its own CLI
		{"mixed/2.1.999-0123456789ab", "mixed/claude.real", true}, // <self>.real is self: the next name counts
	}
	for _, c := range cases {
		real, ok := FindReal(filepath.Join(dir, c.self))
		want := ""
		if c.real != "" {
			want = filepath.Join(dir, c.real)
		}
		if ok != c.ok || real != want {
			t.Errorf("FindReal(%s) = %q, %v; want %q, %v", c.self, real, ok, want, c.ok)
		}
	}
}

// missingCLI is what a shim without its real CLI says (docs/design.md, "Parts").
func missingCLI(bin string) string {
	return "souffleur: the real Claude Code CLI is missing beside " + bin +
		"; reinstall this Desktop version or run souffleur uninstall\n"
}

// The binary decides its role from its name and where it sits, never from its arguments.
func TestPersonality(t *testing.T) {
	version := "souffleur " + testBuild + "\n"
	stdio := func(r *rig) string { b, _ := os.ReadFile(filepath.Join(r.root, "stdio")); return string(b) }
	// The shim's own path as main resolves it (the temp directory sits behind a symlink on macOS).
	resolved := func(r *rig) string {
		p, err := filepath.EvalSymlinks(r.bin)
		must(t, err)
		return p
	}

	r := newRigAt(t, "souffleur", "claude.real")
	r.run([]string{"version"}, nil, false)
	check(t, "personality: souffleur next to claude.real is the manager", stdio(r) == version, stdio(r))
	check(t, "personality: the manager does not start the CLI", !exists(filepath.Join(r.out, "args")))

	r = newRigAt(t, "souffleur", "souffleur.real")
	r.run([]string{"version"}, nil, false)
	check(t, "personality: souffleur next to souffleur.real is the manager", stdio(r) == version, stdio(r))

	// A shim that lost its CLI says so for every argument list, Desktop's included, and never
	// runs a manager command: `claude doctor` is the CLI's doctor, not souffleur's.
	for _, args := range [][]string{{"--version"}, {"doctor"}, {"status"}, stream} {
		r = newRigAt(t, "claude", "")
		r.mkconf()
		res := r.run(args, lines(initLine), false)
		check(t, fmt.Sprintf("personality: claude without claude.real exits 127 (%v)", args[0]), res.code == 127, res.code)
		check(t, fmt.Sprintf("personality: claude without claude.real says so (%v)", args[0]),
			stdio(r) == missingCLI(resolved(r)), stdio(r))
		check(t, fmt.Sprintf("personality: and writes nothing (%v)", args[0]), !exists(r.confPath("log")))
	}

	r = newRigAt(t, "claude", "")
	must(t, os.Mkdir(r.bin+".real", 0o755))
	res := r.run([]string{"--version"}, nil, false)
	check(t, "personality: a directory named claude.real does not count",
		res.code == 127 && stdio(r) == missingCLI(resolved(r)), res.code, stdio(r))

	r = newRigAt(t, "claude.staged", "claude.real")
	res = r.run([]string{"--version"}, nil, false, "FAKE_EXIT=6")
	check(t, "personality: another name next to claude.real is the shim",
		res.code == 6 && slices.Equal(r.args(), []string{"--version"}), res.code, r.args())

	r = newRig(t, "claude").mkconf()
	res = r.run(stream, lines(userLine), false, FilterEnv+"=0")
	check(t, "personality: SOUFFLEUR_FILTER other than 1 leaves the shim a shim",
		res.code == 0 && bytes.Equal(r.got(), lines(userLine)) && strings.Contains(r.log(), "start filter="), r.log())
}

// A shim whose claude.real leads back to itself would exec itself forever (or, on the stream
// path, start itself until the account's process limit is gone). Every such layout ends in the
// missing-CLI message within a moment. Only --version is run: on the stream path a regression
// would be a fork bomb.
func TestNoSelfExec(t *testing.T) {
	stdio := func(r *rig) string { b, _ := os.ReadFile(filepath.Join(r.root, "stdio")); return string(b) }
	layouts := map[string]func(r *rig){
		"symlink":   func(r *rig) { must(t, os.Symlink("claude", r.bin+".real")) },
		"hard link": func(r *rig) { must(t, os.Link(r.bin, r.bin+".real")) },
		"copy": func(r *rig) { // the shim exec's the copy, which must not exec itself in turn
			b, err := os.ReadFile(r.bin)
			must(t, err)
			must(t, os.WriteFile(r.bin+".real", b, 0o755))
		},
	}
	for name, setup := range layouts {
		r := newRigAt(t, "claude", "")
		setup(r)
		cmd := r.command(r.bin, []string{"--version"})
		start := time.Now()
		must(t, cmd.Start())
		res := r.wait(cmd, start, 5*time.Second)
		check(t, name+": exits 127", res.code == 127, res.code)
		check(t, name+": names the missing CLI", strings.Contains(stdio(r), "the real Claude Code CLI is missing beside "), stdio(r))
	}
}

// dirHash is the marker's dir for a config directory: the shim hashes the path as configured.
func dirHash(dir string) string { return sha12Of(dir) }

// checkMarker checks what the fake CLI found in SOUFFLEUR_SHIM. The shim execs the CLI on every
// path, so the marker's pid is the CLI's own.
func checkMarker(t *testing.T, r *rig, mode, why string) {
	t.Helper()
	raw := r.marker()
	m, ok := marker.Parse(raw)
	check(t, "marker: present and parses", ok, raw)
	check(t, "marker: protocol", m.V == marker.Version, raw)
	check(t, "marker: build", m.Build == testBuild, raw)
	check(t, "marker: mode", m.Mode == mode, raw)
	check(t, "marker: why", m.Why == why, raw)
	check(t, "marker: schema", m.Schema == config.Schema, raw)
	check(t, "marker: dir is the hash of the config directory", m.Dir == dirHash(r.conf), raw, " ", dirHash(r.conf))
	check(t, "marker: within MaxLen", len(raw) <= marker.MaxLen, len(raw))
	pid, _ := r.pids()
	check(t, "marker: pid is the CLI's own", m.Pid == pid, m.Pid, " ", pid)
	_, state := marker.State(raw, pid, config.Schema)
	check(t, "marker: ours for this CLI", state == marker.StateOurs, state)
}

func TestMarkerOnEveryPath(t *testing.T) {
	data := lines(initLine, userLine)

	t.Run("rewrite", func(t *testing.T) {
		r := newRig(t, "claude").mkconf()
		r.run(stream, data, false, staleMarker)
		checkMarker(t, r, modeRewrite, whyOK)
	})
	t.Run("not-stream", func(t *testing.T) {
		r := newRig(t, "claude").mkconf()
		r.run([]string{"--version"}, nil, false, staleMarker)
		checkMarker(t, r, modePassthrough, whyNotStream)
	})
	t.Run("no-config", func(t *testing.T) {
		r := newRig(t, "claude")
		r.run(stream, data, false, staleMarker)
		checkMarker(t, r, modePassthrough, whyNoConfig)
		check(t, "no-config: stdin byte for byte", bytes.Equal(r.got(), data))
	})
	t.Run("off", func(t *testing.T) {
		r := newRig(t, "claude").mkconf()
		r.write("off", "")
		r.run(stream, data, false, staleMarker)
		checkMarker(t, r, modePassthrough, whyOff)
	})
	t.Run("schema", func(t *testing.T) {
		r := newRig(t, "claude").mkconf()
		r.write("schema", "2\n")
		r.run(stream, data, false, staleMarker)
		checkMarker(t, r, modePassthrough, whySchema)
	})
	t.Run("spawn-failed", func(t *testing.T) {
		// A process limit of 1 makes fork fail with EAGAIN while exec still works. Linux counts
		// threads against the same limit, so there the Go runtime itself could not start.
		if runtime.GOOS != "darwin" {
			t.Skip("RLIMIT_NPROC also limits threads on " + runtime.GOOS)
		}
		r := newRig(t, "claude").mkconf()
		r.write("subagent-append.md", "note\n")
		cmd := r.command("/bin/sh", append([]string{"-c", `ulimit -u 1 && exec "$0" "$@"`, r.bin}, stream...),
			"FAKE_MODE=builtin", staleMarker)
		data := lines(initLine, userLine)
		r.runCmd(cmd, data, false)
		checkMarker(t, r, modePassthrough, whySpawnFailed)
		check(t, "spawn-failed: logged", strings.Contains(r.log(), "spawn failed (") &&
			strings.Contains(r.log(), "exec instead"), r.log())
		check(t, "spawn-failed: the CLI reads Desktop's stdin untouched", bytes.Equal(r.got(), data))
		check(t, "spawn-failed: the fallback carries the gate", r.gate() == "1", r.gate())
		rec := r.oneRecord()
		check(t, "spawn-failed: recorded with its error",
			rec.Mode == modePassthrough && rec.Why == whySpawnFailed && rec.Error != "" && rec.Filter == 0, rec)
	})
}

func TestSchema(t *testing.T) {
	cases := []struct {
		text string
		pass bool
	}{
		{"2", true},
		{"999\n", true},
		{"one", true},
		{"", false},      // an empty file is easy to make by accident: read as 1, like a missing one
		{" \n\t", false}, // whitespace only: the same
		{"1\n", false},
		{" 1 ", false},
		{"0", false},
		{"\ufeff1\n", false}, // saved with a BOM: still one, as append.md's BOM is read past
	}
	for _, c := range cases {
		r := newRig(t, "claude").mkconf()
		r.write("schema", c.text)
		r.write("append.md", "MINE\n")
		data := lines(initLine)
		r.run(stream, data, false)
		if c.pass {
			check(t, fmt.Sprintf("schema %q: passthrough, byte for byte", c.text), bytes.Equal(r.got(), data))
			check(t, fmt.Sprintf("schema %q: marker says schema", c.text), strings.Contains(r.marker(), ";why=schema;"), r.marker())
			check(t, fmt.Sprintf("schema %q: nothing rewritten, nothing saved", c.text),
				r.log() == "" && !exists(r.confPath("originals")), r.log())
		} else {
			check(t, fmt.Sprintf("schema %q: rewrite", c.text),
				reqOf(t, splitLines(r.got())[0])["appendSystemPrompt"] == "MINE\n", r.marker())
		}
	}
}

func TestGateOptIn(t *testing.T) {
	cases := []struct {
		name, file string // file "" means no subagent-append.md
		desktop    string // "" means Desktop did not set the variable
		gate, rec  string
		log        string
	}{
		{"no file", "", "", "__unset__", "not-added", "env " + gateVar + " not added (no subagent-append.md)"},
		{"blank file", " \n\t\n", "", "__unset__", "not-added", "env " + gateVar + " not added (subagent-append.md blank)"},
		{"text", "note\n", "", "1", "added", "env " + gateVar + "=1 added"},
		{"Desktop set it, file has text", "note\n", "0", "0", "already-set", "env " + gateVar + " already set (=0)"},
		{"Desktop set it, no file", "", "1", "1", "already-set", "env " + gateVar + " already set (=1)"},
	}
	for _, c := range cases {
		r := newRig(t, "claude").mkconf()
		if c.file != "" {
			r.write("subagent-append.md", c.file)
		}
		var extra []string
		if c.desktop != "" {
			extra = append(extra, gateVar+"="+c.desktop)
		}
		r.run(stream, lines(userLine), false, extra...)
		check(t, c.name+": child sees "+c.gate, r.gate() == c.gate, r.gate())
		check(t, c.name+": logged", strings.Count(r.log(), c.log) == 1, r.log())
		check(t, c.name+": recorded", r.oneRecord().Gate == c.rec, r.oneRecord().Gate)
	}
}

// fixtureFrames is the golden input: the three control requests and a user line.
func fixtureFrames(t *testing.T) [][]byte {
	return [][]byte{
		fixtureLine(t, "frames/initialize.jsonl"),
		fixtureLine(t, "frames/claim_session.jsonl"),
		fixtureLine(t, "frames/mcp_set_servers.jsonl"),
		fixtureLine(t, "frames/user.jsonl"),
	}
}

func fixtureConfig(t *testing.T, r *rig) {
	for _, name := range []string{"append.md", "subagent-append.md", "drop-servers"} {
		r.write(name, string(fixture(t, "config/"+name)))
	}
}

var logPrefix = regexp.MustCompile(`^\S+ \[\d+\] `)

// logMessages is shim.log without timestamps, pids and the start line, whose pid and cwd vary
// and which the shim writes while the filter may already be logging.
func logMessages(log string) string {
	var b strings.Builder
	for line := range strings.Lines(log) {
		msg := logPrefix.ReplaceAllString(line, "")
		if !strings.HasPrefix(msg, "start filter=") {
			b.WriteString(msg)
		}
	}
	return b.String()
}

// The rewrite, byte for byte, and its log lines are what the shim this package replaces produced
// for the same frames and config (test/fixtures/README.md).
func TestGolden(t *testing.T) {
	frames := fixtureFrames(t)
	r := newRig(t, "claude").mkconf()
	fixtureConfig(t, r)
	res := r.run(stream, lines(frames...), true)
	out := splitLines(r.got())
	if !check2(t, "golden: four lines and a newline", res.code == 0 && len(out) == 5, len(out)) {
		return
	}
	for i, name := range []string{"initialize", "claim_session", "mcp_set_servers"} {
		want := fixtureLine(t, "golden/"+name+".jsonl")
		check(t, "golden: "+name, bytes.Equal(out[i], want), "\n got: ", string(out[i]), "\nwant: ", string(want))
	}
	check(t, "golden: user line unchanged", bytes.Equal(out[3], frames[3]))
	check(t, "golden: log lines", logMessages(r.log()) == string(fixture(t, "golden/shim.log")), "\n", logMessages(r.log()))
}

func TestGoldenPassthrough(t *testing.T) {
	data := lines(fixtureFrames(t)...)
	r := newRig(t, "claude").mkconf()
	r.run(stream, data, true)
	check(t, "fixtures without config: byte for byte", bytes.Equal(r.got(), data))
}

// What the old Go port did with odd lines, which the former suite never sent.
func TestOddLines(t *testing.T) {
	const bs = `\`
	bom := []byte{0xEF, 0xBB, 0xBF}
	lone := ctrl("initialize", kv{"appendSystemPrompt", "x"}, kv{"note", json.RawMessage(`"` + bs + "ud800" + `"`)})
	unchanged := [][]byte{
		lone, // an unpaired surrogate escape would decode to U+FFFD and change the text
		append(slices.Clone(initLine), []byte(" {}")...), // something after the object
		[]byte(`["initialize", "appendSystemPrompt"]`),   // not an object
		[]byte(`{"type": "control_response", "request": {"subtype": "initialize", "appendSystemPrompt": "x"}}`),
		[]byte(`{"type": "control_request", "request": "initialize"}`),                                       // request not an object
		[]byte(`{"type": "control_request", "request": {"appendSystemPrompt": "x"}}`),                        // no subtype
		[]byte(`{"type": "control_request", "request": {"subtype": "initialize", "appendSystemPrompt": "x"`), // cut off
	}
	r := newRig(t, "claude").mkconf()
	r.write("append.md", "MINE\n")
	r.run(stream, lines(append([][]byte{append(slices.Clone(bom), initLine...)}, unchanged...)...), false)
	out := splitLines(r.got())
	if !check2(t, "odd lines: all forwarded", len(out) == len(unchanged)+2, len(out)) {
		return
	}
	check(t, "odd lines: a leading BOM is read past and not written back",
		!bytes.HasPrefix(out[0], bom) && reqOf(t, out[0])["appendSystemPrompt"] == "MINE\n", string(out[0][:min(80, len(out[0]))]))
	for i, want := range unchanged {
		check(t, fmt.Sprintf("odd lines: line %d unchanged", i+1), bytes.Equal(out[i+1], want), string(out[i+1]))
	}
}

func TestRecordRewrite(t *testing.T) {
	frames := fixtureFrames(t)
	r := newRig(t, "claude").mkconf()
	fixtureConfig(t, r)
	r.run(stream, lines(frames...), false)
	rec := r.oneRecord()
	pid, ppid := r.pids()
	initText, _ := reqOf(t, frames[0])["appendSystemPrompt"].(string)
	claimText, _ := reqOf(t, frames[1])["append_system_prompt"].(string)

	check(t, "record: who", rec.V == 1 && rec.Build == testBuild && rec.Pid == pid, rec)
	check(t, "record: written by the filter, the CLI's child", rec.Filter == r.filterPid() && rec.Filter != pid && ppid != rec.Filter, rec)
	check(t, "record: config directory", rec.Dir == r.conf, rec.Dir)
	check(t, "record: real path", rec.Real == r.realPath(), rec.Real)
	check(t, "record: mode", rec.Mode == modeRewrite && rec.Why == whyOK && rec.Error == "", rec)
	check(t, "record: gate", rec.Gate == "added", rec.Gate)
	check(t, "record: ended with stdin", rec.End == endStdin, rec.End)
	check(t, "record: nothing passed through", len(rec.Passed) == 0, rec.Passed)
	check(t, "record: when", rec.At != "" && rec.Ms >= 0, rec.At)
	check(t, "record: present", slices.Equal(rec.Present, []string{
		"initialize.appendSystemPrompt", "initialize.sdkMcpServers", "initialize.sdkMcpServerConfigs",
		"initialize.sdkMcpServerManifests", "claim_session.append_system_prompt", "claim_session.sdk_mcp_servers",
		"mcp_set_servers.servers"}), rec.Present)
	check(t, "record: replaced", slices.Equal(rec.Replaced, []string{
		"initialize.appendSystemPrompt", "initialize.appendSubagentSystemPrompt", "claim_session.append_system_prompt"}), rec.Replaced)
	check(t, "record: removed", len(rec.Removed) == 0, rec.Removed)
	check(t, "record: dropped", reflect.DeepEqual(rec.Dropped, map[string][]string{
		"initialize.sdkMcpServers":         {"computer-use", "Browser Helper"},
		"initialize.sdkMcpServerConfigs":   {"Browser Helper", "computer-use"},
		"initialize.sdkMcpServerManifests": {"Browser Helper", "computer-use"},
		"claim_session.sdk_mcp_servers":    {"computer-use"},
		"mcp_set_servers.servers":          {"Browser Helper", "computer-use"},
	}), rec.Dropped)
	check(t, "record: original shas", reflect.DeepEqual(rec.Originals, map[string][]string{
		"initialize.appendSystemPrompt":      {sha12Of(initText)},
		"claim_session.append_system_prompt": {sha12Of(claimText)},
	}), rec.Originals)
	check(t, "record: nothing else in the log", len(r.records()) == 1)
}

func TestRecordRemovedAndRepeated(t *testing.T) {
	r := newRig(t, "claude").mkconf()
	r.write("append.md", " \n")
	other := ctrl("claim_session", kv{"append_system_prompt", "another text"})
	r.run(stream, lines(initLine, claimLine, other, initLine), false)
	rec := r.oneRecord()
	check(t, "record: removed", slices.Equal(rec.Removed, []string{"initialize.appendSystemPrompt", "claim_session.append_system_prompt"}), rec.Removed)
	check(t, "record: nothing replaced", len(rec.Replaced) == 0, rec.Replaced)
	check(t, "record: each sha once per field", reflect.DeepEqual(rec.Originals, map[string][]string{
		"initialize.appendSystemPrompt":      {sha12Of(original)},
		"claim_session.append_system_prompt": {sha12Of(original), sha12Of("another text")},
	}), rec.Originals)
}

func TestRecordPassthrough(t *testing.T) {
	for _, c := range []struct {
		why  string
		args []string
		off  bool
	}{
		{whyNotStream, []string{"--version"}, false},
		{whyOff, stream, true},
	} {
		r := newRig(t, "claude").mkconf()
		if c.off {
			r.write("off", "")
		}
		r.run(c.args, lines(initLine), false)
		rec := r.oneRecord()
		pid, _ := r.pids()
		check(t, c.why+": recorded before exec", rec.Mode == modePassthrough && rec.Why == c.why &&
			rec.Pid == pid && rec.Real == r.realPath() && rec.Build == testBuild && rec.Dir == r.conf, rec)
		check(t, c.why+": no filter, no fields", rec.Filter == 0 && rec.End == "" &&
			rec.Gate == "" && len(rec.Present) == 0, rec)
		check(t, c.why+": no text log", !exists(r.confPath("log", "shim.log")))
	}

	r := newRig(t, "claude")
	r.run(stream, lines(initLine), false)
	check(t, "no-config: nothing written anywhere", !exists(r.conf))
}

// The CLI's death is its own, seen by whoever started it; the filter still leaves its record.
func TestRecordSignal(t *testing.T) {
	r := newRig(t, "claude").mkconf()
	res := r.run(stream, lines(userLine), false, "FAKE_MODE=selfkill")
	check(t, "signal: the process Desktop started dies of the CLI's signal", res.signal == syscall.SIGUSR1, res)
	recs := r.waitRecords(1, 5*time.Second)
	if !check2(t, "signal: the filter wrote one record", len(recs) == 1, len(recs)) {
		return
	}
	check(t, "signal: the record says how the filter ended",
		slices.Contains([]string{endStdin, endPipe, endParent}, recs[0].End) && recs[0].Mode == modeRewrite, recs[0])
}

func TestLogRotation(t *testing.T) {
	r := newRig(t, "claude").mkconf()
	oldLog := strings.Repeat("old text line\n", logLimit/14+1) // just past 1 MiB
	oldRec := strings.Repeat(`{"v":1,"old":true}`+"\n", logLimit/19)
	r.write("log/shim.log", oldLog)
	r.write("log/shim.jsonl", oldRec)
	r.write("log/shim.jsonl.1", "older still\n")
	r.run(stream, lines(userLine), false)

	rotated, _ := os.ReadFile(r.confPath("log", "shim.log.1"))
	check(t, "rotation: shim.log moved to .1 whole", string(rotated) == oldLog, len(rotated))
	check(t, "rotation: shim.log starts over", strings.Contains(r.log(), "start filter=") &&
		!strings.Contains(r.log(), "old text line"), len(r.log()))
	rotated, _ = os.ReadFile(r.confPath("log", "shim.jsonl.1"))
	check(t, "rotation: shim.jsonl moved to .1, replacing the older one", string(rotated) == oldRec, len(rotated))
	check(t, "rotation: shim.jsonl starts over", len(r.records()) == 1)
}

func TestAppendLogStaysUnderLimit(t *testing.T) {
	s := &shim{dir: t.TempDir()}
	line := strings.Repeat("y", 99) + "\n"
	var last string
	for i := range 3 * logLimit / len(line) {
		last = fmt.Sprintf("%07d", i) + line[7:]
		s.appendLog("shim.log", []byte(last))
		fi, err := os.Stat(s.path("log", "shim.log"))
		must(t, err)
		if fi.Size() > logLimit {
			t.Fatalf("after line %d: shim.log is %d bytes", i, fi.Size())
		}
	}
	cur, _ := os.ReadFile(s.path("log", "shim.log"))
	prev, _ := os.ReadFile(s.path("log", "shim.log.1"))
	check(t, "rotation: the newest line is in the current file", strings.HasSuffix(string(cur), last))
	check(t, "rotation: .1 is full and holds whole lines", len(prev) > logLimit-len(line) && len(prev) <= logLimit &&
		len(prev)%len(line) == 0, len(prev))
	check(t, "rotation: no .2", !exists(s.path("log", "shim.log.2")))
}

func TestLoggingNeverCreatesTheConfigDir(t *testing.T) {
	s := &shim{dir: filepath.Join(t.TempDir(), "missing")}
	s.logLine("hello")
	s.writeRecord()
	check(t, "logging: config directory still missing", !exists(s.dir))
}

func TestIsContentName(t *testing.T) {
	for name, want := range map[string]bool{
		"0123456789ab.md":          true,
		"subagent-0123456789ab.md": true,
		"latest.md":                false,
		"subagent-latest.md":       false,
		"0123456789AB.md":          false,
		"0123456789a.md":           false,
		"0123456789abc.md":         false,
		"0123456789ab.txt":         false,
		".0123456789ab.md.123":     false, // writeAtomic's temp file
		"other-0123456789ab.md":    false,
	} {
		if isContentName(name) != want {
			t.Errorf("isContentName(%q) = %v", name, !want)
		}
	}
}

// fillOriginals puts n content files into dir, the i-th modified i minutes after an hour ago,
// and latest.md, subagent-latest.md and notes.txt older than all of them.
func fillOriginals(t *testing.T, dir string, n int, name func(i int) string) {
	must(t, os.MkdirAll(dir, 0o755))
	base := time.Now().Add(-time.Hour)
	for i := range n {
		p := filepath.Join(dir, name(i))
		must(t, os.WriteFile(p, []byte(fmt.Sprint("old ", i)), 0o644))
		must(t, os.Chtimes(p, base.Add(time.Duration(i)*time.Minute), base.Add(time.Duration(i)*time.Minute)))
	}
	for _, keep := range []string{"latest.md", "subagent-latest.md", "notes.txt"} {
		p := filepath.Join(dir, keep)
		must(t, os.WriteFile(p, []byte("kept"), 0o644))
		must(t, os.Chtimes(p, base.Add(-time.Hour), base.Add(-time.Hour)))
	}
}

func oldName(i int) string {
	if i%2 == 1 {
		return fmt.Sprintf("subagent-%012x.md", i)
	}
	return fmt.Sprintf("%012x.md", i)
}

func TestOriginalsCap(t *testing.T) {
	r := newRig(t, "claude").mkconf()
	dir := r.confPath("originals")
	fillOriginals(t, dir, 60, oldName)
	r.run(stream, lines(initLine), false)
	names := r.contentOriginals()
	check(t, "cap: 50 content files left", len(names) == keepOriginals, len(names))
	check(t, "cap: the new original is among them", slices.Contains(names, sha12Of(original)+".md"), names)
	for i := range 60 {
		want := i >= 60-keepOriginals+1
		if exists(filepath.Join(dir, oldName(i))) != want {
			t.Errorf("cap: %s present=%v, want %v", oldName(i), !want, want)
		}
	}
	latest, _ := os.ReadFile(filepath.Join(dir, "latest.md"))
	check(t, "cap: latest.md written and kept", string(latest) == original)
	check(t, "cap: subagent-latest.md kept although oldest", exists(filepath.Join(dir, "subagent-latest.md")))
	check(t, "cap: other files kept", exists(filepath.Join(dir, "notes.txt")))
}

// A text Desktop keeps sending counts as new each time, so it outlives texts it stopped sending.
func TestOriginalsSeenAgainStays(t *testing.T) {
	r := newRig(t, "claude").mkconf()
	dir := r.confPath("originals")
	current := sha12Of(original) + ".md"
	fillOriginals(t, dir, 60, func(i int) string {
		if i == 0 {
			return current
		}
		return oldName(i)
	})
	r.run(stream, lines(initLine), false)
	names := r.contentOriginals()
	check(t, "seen again: 50 content files left", len(names) == keepOriginals, len(names))
	check(t, "seen again: the oldest file survives because it was seen", slices.Contains(names, current), names)
	b, _ := os.ReadFile(filepath.Join(dir, current))
	check(t, "seen again: its content is not rewritten", string(b) == "old 0", string(b))
	check(t, "seen again: the 10 oldest others are gone", !exists(filepath.Join(dir, oldName(10))) &&
		exists(filepath.Join(dir, oldName(11))))
}

// A config file, an original or a log line that cannot be read or written never stops the session.
func TestFailuresDoNotBlock(t *testing.T) {
	r := newRig(t, "claude").mkconf()
	r.write("append.md", "MINE\n")
	r.write("log", "a file where the log directory should be")
	r.write("originals", "a file where originals/ should be")
	must(t, os.Mkdir(r.confPath("subagent-append.md"), 0o755)) // unreadable as a file
	res := r.run(stream, lines(initLine, userLine), false, "FAKE_EXIT=7")
	out := splitLines(r.got())
	check(t, "failures: exit code still passes through", res.code == 7, res.code)
	check(t, "failures: still rewritten", reqOf(t, out[0])["appendSystemPrompt"] == "MINE\n")
	_, hasSub := reqOf(t, out[0])["appendSubagentSystemPrompt"]
	check(t, "failures: an unreadable subagent-append.md counts as absent", !hasSub && r.gate() == "__unset__", r.gate())
	check(t, "failures: other lines unchanged", bytes.Equal(out[1], userLine))
}

// The config directory is $SOUFFLEUR_DIR, else $HOME/.claude/souffleur; the old shim's variable
// no longer counts.
func TestConfigDirLookup(t *testing.T) {
	r := newRig(t, "claude")
	home := filepath.Join(r.home, ".claude", "souffleur")
	must(t, os.MkdirAll(home, 0o755))
	must(t, os.WriteFile(filepath.Join(home, "append.md"), []byte("FROM HOME\n"), 0o644))
	r.run(stream, lines(initLine), false, config.EnvDir+"=")
	check(t, "config dir: empty SOUFFLEUR_DIR falls back to HOME",
		reqOf(t, splitLines(r.got())[0])["appendSystemPrompt"] == "FROM HOME\n")
	check(t, "config dir: logs go there too", exists(filepath.Join(home, "log", "shim.log")))

	r = newRig(t, "claude")
	old := filepath.Join(r.root, "old-shim-dir")
	must(t, os.MkdirAll(old, 0o755))
	must(t, os.WriteFile(filepath.Join(old, "append.md"), []byte("OLD\n"), 0o644))
	r.run(stream, lines(initLine), false, "CC_STDIN_SHIM_DIR="+old)
	check(t, "config dir: CC_STDIN_SHIM_DIR is ignored", bytes.Equal(r.got(), lines(initLine)))
	check(t, "config dir: missing SOUFFLEUR_DIR means passthrough", strings.Contains(r.marker(), ";why=no-config;"), r.marker())
}
