// Command culvert gives a local app a public HTTPS URL.
package main

import (
	"os"

	"github.com/getCulvert/Culvert/internal/cli"
)

// version is set at build time by GoReleaser (-ldflags "-X main.version=...").
var version = "dev"

func main() { os.Exit(cli.Execute(version)) }
