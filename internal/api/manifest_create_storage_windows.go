package api

import "golang.org/x/sys/windows"

// A zero-flag MoveFileEx consumes the sibling and refuses an occupied target.
func publishManifestNoReplace(source, target string) (bool, error) {
	from, err := windows.UTF16PtrFromString(source)
	if err != nil {
		return false, err
	}
	to, err := windows.UTF16PtrFromString(target)
	if err != nil {
		return false, err
	}
	err = windows.MoveFileEx(from, to, 0)
	return err == nil, err
}
