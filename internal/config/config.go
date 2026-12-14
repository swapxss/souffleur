// Package config finds the config directory shared by the mod, the hook and the shim,
// and reads files in it. docs/design.md, "Config directory", is the contract.
package config

import (
	"crypto/sha256"
	"encoding/hex"
	"io"
	"os"
	"os/user"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
)

// Schema is the highest config schema this build understands.
const Schema = 1

// EnvDir overrides the config directory when it holds an absolute path (or one starting ~/).
const EnvDir = "SOUFFLEUR_DIR"

// MaxFile is the largest config file read; a larger one reads as missing.
const MaxFile = 4 << 20

const bom = "\ufeff"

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

// Dir is $SOUFFLEUR_DIR when it is absolute (a leading ~/ expanded against HOME), else
// $HOME/.claude/souffleur. A relative value is ignored: the hook runs in the session's
// working directory, so honouring one would scatter state into people's projects.
func Dir() string {
	d := os.Getenv(EnvDir)
	if strings.HasPrefix(d, "~/") {
		if h := HomeDir(); h != "" {
			d = filepath.Join(h, d[2:])
		}
	}
	if d != "" && filepath.IsAbs(d) {
		return filepath.Clean(d)
	}
	return filepath.Join(HomeDir(), ".claude", "souffleur")
}

// DirHash is the first 12 hex digits of the sha256 of Dir(), carried in the marker so
// the hook can tell when the shim reads another directory than it does.
func DirHash() string {
	sum := sha256.Sum256([]byte(Dir()))
	return hex.EncodeToString(sum[:])[:12]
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

// ReadFile reads a config file the safe way: a non-blocking open, so a FIFO without a
// writer cannot hang the session; a regular file only, so a device cannot be read without
// end; at most MaxFile bytes; a leading UTF-8 BOM dropped. ok is false for anything else.
func ReadFile(path string) (b []byte, ok bool) {
	f, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NONBLOCK, 0)
	if err != nil {
		return nil, false
	}
	defer f.Close()
	fi, err := f.Stat()
	if err != nil || !fi.Mode().IsRegular() || fi.Size() > MaxFile {
		return nil, false
	}
	b, err = io.ReadAll(io.LimitReader(f, MaxFile+1))
	if err != nil || len(b) > MaxFile {
		return nil, false
	}
	return []byte(strings.TrimPrefix(string(b), bom)), true
}

// ReadSchema returns the schema number in the "schema" file: 1 when the file is missing
// or holds only whitespace (an empty file is easy to create without meaning anything).
// Whatever ReadFile refuses (a directory, a FIFO, a device, a file over MaxFile, one that
// cannot be opened) reads as missing too, as every config file does. ok is false only for a
// regular file whose text is not one integer.
func ReadSchema() (n int, ok bool) {
	b, read := ReadFile(Path("schema"))
	if !read {
		return 1, true
	}
	text := strings.TrimSpace(string(b))
	if text == "" {
		return 1, true
	}
	n, err := strconv.Atoi(text)
	return n, err == nil
}
