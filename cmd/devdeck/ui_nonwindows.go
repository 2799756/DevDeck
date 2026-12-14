//go:build !windows

package main

import (
	"fmt"
	"os"
)

func run(_ string) error {
	fmt.Println("DevDeck's native workbench is currently available on Windows.")
	return nil
}

func reportError(err error) {
	fmt.Fprintln(os.Stderr, "DevDeck:", err)
}
