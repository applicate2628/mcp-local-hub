package main

import (
	"bytes"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"mcp-local-hub/internal/projectcontext"
)

func TestRunUsesCurrentDirectory(t *testing.T) {
	const name = "Private workspace проект"
	directory := filepath.Join(t.TempDir(), name)
	if err := os.Mkdir(directory, 0o700); err != nil {
		t.Fatal(err)
	}
	t.Chdir(directory)
	want, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	var stdout bytes.Buffer
	if err := run(nil, &stdout); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(stdout.String(), name) {
		t.Fatal("command emitted the unencoded directory name")
	}
	var headers map[string]string
	decoder := json.NewDecoder(&stdout)
	if err := decoder.Decode(&headers); err != nil || len(headers) != 1 {
		t.Fatalf("want a single header object, got %v, %v", headers, err)
	}
	if err := decoder.Decode(new(any)); err != io.EOF {
		t.Fatalf("unexpected output after the header object: %v", err)
	}
	if got, err := projectcontext.Decode(headers["X-Mcphub-Project-Directory"]); err != nil || got != want {
		t.Fatalf("directory = %q, %v, want %q", got, err, want)
	}
}

func TestRunRejectsArgumentsWithoutEcho(t *testing.T) {
	const private = "private-argument-value"
	var stdout bytes.Buffer
	err := run([]string{private}, &stdout)
	if err == nil || strings.Contains(err.Error(), private) || stdout.Len() != 0 {
		t.Fatalf("unexpected argument handling: stdout length %d, error %v", stdout.Len(), err)
	}
}
