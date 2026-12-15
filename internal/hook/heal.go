package hook

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"time"

	"github.com/swapxss/souffleur/internal/config"
)

const (
	// backOffAfter is how many failures in a row at one step, against an unchanged CLI
	// file, make the hook stop retrying an install or upgrade (design.md "The hook", step
	// 9). A lasting cause (a CLI whose re-signed copy fails the preflight, a full disk)
	// would otherwise cost seconds and a re-sign of Desktop's bundle at every session.
	backOffAfter = 3

	// giveUpAfter fresh installs within giveUpWindow of the first of them mean the next
	// one is the third in that window, and something keeps undoing them (step 10).
	giveUpAfter  = 2
	giveUpWindow = 7 * 24 * time.Hour
)

// healState is state/heal/<key>.json, the back-off and give-up state of one version
// directory.
type healState struct {
	V   int    `json:"v"`
	Key string `json:"key"`

	// Back-off: the step the last install or upgrade failed at, how many times in a row
	// it failed there, the size of the CLI file then, and the souffleur build that failed.
	// A different size means a different file, and a different build a shim that may have
	// been fixed (the usual remedy for a shim failing its own preflight): either deserves a
	// fresh try.
	Step     string `json:"step,omitempty"`
	Failures int    `json:"failures,omitempty"`
	Size     int64  `json:"size,omitempty"`
	Build    string `json:"build,omitempty"`
	FailedAt string `json:"failedAt,omitempty"`

	// Give-up rule: when the last fresh installs happened (RFC 3339, oldest first, at most
	// giveUpAfter). Only times matter: an undo that comes weeks later is not something
	// that "keeps" undoing the install.
	FreshInstalls []string `json:"freshInstalls,omitempty"`

	At string `json:"at"`
}

func healPath(key string) string { return config.Path("state", "heal", key+".json") }

// validKey keeps a key from naming a path outside state/heal.
func validKey(key string) bool {
	if key == "" || len(key) > 128 || key[0] == '.' {
		return false
	}
	for _, c := range []byte(key) {
		if !(c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || c == '_' || c == '-' || c == '.' || c == '+') {
			return false
		}
	}
	return true
}

// loadHeal returns the zero state when the file is missing or unreadable: the rules then
// only delay stopping, they never stop a first install. It reads through config.ReadFile,
// so a FIFO put there cannot hang the session.
func loadHeal(key string) healState {
	var h healState
	if !validKey(key) {
		return h
	}
	b, ok := config.ReadFile(healPath(key))
	if !ok || json.Unmarshal(b, &h) != nil {
		return healState{}
	}
	return h
}

func saveHeal(key string, h healState) error {
	if !validKey(key) {
		return nil
	}
	h.V, h.Key, h.At = 1, key, time.Now().UTC().Format(time.RFC3339)
	b, err := json.MarshalIndent(h, "", "  ")
	if err != nil {
		return err
	}
	p := healPath(key)
	return writeAtomic(filepath.Dir(p), filepath.Base(p), append(b, '\n'))
}

func clearHeal(key string) {
	if validKey(key) {
		_ = os.Remove(healPath(key))
	}
}

// failed records one more failure at step, by build b, against a CLI file of the given size.
func (h *healState) failed(step string, size int64, b string, now time.Time) {
	if h.Failures > 0 && h.Step == step && h.Size == size && h.Build == b {
		h.Failures++
	} else {
		h.Step, h.Size, h.Build, h.Failures = step, size, b, 1
	}
	h.FailedAt = now.UTC().Format(time.RFC3339)
}

// succeeded resets the failure count; it reports whether there was one to reset.
func (h *healState) succeeded() bool {
	had := h.Failures > 0 || h.Step != ""
	h.Step, h.Failures, h.Size, h.Build, h.FailedAt = "", 0, 0, "", ""
	return had
}

// backedOff reports the step that has failed backOffAfter times in a row, by build b,
// against a CLI file of this size, or "" when the hook may try again. A heal file written
// before the build was recorded has none, and counts as another build: whatever wrote it
// predates this field, so it cannot be the build reading it now, and the newer build gets
// its own tries.
func (h healState) backedOff(size int64, b string) string {
	if h.Failures >= backOffAfter && h.Size == size && h.Build == b {
		return h.Step
	}
	return ""
}

// installed records a fresh install at now, keeping the newest giveUpAfter.
func (h *healState) installed(now time.Time) {
	h.FreshInstalls = append(h.FreshInstalls, now.UTC().Format(time.RFC3339))
	if n := len(h.FreshInstalls); n > giveUpAfter {
		h.FreshInstalls = h.FreshInstalls[n-giveUpAfter:]
	}
}

// givesUp reports when the first of the last giveUpAfter fresh installs happened, if a
// fresh install needed at now would be the third within giveUpWindow of it.
func (h healState) givesUp(now time.Time) (first time.Time, ok bool) {
	if len(h.FreshInstalls) < giveUpAfter {
		return time.Time{}, false
	}
	first, err := time.Parse(time.RFC3339, h.FreshInstalls[len(h.FreshInstalls)-giveUpAfter])
	if err != nil || now.Sub(first) >= giveUpWindow {
		return time.Time{}, false
	}
	return first, true
}

// tryAgain is the end of every gave-up error: what a person can do about it.
func tryAgain(key string) string {
	return fmt.Sprintf("delete %s or run /souffleur desktop on to try again", healPath(key))
}
