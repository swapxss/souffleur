package proc

import (
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
)

// parsePS reads the output of `ps -o pid=,ppid=,comm=`. On macOS comm is the process's
// argv[0], not the path of its executable: a program started as "go" from a shell shows
// "go". Desktop starts its CLI with the absolute path, and the shim starts the real CLI
// with the absolute path, which is all the hook needs. comm may contain spaces
// ("Application Support"), so only the two numbers are split off and the rest of the
// line is kept as it is. Lines that do not start with
// two numbers are skipped.
func parsePS(out []byte) []Proc {
	var procs []Proc
	for _, line := range strings.Split(string(out), "\n") {
		line = strings.TrimSuffix(line, "\r")
		pid, rest, ok := cutNumber(line)
		if !ok {
			continue
		}
		ppid, rest, ok := cutNumber(rest)
		if !ok {
			continue
		}
		procs = append(procs, Proc{Pid: pid, PPid: ppid, Exe: strings.TrimLeft(rest, " \t")})
	}
	return procs
}

// cutNumber takes one blank-separated decimal number off the front of s.
func cutNumber(s string) (n int, rest string, ok bool) {
	s = strings.TrimLeft(s, " \t")
	end := strings.IndexAny(s, " \t")
	if end < 0 {
		end = len(s)
	}
	n, err := strconv.Atoi(s[:end])
	if err != nil {
		return 0, "", false
	}
	return n, s[end:], true
}

// readProcfs reads one process from a Linux /proc mounted at root.
func readProcfs(root string, pid int) (Proc, error) {
	dir := filepath.Join(root, strconv.Itoa(pid))
	stat, err := os.ReadFile(filepath.Join(dir, "stat"))
	if err != nil {
		if os.IsNotExist(err) {
			return Proc{}, fmt.Errorf("pid %d: %w", pid, ErrNotFound)
		}
		return Proc{}, fmt.Errorf("pid %d: %w", pid, err)
	}
	ppid, err := statPPid(stat)
	if err != nil {
		return Proc{}, fmt.Errorf("pid %d: %s: %w", pid, filepath.Join(dir, "stat"), err)
	}
	return Proc{Pid: pid, PPid: ppid, Exe: procfsExe(dir)}, nil
}

// statPPid reads the parent pid from /proc/<pid>/stat: "pid (comm) state ppid ...".
// comm may hold spaces and parentheses, so the fields are counted from the last ')'.
func statPPid(stat []byte) (int, error) {
	i := bytes.LastIndexByte(stat, ')')
	if i < 0 {
		return 0, fmt.Errorf("no ')' in %q", stat)
	}
	fields := strings.Fields(string(stat[i+1:]))
	if len(fields) < 2 {
		return 0, fmt.Errorf("too few fields after comm in %q", stat)
	}
	return strconv.Atoi(fields[1])
}

// procfsExe prefers the exe link, which names the binary even when argv[0] lies. It is
// unreadable for other users' processes and empty for kernel threads; then argv[0] from
// cmdline is the best there is. A binary replaced while running reads "<path> (deleted)";
// the path is still the one the CLI was started from.
func procfsExe(dir string) string {
	if exe, err := os.Readlink(filepath.Join(dir, "exe")); err == nil && exe != "" {
		return strings.TrimSuffix(exe, " (deleted)")
	}
	cmdline, err := os.ReadFile(filepath.Join(dir, "cmdline"))
	if err != nil {
		return ""
	}
	argv0, _, _ := bytes.Cut(cmdline, []byte{0})
	return string(argv0)
}
