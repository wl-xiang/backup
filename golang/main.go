package main

import (
	"os"

	"backup/internal/backup"
)

// Injected at build time via -ldflags "-X main.version=... -X main.commit=... -X main.buildDate=...".
var (
	version   = "dev"
	commit    = "unknown"
	buildDate = "unknown"
)

func main() {
	os.Exit(backup.Execute(backup.Meta{
		Version:   version,
		Commit:    commit,
		BuildDate: buildDate,
	}, os.Args))
}
