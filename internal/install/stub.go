package install

import (
	"errors"
	"io"
)

// Writer is where steps are printed.
type Writer = io.Writer

var errTODO = errors.New("not implemented")

func targetForCLI(exe string) (Target, bool)                    { return Target{}, false }
func discover() []Target                                        { return nil }
func (t Target) installed() (Record, bool, bool)                { return Record{}, false, false }
func install(t Target, self string, out Writer) (string, error) { return "", errTODO }
func uninstall(t Target, out Writer) error                      { return errTODO }
func mainCmd(op Op, args []string, stdout, stderr Writer) int   { return 1 }
func status(w Writer) int                                       { return 1 }
func doctor(w Writer) int                                       { return 1 }
