package hook

import (
	"encoding/json"
	"os"
	"path/filepath"
	"time"

	"github.com/swapxss/souffleur--claude-code-prompt/internal/config"
)

// healState is state/heal/<key>.json: how many fresh installs one version directory has
// needed in a row. Size is the size of the CLI file each time; a different size means a
// different file sits at that path, which is a new start rather than an undone install.
type healState struct {
	V             int    `json:"v"`
	Key           string `json:"key"`
	FreshInstalls int    `json:"freshInstalls"`
	Size          int64  `json:"size"`
	At            string `json:"at"`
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

// loadHeal returns the zero state when the file is missing or unreadable: the rule then
// only delays giving up, it never stops a first install.
func loadHeal(key string) healState {
	var h healState
	if !validKey(key) {
		return h
	}
	b, err := os.ReadFile(healPath(key))
	if err != nil || json.Unmarshal(b, &h) != nil {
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
