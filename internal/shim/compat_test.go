package shim

// TestCompatNN is section NN of test_shim.py, the 79-assertion suite of the shim this package
// replaces; each check label translates the original one. Where design.md moved a file (logs
// under log/, originals/latest.md) or changed a rule (the subagent gate is opt-in, the CLI is
// exec'd instead of spawned), the assertion follows the new contract and its comment says what
// changed.

import (
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"
	"unicode/utf8"
)

var (
	stream      = []string{"--output-format", "stream-json", "--input-format", "stream-json", "--verbose"}
	original    = "You are running inside an example desktop app.\n" + strings.Repeat("règle ", 2000)
	subOriginal = "Desktop's own note for subagents.\n" + strings.Repeat("note ✓ ", 300)

	initLine = ctrl("initialize", kv{"appendSystemPrompt", original}, kv{"hooks", map[string]any{}},
		kv{"promptSuggestions", true}, kv{"systemPromptSnapshot", true}, kv{"maxThinkingTokens", 31999})
	claimLine = ctrl("claim_session", kv{"cwd", "/tmp/x"}, kv{"append_system_prompt", original},
		kv{"include_initialize", true})
	userLine  = []byte(`{"type": "user", "message": {"role": "user", "content": [{"type": "text", "text": "a user line that says \"appendSystemPrompt\": \"x\" in passing"}]}}`)
	otherLine = ctrl("interrupt", kv{"note", "appendSystemPrompt"})
	hugeLine  = []byte(`{"type": "user", "message": {"role": "user", "content": [{"type": "image", "source": {"type": "base64", "data": "` +
		strings.Repeat("A", 5_000_000) + `"}}]}}`)

	// An initialize written compactly, the way Desktop writes it, with none of the older triggers.
	bareInit  = []byte(`{"type":"control_request","request_id":"r2","request":{"subtype":"initialize","hooks":{},"promptSuggestions":true}}`)
	userWords = []byte(`{"type": "user", "message": {"role": "user", "content": [{"type": "text", "text": "say \"initialize\" and \"claim_session\" and appendSubagentSystemPrompt"}, {"type": "text", "text": "initialize"}]}}`)

	// Sections that belong to one session and are carried over (sections 14, 15, 22).
	forkSection  = "## The user forked this session from another session\n\nThe user forked this session at this point; report to `local_abc`."
	childSection = "## You are a session started from another session\n\nYour first message is the task; reply to `local_def`."
	original2    = "\n\nYou are running inside an example desktop app.\n\n\n" + forkSection +
		"\n\n\n## Other rules\n\nlong rules\n\n\n<example_block>\nx\n</example_block>\n"
)

// mixedData is the stream most sections send: both prompt messages among lines to leave alone,
// the last one without a newline.
func mixedData() []byte {
	return joined(initLine, userLine, claimLine, otherLine, hugeLine, userLine)
}

// 1. Not stream-json: exec directly, arguments and exit code unchanged.
func TestCompat01NotStreamExecs(t *testing.T) {
	r := newRig(t, "claude").mkconf()
	res := r.run([]string{"--version", "--x", "y z"}, nil, false, "FAKE_EXIT=3")
	check(t, "exec: exit code passes through", res.code == 3, res.code)
	check(t, "exec: arguments unchanged", slices.Equal(r.args(), []string{"--version", "--x", "y z"}), r.args())
	// Was shim.log in the config directory; logs moved under log/.
	check(t, "exec: no forwarding started (no shim.log)", !exists(r.confPath("log", "shim.log")))
}

// 2. No config directory: exec even for stream-json, stdin byte for byte.
func TestCompat02NoConfigDir(t *testing.T) {
	r := newRig(t, "claude")
	data := mixedData()
	res := r.run(stream, data, false)
	check(t, "no config dir: unchanged", res.code == 0 && string(r.got()) == string(data))
	check(t, "no config dir: directory not created", !exists(r.conf))
}

// 3. Config directory without append.md: forward without changes, keep the original.
func TestCompat03NoAppendMd(t *testing.T) {
	r := newRig(t, "claude").mkconf()
	data := mixedData()
	res := r.run(stream, data, true)
	check(t, "no append.md: byte for byte (chunked writes)", res.code == 0 && string(r.got()) == string(data))
	// Was original-latest.md in the config directory; now originals/latest.md.
	latest, _ := os.ReadFile(r.confPath("originals", "latest.md"))
	check(t, "no append.md: original saved as originals/latest.md", string(latest) == original)
	check(t, "no append.md: one copy in originals/", len(r.contentOriginals()) == 1, r.contentOriginals())
	check(t, "no append.md: passthrough logged twice",
		strings.Count(r.log(), "passthrough (no append.md)") == 2, r.log())
}

// 4. append.md with text: both messages replaced, other fields and lines untouched.
func TestCompat04Replace(t *testing.T) {
	r := newRig(t, "claude").mkconf()
	mine := "my desktop note ✓\nsecond line"
	r.write("append.md", mine)
	res := r.run(stream, mixedData(), true)
	out := splitLines(r.got())
	if !check2(t, "replace: same number of lines", res.code == 0 && len(out) == 6, len(out)) {
		return
	}
	ri, rc := reqOf(t, out[0]), reqOf(t, out[2])
	check(t, "replace: initialize replaced", ri["appendSystemPrompt"] == mine)
	check(t, "replace: claim_session replaced", rc["append_system_prompt"] == mine)
	wantI := reqOf(t, initLine)
	wantI["appendSystemPrompt"] = ri["appendSystemPrompt"]
	check(t, "replace: other initialize fields unchanged (true and integers too)", reflect.DeepEqual(ri, wantI), ri)
	wantC := reqOf(t, claimLine)
	wantC["append_system_prompt"] = rc["append_system_prompt"]
	check(t, "replace: other claim fields unchanged", reflect.DeepEqual(rc, wantC), rc)
	check(t, "replace: user messages unchanged (even when the text names the field)",
		string(out[1]) == string(userLine) && string(out[5]) == string(userLine))
	check(t, "replace: other control_request unchanged", string(out[3]) == string(otherLine))
	check(t, "replace: 5 MB line unchanged", string(out[4]) == string(hugeLine))
	check(t, "replace: last line still has no newline", strings.HasSuffix(string(r.got()), string(userLine)))
}

// check2 is check that also returns ok, for a guard the rest of a section depends on.
func check2(t *testing.T, name string, ok bool, detail ...any) bool {
	t.Helper()
	check(t, name, ok, detail...)
	return ok
}

// 5. append.md only whitespace: the field is removed.
func TestCompat05BlankRemoves(t *testing.T) {
	r := newRig(t, "claude").mkconf()
	r.write("append.md", "  \n")
	r.run(stream, lines(initLine, claimLine), false)
	out := splitLines(r.got())
	_, hasI := reqOf(t, out[0])["appendSystemPrompt"]
	_, hasC := reqOf(t, out[1])["append_system_prompt"]
	check(t, "blank: initialize field removed", !hasI)
	check(t, "blank: claim field removed", !hasC)
}

// 6. The off switch: exec even for stream-json.
func TestCompat06Off(t *testing.T) {
	r := newRig(t, "claude").mkconf()
	r.write("append.md", "X")
	r.write("off", "")
	data := mixedData()
	r.run(stream, data, false)
	check(t, "off: unchanged", string(r.got()) == string(data))
}

// 7. Stream mode passes the exit code through. The shim no longer mirrors it: the process Desktop
// started is the CLI itself, so this is the CLI's own status.
func TestCompat07StreamExitCode(t *testing.T) {
	r := newRig(t, "claude").mkconf()
	res := r.run(stream, lines(userLine), false, "FAKE_EXIT=5")
	check(t, "stream: exit code passes through", res.code == 5, res.code)
}

// 8. SIGTERM reaches the CLI, and the CLI's exit code comes back. It was forwarded by the shim to
// its child; now the pid Desktop signals is the CLI's, so the signal arrives without help.
func TestCompat08SigtermReachesCLI(t *testing.T) {
	r := newRig(t, "claude").mkconf()
	cmd := r.command(r.bin, stream, "FAKE_MODE=wait")
	stdin, err := cmd.StdinPipe()
	must(t, err)
	start := time.Now()
	must(t, cmd.Start())
	stdin.Write(lines(userLine))
	pid, _ := r.waitPids()
	cmd.Process.Signal(syscall.SIGTERM)
	res := r.wait(cmd, start, 10*time.Second)
	check(t, "SIGTERM: the signalled pid is the CLI's", pid == cmd.Process.Pid, pid, " ", cmd.Process.Pid)
	check(t, "SIGTERM: CLI received it", exists(r.out+"/sig"))
	check(t, "SIGTERM: exit code 143", res.code == 143, res.code)
}

// 9. The CLI leaves first while stdin is still open. It was the shim that had to follow its child
// at once; now the CLI is the process itself, and what must follow is the filter.
func TestCompat09ChildExitsFirst(t *testing.T) {
	r := newRig(t, "claude").mkconf()
	cmd := r.command(r.bin, stream, "FAKE_MODE=early")
	r.openStdin(cmd) // held open past Wait, as Desktop may
	start := time.Now()
	must(t, cmd.Start())
	cmd.Stdin.(*os.File).Close()
	res := r.wait(cmd, start, 5*time.Second)
	check(t, "child exits first: its exit code", res.code == 9, res.code)
	check(t, "child exits first: within 1 second", res.took < time.Second, res.took)
	check(t, "child exits first: the filter follows within 2 seconds", waitGone(r.filterPid(), 2*time.Second))
}

// 10. Throughput: 50 MB of lines that are not rewritten.
func TestCompat10Throughput(t *testing.T) {
	r := newRig(t, "claude").mkconf()
	big := lines(slices.Repeat([][]byte{hugeLine}, 10)...)
	limit := 5 * time.Second
	if raceEnabled {
		limit = 60 * time.Second // the race detector slows every memory access
	}
	res := r.run(stream, big, false)
	check(t, fmt.Sprintf("throughput: 50 MB unchanged (%.2fs)", res.took.Seconds()),
		string(r.got()) == string(big) && res.took < limit, res.took)
}

// dropFixture is section 11's servers and messages; the names are made up.
type dropFixture struct {
	names               []string
	cfg, man            map[string]any
	initS, claimS, setS []byte
	keep                []string
}

func newDropFixture() dropFixture {
	f := dropFixture{
		names: []string{"Example Docs", "computer-use", "Browser Helper", "session_tools"},
		cfg:   map[string]any{},
		man:   map[string]any{},
		keep:  []string{"Example Docs", "session_tools"},
	}
	for _, n := range f.names {
		f.cfg[n] = map[string]any{"type": "sdk", "name": n, "x": 1}
		f.man[n] = map[string]any{"initializeResult": map[string]any{"serverInfo": map[string]any{"name": n}}}
	}
	f.initS = ctrl("initialize", kv{"appendSystemPrompt", original}, kv{"sdkMcpServers", f.names},
		kv{"sdkMcpServerConfigs", f.cfg}, kv{"sdkMcpServerManifests", f.man}, kv{"systemPromptSnapshot", true})
	f.claimS = ctrl("claim_session", kv{"cwd", "/tmp/x"}, kv{"append_system_prompt", original},
		kv{"sdk_mcp_servers", f.names})
	f.setS = ctrl("mcp_set_servers", kv{"servers", f.cfg}, kv{"connect_in_background", false})
	return f
}

func names(v any) []string {
	var out []string
	switch v := v.(type) {
	case []any:
		for _, it := range v {
			s, _ := it.(string)
			out = append(out, s)
		}
	case map[string]any:
		for k := range v {
			out = append(out, k)
		}
		slices.Sort(out)
	}
	return out
}

// 11. drop-servers: the listed servers leave all three messages; other servers and fields stay.
func TestCompat11DropServers(t *testing.T) {
	f := newDropFixture()
	r := newRig(t, "claude").mkconf()
	r.write("drop-servers", "# not wanted\ncomputer-use\n  browser_helper   # spaces and case do not matter\n")
	r.run(stream, lines(f.initS, f.claimS, f.setS, userLine), false)
	out := splitLines(r.got())
	ri, rc, rs := reqOf(t, out[0]), reqOf(t, out[1]), reqOf(t, out[2])
	check(t, "drop: initialize list", slices.Equal(names(ri["sdkMcpServers"]), f.keep), ri["sdkMcpServers"])
	check(t, "drop: initialize configs", slices.Equal(names(ri["sdkMcpServerConfigs"]), f.keep))
	check(t, "drop: initialize manifests", slices.Equal(names(ri["sdkMcpServerManifests"]), f.keep))
	check(t, "drop: prompt unchanged without append.md", ri["appendSystemPrompt"] == original)
	cfgs, _ := ri["sdkMcpServerConfigs"].(map[string]any)
	wantCfgs, _ := reqOf(t, f.initS)["sdkMcpServerConfigs"].(map[string]any)
	check(t, "drop: other initialize fields unchanged", ri["systemPromptSnapshot"] == true &&
		reflect.DeepEqual(cfgs["Example Docs"], wantCfgs["Example Docs"]))
	check(t, "drop: claim list", slices.Equal(names(rc["sdk_mcp_servers"]), f.keep), rc["sdk_mcp_servers"])
	check(t, "drop: mcp_set_servers", slices.Equal(names(rs["servers"]), f.keep) && rs["connect_in_background"] == false)
	check(t, "drop: user message unchanged", string(out[3]) == string(userLine))
	check(t, "drop: five places logged", strings.Count(r.log(), " dropped ") == 5, r.log())
}

// 12. drop-servers with only comments: mcp_set_servers byte for byte.
func TestCompat12DropListEmpty(t *testing.T) {
	f := newDropFixture()
	r := newRig(t, "claude").mkconf()
	r.write("drop-servers", "# nothing yet\n\n")
	r.run(stream, lines(f.setS), false)
	check(t, "empty list: byte for byte", string(r.got()) == string(lines(f.setS)))
}

// 13. The listed server is not in the message: byte for byte.
func TestCompat13DropListMisses(t *testing.T) {
	f := newDropFixture()
	r := newRig(t, "claude").mkconf()
	r.write("drop-servers", "Unknown Server\n")
	r.run(stream, lines(f.setS, f.claimS), false)
	check(t, "no match: byte for byte", string(r.got()) == string(lines(f.setS, f.claimS)))
}

// 14. The original has this session's own sections: they follow append.md verbatim, and only they.
func TestCompat14CarriedSections(t *testing.T) {
	r := newRig(t, "claude").mkconf()
	r.write("append.md", "my desktop note ✓\n")
	r.run(stream, lines(ctrl("initialize", kv{"appendSystemPrompt", original2}),
		ctrl("claim_session", kv{"append_system_prompt", strings.Replace(original2, forkSection, childSection, 1)})), false)
	out := splitLines(r.got())
	gotI := reqOf(t, out[0])["appendSystemPrompt"]
	check(t, "carry: forked section follows", gotI == "my desktop note ✓\n\n\n"+forkSection+"\n", gotI)
	check(t, "carry: started-by section follows",
		reqOf(t, out[1])["append_system_prompt"] == "my desktop note ✓\n\n\n"+childSection+"\n")
	check(t, "carry: log names the carried title",
		strings.Contains(r.log(), `carried ["## The user forked this session from another session"]`), r.log())
}

// 15. append.md only whitespace and the original has a session section: only that section stays.
func TestCompat15BlankKeepsCarried(t *testing.T) {
	r := newRig(t, "claude").mkconf()
	r.write("append.md", "\n")
	r.run(stream, lines(ctrl("initialize", kv{"appendSystemPrompt", original2})), false)
	check(t, "blank with section: only the forked section left",
		reqOf(t, splitLines(r.got())[0])["appendSystemPrompt"] == forkSection+"\n")
}

// 16. subagent-append.md with text: initialize gains the field, nothing else changes; claim has
// no such field and passes byte for byte.
func TestCompat16SubagentSet(t *testing.T) {
	r := newRig(t, "claude").mkconf()
	subText := "note for subagents ✓\nsecond line\n"
	r.write("subagent-append.md", subText)
	r.run(stream, lines(initLine, claimLine, userLine), false)
	out := splitLines(r.got())
	ri := reqOf(t, out[0])
	check(t, "subagent: added to initialize", ri["appendSubagentSystemPrompt"] == subText, ri["appendSubagentSystemPrompt"])
	wantI := reqOf(t, initLine)
	wantI["appendSubagentSystemPrompt"] = ri["appendSubagentSystemPrompt"]
	check(t, "subagent: other initialize fields unchanged (no append.md, main prompt as sent)", reflect.DeepEqual(ri, wantI))
	check(t, "subagent: claim byte for byte (claim has no such field)", string(out[1]) == string(claimLine))
	check(t, "subagent: user message unchanged", string(out[2]) == string(userLine))
	check(t, "subagent: log says set", strings.Contains(r.log(),
		fmt.Sprintf("initialize.appendSubagentSystemPrompt set %dch sha=", utf8.RuneCountInString(subText))), r.log())
	// Was subagent-original-latest.md in the config directory; now originals/subagent-latest.md.
	subs, _ := filepath.Glob(r.confPath("originals", "subagent-*.md"))
	check(t, "subagent: no original, so nothing saved for it",
		!exists(r.confPath("originals", "subagent-latest.md")) && len(subs) == 0, subs)
}

// 17. No subagent-append.md: initialize byte for byte, passthrough logged.
func TestCompat17SubagentNoFile(t *testing.T) {
	r := newRig(t, "claude").mkconf()
	r.run(stream, lines(initLine, bareInit), false)
	out := splitLines(r.got())
	check(t, "subagent no file: both initialize lines byte for byte",
		string(out[0]) == string(initLine) && string(out[1]) == string(bareInit))
	_, has := reqOf(t, out[0])["appendSubagentSystemPrompt"]
	check(t, "subagent no file: field absent", !has)
	check(t, "subagent no file: passthrough logged twice", strings.Count(r.log(),
		"initialize.appendSubagentSystemPrompt passthrough (no subagent-append.md)") == 2, r.log())
}

// 18. subagent-append.md only whitespace: as if absent.
func TestCompat18SubagentBlank(t *testing.T) {
	r := newRig(t, "claude").mkconf()
	r.write("subagent-append.md", " \n\t\n")
	r.run(stream, lines(initLine), false)
	check(t, "subagent blank: byte for byte", string(r.got()) == string(lines(initLine)))
	check(t, "subagent blank: log says blank", strings.Contains(r.log(), "passthrough (subagent-append.md blank)"), r.log())
}

// 19. Desktop sent its own value: keep it (with the subagent- prefix, apart from the main
// prompt's), then replace it with mine.
func TestCompat19SubagentReplace(t *testing.T) {
	initSub := ctrl("initialize", kv{"appendSystemPrompt", original}, kv{"appendSubagentSystemPrompt", subOriginal})
	r := newRig(t, "claude").mkconf()
	mine := "my subagent note ✓"
	r.write("subagent-append.md", mine)
	r.run(stream, lines(initSub), false)
	ri := reqOf(t, splitLines(r.got())[0])
	check(t, "subagent replace: mine is in", ri["appendSubagentSystemPrompt"] == mine)
	check(t, "subagent replace: main prompt untouched", ri["appendSystemPrompt"] == original)
	subLatest, err := os.ReadFile(r.confPath("originals", "subagent-latest.md"))
	check(t, "subagent replace: subagent-latest.md is Desktop's text", err == nil && string(subLatest) == subOriginal)
	saved := r.contentOriginals()
	nSub := 0
	for _, n := range saved {
		if strings.HasPrefix(n, "subagent-") {
			nSub++
		}
	}
	check(t, "subagent replace: originals/ has one main and one subagent copy", len(saved) == 2 && nSub == 1, saved)
	latest, _ := os.ReadFile(r.confPath("originals", "latest.md"))
	check(t, "subagent replace: latest.md is still the main original", string(latest) == original)
	log := r.log()
	check(t, "subagent replace: log says replaced",
		strings.Contains(log, fmt.Sprintf("initialize.appendSubagentSystemPrompt %dch sha=", utf8.RuneCountInString(subOriginal))) &&
			strings.Contains(log, fmt.Sprintf(" replaced -> %dch sha=", utf8.RuneCountInString(mine))), log)
}

// 20. Desktop sent a value and I have no file: pass it through, keep the original anyway.
func TestCompat20SubagentPassthrough(t *testing.T) {
	initSub := ctrl("initialize", kv{"appendSystemPrompt", original}, kv{"appendSubagentSystemPrompt", subOriginal})
	r := newRig(t, "claude").mkconf()
	r.run(stream, lines(initSub), false)
	check(t, "subagent passthrough: byte for byte", string(r.got()) == string(lines(initSub)))
	subLatest, err := os.ReadFile(r.confPath("originals", "subagent-latest.md"))
	check(t, "subagent passthrough: original kept", err == nil && string(subLatest) == subOriginal)
	log := r.log()
	check(t, "subagent passthrough: log has the original's length",
		strings.Contains(log, fmt.Sprintf("appendSubagentSystemPrompt %dch sha=", utf8.RuneCountInString(subOriginal))) &&
			strings.Contains(log, "passthrough (no subagent-append.md)"), log)
}

// 21. An initialize with none of the older triggers (compact, as Desktop writes it) is still
// recognised; a user message that names them is not touched.
func TestCompat21BareInitialize(t *testing.T) {
	r := newRig(t, "claude").mkconf()
	r.write("subagent-append.md", "X")
	r.run(stream, lines(bareInit, userWords, hugeLine), false)
	out := splitLines(r.got())
	rb := reqOf(t, out[0])
	check(t, "bare initialize: field added", rb["appendSubagentSystemPrompt"] == "X", rb)
	hooks, _ := rb["hooks"].(map[string]any)
	check(t, "bare initialize: other fields unchanged",
		hooks != nil && len(hooks) == 0 && rb["promptSuggestions"] == true && len(rb) == 4, rb)
	check(t, "bare initialize: user message unchanged", string(out[1]) == string(userWords))
	check(t, "bare initialize: 5 MB line unchanged", string(out[2]) == string(hugeLine))
}

// 22. append.md and subagent-append.md together: each replaces its own field, sections carried.
func TestCompat22BothFiles(t *testing.T) {
	r := newRig(t, "claude").mkconf()
	r.write("append.md", "my desktop note ✓\n")
	r.write("subagent-append.md", "subagent note\n")
	r.run(stream, lines(ctrl("initialize", kv{"appendSystemPrompt", original2}, kv{"appendSubagentSystemPrompt", subOriginal})), false)
	ri := reqOf(t, splitLines(r.got())[0])
	check(t, "both: main prompt replaced, section carried", ri["appendSystemPrompt"] == "my desktop note ✓\n\n\n"+forkSection+"\n")
	check(t, "both: subagent replaced", ri["appendSubagentSystemPrompt"] == "subagent note\n")
}

// 23. The gate in rewrite mode: the child sees =1, logged once. design.md makes the gate opt-in,
// so this section now needs a non-blank subagent-append.md (TestGateOptIn covers the rest).
func TestCompat23GateAdded(t *testing.T) {
	r := newRig(t, "claude").mkconf()
	r.write("subagent-append.md", "note\n")
	r.run(stream, lines(userLine), false)
	check(t, "gate: child has =1 in rewrite mode", r.gate() == "1", r.gate())
	check(t, "gate: added logged once", strings.Count(r.log(), "env "+gateVar+"=1 added") == 1, r.log())
}

// 24. The gate: a value already there stays (whatever Desktop chose).
func TestCompat24GateKept(t *testing.T) {
	r := newRig(t, "claude").mkconf()
	r.run(stream, lines(userLine), false, gateVar+"=0")
	check(t, "gate: existing value not overwritten", r.gate() == "0", r.gate())
	check(t, "gate: log says already set", strings.Contains(r.log(), "env "+gateVar+" already set (=0)"), r.log())
}

// 25. The gate: none of the exec paths adds it, even with a non-blank subagent-append.md.
func TestCompat25GateNotOnExec(t *testing.T) {
	r := newRig(t, "claude").mkconf()
	r.write("subagent-append.md", "note\n")
	r.write("off", "")
	r.run(stream, lines(userLine), false)
	check(t, "gate: not added when off", r.gate() == "__unset__", r.gate())

	r = newRig(t, "claude").mkconf()
	r.write("subagent-append.md", "note\n")
	r.run([]string{"--version"}, nil, false)
	check(t, "gate: not added outside stream-json", r.gate() == "__unset__", r.gate())

	r = newRig(t, "claude")
	r.run(stream, lines(userLine), false)
	check(t, "gate: not added without a config directory", r.gate() == "__unset__", r.gate())
}

// 26. The Desktop SSH host layout: one file per version, the original is "<own name>.real".
// Both the rewrite and the exec path must find it.
func TestCompat26VersionNamedFile(t *testing.T) {
	const ver = "2.1.999-0123456789ab"
	r := newRig(t, ver).mkconf()
	r.write("append.md", "MINE\n")
	res := r.run(stream, lines(initLine, userLine), false)
	sent := splitLines(r.got())
	check(t, "version name: rewrite finds the original", res.code == 0 && len(sent) >= 2, res.code)
	check(t, "version name: replaced", reqOf(t, sent[0])["appendSystemPrompt"] == "MINE\n", string(sent[0]))
	check(t, "version name: start logged", strings.Contains(r.log(), "start filter="), r.log())

	r = newRig(t, ver).mkconf()
	res = r.run([]string{"--version"}, nil, false, "FAKE_EXIT=4")
	check(t, "version name: exec finds the original", res.code == 4 && slices.Equal(r.args(), []string{"--version"}), res.code, r.args())
}
