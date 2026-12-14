package proc

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os/exec"
	"strconv"
	"strings"
	"time"
)

// psTimeout keeps a stuck ps from holding the session; one lookup normally takes ~3 ms.
const psTimeout = 2 * time.Second

// lookup asks ps about one pid. A single -p is the cheap form: with more than one pid,
// ps on macOS lists every process and filters, which costs as much as the full table.
// -ww keeps comm whole whatever COLUMNS says.
func lookup(pid int) (Proc, error) {
	ctx, cancel := context.WithTimeout(context.Background(), psTimeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, "/bin/ps", "-ww", "-o", "pid=,ppid=,comm=", "-p", strconv.Itoa(pid))
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	for _, p := range parsePS(out) {
		if p.Pid == pid {
			return p, nil
		}
	}
	if ctx.Err() != nil {
		return Proc{}, fmt.Errorf("pid %d: /bin/ps: no answer within %v", pid, psTimeout)
	}
	// ps exits 1 with no output when the pid does not exist.
	var exit *exec.ExitError
	if err == nil || (errors.As(err, &exit) && stderr.Len() == 0) {
		return Proc{}, fmt.Errorf("pid %d: %w", pid, ErrNotFound)
	}
	return Proc{}, fmt.Errorf("pid %d: /bin/ps: %v: %s", pid, err, strings.TrimSpace(stderr.String()))
}
