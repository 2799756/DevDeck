package main

import (
	"os"

	"github.com/2799756/DevDeck/internal/workbench"
)

func main() {
	configPath, err := workbench.DefaultConfigPath()
	if err != nil {
		reportError(err)
		os.Exit(1)
	}

	if err := run(configPath); err != nil {
		reportError(err)
		os.Exit(1)
	}
}
