package main

import (
	"os"

	"github.com/arisu-archive/assets-dumper/internal/cli"
)

// Version is the CLI version string reported by --version.
const Version = "0.0.1"

func main() {
	os.Exit(cli.Execute(cli.Config{
		Version: Version,
		In:      os.Stdin,
		Out:     os.Stdout,
		Err:     os.Stderr,
		Args:    os.Args[1:],
	}))
}
