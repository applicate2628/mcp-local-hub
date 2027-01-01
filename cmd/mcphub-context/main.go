// Command mcphub-context emits the local Route project header for its working directory.
package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"

	"mcp-local-hub/internal/projectcontext"
)

func main() {
	if err := run(os.Args[1:], os.Stdout); err != nil {
		fmt.Fprintln(os.Stderr, "mcphub-context:", err)
		os.Exit(1)
	}
}

func run(args []string, output io.Writer) error {
	if len(args) != 0 {
		return errors.New("no arguments are supported")
	}
	directory, err := os.Getwd()
	if err != nil {
		return errors.New("cannot determine the working directory")
	}
	value, err := projectcontext.Encode(directory)
	if err != nil {
		return err
	}
	if err := json.NewEncoder(output).Encode(map[string]string{projectcontext.Header: value}); err != nil {
		return errors.New("cannot write the project header")
	}
	return nil
}
