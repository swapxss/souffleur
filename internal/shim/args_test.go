package shim

// The CLI's arguments through CLAUDE_CODE_ARGS_FROM_ENV (docs/design.md, "The shim"). What counts
// as a list, and what the rest of argv does, follows Claude Code 2.1.345 run with --version.

import (
	"bytes"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"
)

func TestCLIArgs(t *testing.T) {
	flag := argsEnvFlag
	cases := []struct {
		name    string
		argv    []string
		value   string // of argsEnvVar
		want    []string
		fromEnv bool
		bad     bool
	}{
		{"no flag: argv, whatever the variable holds", []string{"claude", "--version"}, `["-p"]`, []string{"claude", "--version"}, false, false},
		{"nothing but argv[0]", []string{"claude"}, `["-p"]`, []string{"claude"}, false, false},
		{"the list takes the flag's place", []string{"claude", flag}, `["-p","a b"]`, []string{"claude", "-p", "a b"}, true, false},
		{"the rest of argv follows the list", []string{"claude", flag, "--verbose"}, `["-p"]`, []string{"claude", "-p", "--verbose"}, true, false},
		{"an empty list", []string{"claude", flag, "-v"}, ` [ ] `, []string{"claude", "-v"}, true, false},
		{"escapes", []string{"claude", flag}, `["\u00e9\n\"","✓"]`, []string{"claude", "é\n\"", "✓"}, true, false},
		{"only the first argument is the flag", []string{"claude", "-v", flag}, `["-p"]`, []string{"claude", "-v", flag}, false, false},
		{"the flag takes no value", []string{"claude", flag + "=1"}, `["-p"]`, []string{"claude", flag + "=1"}, false, false},

		{"empty", []string{"claude", flag}, "", nil, true, true},
		{"not JSON", []string{"claude", flag}, "--input-format stream-json", nil, true, true},
		{"cut short", []string{"claude", flag}, `["--input-format","stream-json"`, nil, true, true},
		{"more than one value", []string{"claude", flag}, `["-p"] ["-v"]`, nil, true, true},
		{"an object", []string{"claude", flag}, `{"args":["-p"]}`, nil, true, true},
		{"a string", []string{"claude", flag}, `"-p"`, nil, true, true},
		{"null", []string{"claude", flag}, `null`, nil, true, true},
		{"a number inside", []string{"claude", flag}, `["-p",1]`, nil, true, true},
		{"null inside", []string{"claude", flag}, `["-p",null]`, nil, true, true},
		{"a byte order mark", []string{"claude", flag}, "\ufeff[\"-p\"]", nil, true, true},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Setenv(argsEnvVar, c.value)
			before := slices.Clone(c.argv)
			got, fromEnv, err := cliArgs(c.argv)
			if !slices.Equal(got, c.want) || fromEnv != c.fromEnv || (err != nil) != c.bad {
				t.Errorf("cliArgs(%q) with %q = %q, %v, %v; want %q, %v, error %v",
					c.argv, c.value, got, fromEnv, err, c.want, c.fromEnv, c.bad)
			}
			if !slices.Equal(c.argv, before) {
				t.Errorf("argv changed to %q", c.argv)
			}
		})
	}
}

// listed is argsEnvVar holding args the way Desktop writes them.
func listed(t *testing.T, args ...string) string {
	t.Helper()
	b, err := json.Marshal(args)
	must(t, err)
	return string(b)
}

// The whole shim, started the way Desktop starts the CLI when it moves the arguments out of argv.
func TestArgsFromEnv(t *testing.T) {
	const mine = "my own desktop note"
	untouched := func(t *testing.T, r *rig, argv []string, value string) {
		t.Helper()
		check(t, "the CLI gets argv as it came", slices.Equal(r.args(), argv), r.args())
		check(t, "the CLI gets the variable as it came", r.read("argsenv") == value+"\n", r.read("argsenv"))
	}
	start := func(t *testing.T, argv []string, value string, setup func(r *rig)) *rig {
		t.Helper()
		r := newRig(t, "claude").mkconf()
		r.write("append.md", mine)
		if setup != nil {
			setup(r)
		}
		res := r.run(argv, lines(initLine, userLine), false, argsEnvVar+"="+value, staleMarker)
		check(t, "exits with the CLI's status", res.code == 0, res.code)
		return r
	}
	argv := []string{argsEnvFlag}

	t.Run("stream-json in the variable is rewritten", func(t *testing.T) {
		value := listed(t, append(slices.Clone(stream), "--await-initialize", "--settings", `{"a": "é \"b\""}`)...)
		r := start(t, argv, value, nil)
		checkMarker(t, r, modeRewrite, whyOK)
		untouched(t, r, argv, value)
		out := splitLines(r.got())
		if !check2(t, "two lines, each ended", len(out) == 3 && len(out[2]) == 0, len(out)) {
			return
		}
		check(t, "initialize carries append.md", reqOf(t, out[0])["appendSystemPrompt"] == mine)
		check(t, "the user line is untouched", bytes.Equal(out[1], userLine))
		rec := r.oneRecord()
		check(t, "recorded: where the arguments came from", rec.Args == "env" && rec.Mode == modeRewrite, rec)
	})
	t.Run("--input-format=stream-json in the variable", func(t *testing.T) {
		r := start(t, argv, listed(t, "--verbose", "--input-format=stream-json"), nil)
		checkMarker(t, r, modeRewrite, whyOK)
	})
	t.Run("stream-json after the flag", func(t *testing.T) {
		argv := append(slices.Clone(argv), stream...)
		r := start(t, argv, `["--verbose"]`, nil)
		checkMarker(t, r, modeRewrite, whyOK)
		untouched(t, r, argv, `["--verbose"]`)
	})
	t.Run("no stream-json in the variable", func(t *testing.T) {
		value := listed(t, "-p", "say --input-format stream-json")
		r := start(t, argv, value, nil)
		checkMarker(t, r, modePassthrough, whyNotStream)
		untouched(t, r, argv, value)
		check(t, "stdin byte for byte", bytes.Equal(r.got(), lines(initLine, userLine)))
		check(t, "recorded: where the arguments came from", r.oneRecord().Args == "env")
	})
	t.Run("the variable without the flag", func(t *testing.T) {
		r := start(t, []string{"--verbose"}, listed(t, stream...), nil)
		checkMarker(t, r, modePassthrough, whyNotStream)
		check(t, "recorded as argv", r.oneRecord().Args == "")
	})
	t.Run("off still passes through", func(t *testing.T) {
		r := start(t, argv, listed(t, stream...), func(r *rig) { r.write("off", "") })
		checkMarker(t, r, modePassthrough, whyOff)
	})
	for _, value := range []string{"", `["--input-format","stream-json"`, `["--input-format","stream-json",null]`, "eyJhIjoxfQ=="} {
		t.Run(fmt.Sprintf("unreadable %q", value), func(t *testing.T) {
			r := start(t, argv, value, nil)
			checkMarker(t, r, modePassthrough, whyArgsEnv)
			untouched(t, r, argv, value)
			check(t, "stdin byte for byte", bytes.Equal(r.got(), lines(initLine, userLine)))
			rec := r.oneRecord()
			check(t, "recorded with its error", rec.Why == whyArgsEnv && rec.Args == "env" &&
				strings.HasPrefix(rec.Error, argsEnvVar+": ") && rec.Filter == 0, rec)
		})
	}
}
