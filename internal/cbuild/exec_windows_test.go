//go:build windows

package cbuild

import (
	"context"
	"fmt"
	"os"
	"testing"
	"time"
)

func TestRunCommandPreservesCombinedStreamOrder(t *testing.T) {
	const helper = "cbuild-combined-stream-fixture"
	if len(os.Args) > 1 && os.Args[len(os.Args)-1] == helper {
		for i := 0; i < 12; i++ {
			fmt.Fprintf(os.Stdout, "stdout %d\n", i)
			fmt.Fprintf(os.Stderr, "stderr %d\n", i)
		}
		os.Exit(7)
	}
	image, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	res := runCommand(context.Background(), 10*time.Second, t.TempDir(), image,
		[]string{"-test.run=^TestRunCommandPreservesCombinedStreamOrder$", "--", helper})
	want := ""
	for i := 0; i < 12; i++ {
		want += fmt.Sprintf("stdout %d\nstderr %d\n", i, i)
	}
	if res.startErr != nil || res.ExitCode != 7 || res.Combined != want {
		t.Fatalf("result: %+v, want ordered output %q", res, want)
	}
}
