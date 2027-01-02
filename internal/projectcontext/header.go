// Package projectcontext encodes an untrusted directory locator for the local Route endpoint.
package projectcontext

import (
	"encoding/base64"
	"errors"
	"path/filepath"
	"strings"
	"unicode/utf8"
)

// Header is the HTTP header carrying the encoded directory locator.
const Header = "X-Mcphub-Project-Directory"

const wirePrefix = "v1."

var (
	wireEncoding = base64.RawURLEncoding.Strict()
	errDirectory = errors.New("invalid project directory")
	errHeader    = errors.New("invalid project directory header")
)

// Encode preserves the spelling of a syntactically local absolute path.
func Encode(directory string) (string, error) {
	if !validDirectory(directory) {
		return "", errDirectory
	}
	return wirePrefix + wireEncoding.EncodeToString([]byte(directory)), nil
}

// Decode validates the wire format and path syntax. The caller owns filesystem
// identity, local-volume and trust checks before using the locator.
func Decode(value string) (string, error) {
	encoded, ok := strings.CutPrefix(value, wirePrefix)
	if !ok {
		return "", errHeader
	}
	raw, err := wireEncoding.DecodeString(encoded)
	if err != nil || wireEncoding.EncodeToString(raw) != encoded {
		return "", errHeader
	}
	directory := string(raw)
	if !validDirectory(directory) {
		return "", errHeader
	}
	return directory, nil
}

func validDirectory(directory string) bool {
	if !utf8.ValidString(directory) || strings.ContainsRune(directory, 0) || !filepath.IsAbs(directory) {
		return false
	}
	if filepath.Separator != '\\' {
		return !strings.HasPrefix(directory, "//")
	}
	// A drive-letter root excludes UNC and Windows device namespaces.
	volume := filepath.VolumeName(directory)
	if len(volume) != 2 || volume[1] != ':' {
		return false
	}
	drive := volume[0]
	if !(drive >= 'A' && drive <= 'Z' || drive >= 'a' && drive <= 'z') {
		return false
	}
	path := strings.TrimLeft(directory[len(volume):], `/\`)
	return path == "" || filepath.IsLocal(path) && !strings.ContainsAny(path, `<>"|?*`) &&
		!strings.ContainsFunc(path, func(c rune) bool { return c < ' ' })
}
