// Package build holds the version string stamped in at link time:
//
//	go build -ldflags "-X github.com/swapxss/souffleur--claude-code-prompt/internal/build.Version=0.1.0+3c91ecc"
package build

// Version is "<version>+<short commit>" in release builds and "dev" otherwise.
var Version = "dev"
