package projectcontext

import (
	"encoding/base64"
	"path/filepath"
	"strings"
	"testing"
)

func TestDirectoryHeaderRoundTrip(t *testing.T) {
	directories := []string{"/"}
	if filepath.Separator == '\\' {
		directories = []string{`C:\`, `c:/Work Space/проект`, `D:\Work Space\проект`}
	}
	directories = append(directories, filepath.Join(t.TempDir(), "Private workspace", "проект"))
	for _, directory := range directories {
		want := "v1." + base64.RawURLEncoding.EncodeToString([]byte(directory))
		encoded, err := Encode(directory)
		if err != nil || encoded != want {
			t.Fatalf("Encode(%q) = %q, %v, want %q", directory, encoded, err, want)
		}
		decoded, err := Decode(want)
		if err != nil || decoded != directory {
			t.Fatalf("Decode() = %q, %v, want %q", decoded, err, directory)
		}
	}
}

func TestRejectNonlocalDirectoryLocators(t *testing.T) {
	root := t.TempDir()
	invalid := []string{"", ".", "private/project", "file:///project", root + "\x00private", root + "\xff", `\\host\share`, "//host/share"}
	if filepath.Separator == '\\' {
		invalid = append(invalid, `C:project`, `\project`, `\\?\C:\project`, `\\.\pipe\project`, `\??\C:\project`,
			`C:\NUL`, `C:\file:stream`, `C:\folder?`, `7:\project`)
	}
	for _, directory := range invalid {
		if got, err := Encode(directory); got != "" || err != errDirectory {
			t.Errorf("Encode(%q) = %q, %v, want empty locator and invalid-directory error", directory, got, err)
		}
		header := "v1." + base64.RawURLEncoding.EncodeToString([]byte(directory))
		if got, err := Decode(header); got != "" || err != errHeader {
			t.Errorf("Decode of %q = %q, %v, want empty directory and invalid-header error", directory, got, err)
		}
	}
}

func TestRejectNoncanonicalDirectoryHeaders(t *testing.T) {
	directory := t.TempDir()
	if len(directory)%3 == 0 {
		directory += "x"
	}
	encoded := base64.RawURLEncoding.EncodeToString([]byte(directory))
	const alphabet = "ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789-_"
	last := strings.IndexByte(alphabet, encoded[len(encoded)-1])
	nonzeroPaddingBits := encoded[:len(encoded)-1] + string(alphabet[last+1])
	for _, invalid := range []string{
		encoded, "v2." + encoded, "v1." + encoded + "=", "v1. " + encoded, "v1.\n" + encoded,
		"v1." + encoded + "\r\n", "v1." + nonzeroPaddingBits, "v1.+/",
	} {
		if got, err := Decode(invalid); got != "" || err != errHeader {
			t.Errorf("Decode(%q) = %q, %v, want empty directory and invalid-header error", invalid, got, err)
		}
	}
}
