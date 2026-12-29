//go:build windows

package main

import (
	"strings"
	"testing"
)

func TestVerifyPartialTestEvents(t *testing.T) {
	const boundary = "TestSecretsInit_RecoveryNamespaceBoundary"
	const transcript = `=== RUN   TestSecretsInit_RecoveryNamespaceBoundary
=== RUN   TestSecretsInit_RecoveryNamespaceBoundary/protected_empty
=== RUN   TestSecretsInit_RecoveryNamespaceBoundary/missing
=== RUN   TestSecretsInit_RecoveryNamespaceBoundary/not_directory
=== RUN   TestSecretsInit_RecoveryNamespaceBoundary/broadened_empty
=== RUN   TestSecretsInit_RecoveryNamespaceBoundary/broadened_ignored
=== RUN   TestSecretsInit_RecoveryNamespaceBoundary/reparse
--- PASS: TestSecretsInit_RecoveryNamespaceBoundary (0.10s)
    --- PASS: TestSecretsInit_RecoveryNamespaceBoundary/protected_empty (0.01s)
    --- PASS: TestSecretsInit_RecoveryNamespaceBoundary/missing (0.01s)
    --- PASS: TestSecretsInit_RecoveryNamespaceBoundary/not_directory (0.01s)
    --- PASS: TestSecretsInit_RecoveryNamespaceBoundary/broadened_empty (0.01s)
    --- PASS: TestSecretsInit_RecoveryNamespaceBoundary/broadened_ignored (0.01s)
    --- PASS: TestSecretsInit_RecoveryNamespaceBoundary/reparse (0.01s)
=== RUN   TestSecretsInit_RecoveryNamespaceRetainedDirectory
--- PASS: TestSecretsInit_RecoveryNamespaceRetainedDirectory (0.01s)
=== RUN   TestSecretsInit_RecoveryNamespaceFailurePaths
--- PASS: TestSecretsInit_RecoveryNamespaceFailurePaths (0.01s)
PASS
`
	if err := verifyPartialTestEvents(strings.NewReader(transcript)); err != nil {
		t.Fatal(err)
	}

	const reparseStart = "=== RUN   " + boundary + "/reparse\n"
	const reparsePass = "--- PASS: " + boundary + "/reparse (0.01s)"
	for _, tc := range []struct{ name, input, want string }{
		{"missing_start", strings.Replace(transcript, reparseStart, "", 1), "unexpected partial test result"},
		{"missing_pass", strings.Replace(transcript, reparsePass, "", 1), "did not pass " + boundary + "/reparse"},
		{"duplicate_start", strings.Replace(transcript, reparseStart, reparseStart+reparseStart, 1), "unexpected partial test start"},
		{"skipped_case", strings.Replace(transcript, reparsePass, "--- SKIP: "+boundary+"/reparse (0.01s)", 1), "unexpected partial test result"},
		{"wrong_owner", strings.Replace(transcript, reparseStart, reparseStart+"=== RUN   "+boundary+"/wrong_owner\n", 1), "unexpected partial test start"},
		{"missing_suite_pass", strings.TrimSuffix(transcript, "PASS\n"), "expected one partial suite PASS"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if err := verifyPartialTestEvents(strings.NewReader(tc.input)); err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("got %v, want an error containing %q", err, tc.want)
			}
		})
	}
}
