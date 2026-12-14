// souffleur: one binary, two personalities (docs/design.md, "Parts").
//
// Next to a real CLI (installed as .../claude with claude.real beside it) it is the shim and
// never looks at its arguments. Anywhere else it is the manager: hook, install, uninstall,
// status, doctor, version.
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
	self := selfPath()
	if real, ok := shim.FindReal(self); ok {
		shim.Run(self, real) // does not return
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
