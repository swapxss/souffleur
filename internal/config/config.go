// Package config finds the config directory shared by the mod, the hook and the shim.
// docs/design.md, "Config directory", is the contract.
package config

import (
	"os"
	"os/user"
	"path/filepath"
	"strconv"
	"strings"
)

// Schema is the highest config schema this build understands.
const Schema = 1

// EnvDir overrides the config directory when set and not empty.
const EnvDir = "SOUFFLEUR_DIR"

// HomeDir is $HOME, or the account database's home directory when $HOME is empty.
func HomeDir() string {
	if h := os.Getenv("HOME"); h != "" {
		return h
	}
	if u, err := user.Current(); err == nil {
		return u.HomeDir
	}
	return ""
}

// Dir is $SOUFFLEUR_DIR, else $HOME/.claude/souffleur.
func Dir() string {
	if d := os.Getenv(EnvDir); d != "" {
		return d
	}
	return filepath.Join(HomeDir(), ".claude", "souffleur")
}

// Path joins elem onto Dir().
func Path(elem ...string) string {
	return filepath.Join(append([]string{Dir()}, elem...)...)
}

// Exists reports whether Path(elem...) exists.
func Exists(elem ...string) bool {
	_, err := os.Stat(Path(elem...))
	return err == nil
}

// Off reports whether the "off" switch is set.
func Off() bool { return Exists("off") }

// ReadSchema returns the schema number in the "schema" file: 1 when the file is missing,
// ok=false when it exists but does not hold one integer.
func ReadSchema() (n int, ok bool) {
	b, err := os.ReadFile(Path("schema"))
	if err != nil {
		return 1, os.IsNotExist(err)
	}
	n, err = strconv.Atoi(strings.TrimSpace(string(b)))
	return n, err == nil
}
