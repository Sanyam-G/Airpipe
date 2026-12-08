package main

import (
	"os"
)

// buildVersion is set via -ldflags at build time.
var buildVersion = "dev"

func main() {
	ctx, stop := signalContext()
	code := run(ctx, os.Args[1:], os.Stdin, os.Stdout, os.Stderr, os.Getenv)
	stop()
	os.Exit(code)
}
