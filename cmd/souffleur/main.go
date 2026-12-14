// souffleur: one binary, three roles (docs/design.md, "Parts"), decided by its name and by one
// environment variable, never by its arguments.
//
// With SOUFFLEUR_FILTER=1 it is the filter the shim starts to rewrite stdin. Named souffleur it
// is the manager: hook, install, uninstall, status, doctor, version. Under any other name it
// stands where Desktop's CLI was: the shim, when the real CLI is beside it.
package main

import (
	"fmt"
	"os"
	"path/filepath"

	"github.com/swapxss/souffleur--claude-code-prompt/internal/build"
	"github.com/swapxss/souffleur--claude-code-prompt/internal/hook"
	"github.com/swapxss/souffleur--claude-code-prompt/internal/install"
	"github.com/swapxss/souffleur--claude-code-prompt/internal/shim"
)

const usage = `usage: souffleur <command>

  hook                 run by the plugin's SessionStart hook; reads hook JSON on stdin, prints nothing
  install [path]       install the shim into every Desktop CLI found, or only into path
  uninstall [path]     restore every installed CLI, or only path
  status               what is installed where, and the newest session reports
  doctor               check signatures, hashes, leftover staged files and locks
  version              print the build
`

func main() {
	if os.Getenv(shim.FilterEnv) == "1" {
		shim.Filter() // does not return
	}
	self := selfPath()
	if filepath.Base(self) != "souffleur" {
		if real, ok := shim.FindReal(self); ok {
			shim.Run(self, real) // does not return
		}
		// A shim whose real CLI is gone. Desktop's arguments are not manager commands, and
		// `claude doctor` must never run souffleur's doctor, so say what is missing and fail the
		// way a missing executable does.
		fmt.Fprintf(os.Stderr, "souffleur: the real Claude Code CLI is missing beside %s; "+
			"reinstall this Desktop version or run souffleur uninstall\n", self)
		os.Exit(127)
	}

	cmd := ""
	if len(os.Args) > 1 {
		cmd = os.Args[1]
	}
	args := os.Args[min(2, len(os.Args)):]
	switch cmd {
	case "hook":
		hook.Run(os.Stdin)
		os.Exit(0)
	case "install":
		os.Exit(install.Main(install.OpInstall, args, os.Stdout, os.Stderr))
	case "uninstall":
		os.Exit(install.Main(install.OpUninstall, args, os.Stdout, os.Stderr))
	case "status":
		os.Exit(install.Status(os.Stdout))
	case "doctor":
		os.Exit(install.Doctor(os.Stdout))
	case "version", "--version", "-v":
		fmt.Println("souffleur", build.Version)
	case "help", "--help", "-h":
		fmt.Print(usage)
	default:
		fmt.Fprint(os.Stderr, usage)
		os.Exit(2)
	}
}

func selfPath() string {
	p, err := os.Executable()
	if err != nil {
		p, _ = filepath.Abs(os.Args[0])
	}
	if r, err := filepath.EvalSymlinks(p); err == nil {
		p = r
	}
	return p
}
