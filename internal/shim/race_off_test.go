//go:build !race

package shim

// raceEnabled: go test -race also builds the binary under test with -race.
const raceEnabled = false
