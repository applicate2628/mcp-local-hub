package api

import (
	"encoding/binary"
	"errors"
	"path/filepath"
	"strings"
	"syscall"

	"golang.org/x/sys/windows"

	"mcp-local-hub/internal/winvolume"
)

// ResolveProjectOriginDirectory resolves the ordinary local directories of a
// client locator without following a Windows reparse point.
func ResolveProjectOriginDirectory(directory string) (string, error) {
	return walkWindowsProjectDirectory(directory, false)
}

func walkWindowsProjectDirectory(directory string, allowRegisteredAlias bool) (string, error) {
	if !filepath.IsAbs(directory) || strings.ContainsRune(directory, 0) {
		return "", errProjectBindingRoot
	}
	directory = filepath.Clean(directory)
	volume := filepath.VolumeName(directory)
	if _, err := winvolume.ResolveLocalDriveRoot(volume); err != nil {
		return "", errProjectBindingRoot
	}
	current := strings.ToLower(volume) + `\`
	relative := strings.TrimPrefix(directory[len(volume):], `\`)
	if relative == "" {
		return current, nil
	}
	// Inspect each component before visiting its children. Reparse points can
	// redirect a path from a local volume to a remote or device namespace.
	for _, name := range strings.Split(relative, `\`) {
		if !filepath.IsLocal(name) || strings.ContainsAny(name, "*?") {
			return "", errProjectBindingRoot
		}
		// Like filepath's Windows canonicalization, use the filesystem's own
		// spelling of each component. This lookup reports a final reparse
		// point's attributes without opening its target.
		namePtr, err := syscall.UTF16PtrFromString(winvolume.Win32Path(filepath.Join(current, name)))
		if err != nil {
			return "", errProjectBindingRoot
		}
		var found syscall.Win32finddata
		handle, err := syscall.FindFirstFile(namePtr, &found)
		if err != nil {
			return "", errProjectBindingRoot
		}
		if err := syscall.FindClose(handle); err != nil || found.FileAttributes&windows.FILE_ATTRIBUTE_DIRECTORY == 0 {
			return "", errProjectBindingRoot
		}
		current = filepath.Join(current, syscall.UTF16ToString(found.FileName[:]))
		if found.FileAttributes&windows.FILE_ATTRIBUTE_REPARSE_POINT != 0 {
			if !allowRegisteredAlias {
				return "", errProjectBindingRoot
			}
			current, err = directRegisteredProjectTarget(current, volume)
			if err != nil {
				return "", ErrProjectOriginAlias
			}
		}
	}
	return current, nil
}

func directRegisteredProjectTarget(path, volume string) (string, error) {
	target, relative, err := readRegisteredProjectLink(path)
	if err != nil {
		return "", err
	}
	if relative {
		if filepath.VolumeName(target) != "" || strings.HasPrefix(target, `\`) || strings.HasPrefix(target, "/") {
			return "", errProjectBindingRoot
		}
		target = filepath.Join(filepath.Dir(path), target)
	} else {
		target = strings.TrimPrefix(target, `\??\`)
	}
	if !filepath.IsAbs(target) || !strings.EqualFold(filepath.VolumeName(target), volume) {
		return "", errProjectBindingRoot
	}
	// A legacy alias can name an ordinary target on this volume. Reject any
	// further reparse point while qualifying the target.
	return ResolveProjectOriginDirectory(target)
}

// readRegisteredProjectLink opens the reparse point itself. Its substitute
// name and relative flag must come from the same native record. Readlink
// exposes the name only, and os.Readlink may open a volume-name target.
func readRegisteredProjectLink(path string) (target string, relative bool, err error) {
	name, err := windows.UTF16PtrFromString(winvolume.Win32Path(path))
	if err != nil {
		return "", false, err
	}
	handle, err := windows.CreateFile(name, 0, windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE|windows.FILE_SHARE_DELETE, nil,
		windows.OPEN_EXISTING, windows.FILE_FLAG_OPEN_REPARSE_POINT|windows.FILE_FLAG_BACKUP_SEMANTICS, 0)
	if err != nil {
		return "", false, err
	}
	defer func() { err = errors.Join(err, windows.CloseHandle(handle)) }()
	var data [windows.MAXIMUM_REPARSE_DATA_BUFFER_SIZE]byte
	var size uint32
	if err := windows.DeviceIoControl(handle, windows.FSCTL_GET_REPARSE_POINT, nil, 0, &data[0], uint32(len(data)), &size, nil); err != nil {
		return "", false, err
	}
	if size > uint32(len(data)) {
		return "", false, errProjectBindingRoot
	}
	return parseRegisteredProjectLink(data[:size])
}

func parseRegisteredProjectLink(data []byte) (string, bool, error) {
	// REPARSE_DATA_BUFFER's mount-point and symbolic-link records share the
	// substitute/print name descriptors. The symbolic link adds a flags word.
	const (
		headerSize  = 8
		nameFields  = 8
		flagsSize   = 4
		relativeBit = 1
	)
	if len(data) < headerSize {
		return "", false, errProjectBindingRoot
	}
	tag := binary.LittleEndian.Uint32(data)
	payloadLength := int(binary.LittleEndian.Uint16(data[4:]))
	if payloadLength > len(data)-headerSize || payloadLength < nameFields {
		return "", false, errProjectBindingRoot
	}
	payload := data[headerSize : headerSize+payloadLength]
	nameOffset := nameFields
	relative := false
	switch tag {
	case windows.IO_REPARSE_TAG_MOUNT_POINT:
	case windows.IO_REPARSE_TAG_SYMLINK:
		nameOffset += flagsSize
		if len(payload) < nameOffset {
			return "", false, errProjectBindingRoot
		}
		flags := binary.LittleEndian.Uint32(payload[nameFields:])
		if flags&^relativeBit != 0 {
			return "", false, errProjectBindingRoot
		}
		relative = flags&relativeBit != 0
	default:
		return "", false, errProjectBindingRoot
	}
	start := nameOffset + int(binary.LittleEndian.Uint16(payload))
	length := int(binary.LittleEndian.Uint16(payload[2:]))
	if start%2 != 0 || length%2 != 0 || length == 0 || start > len(payload) || length > len(payload)-start {
		return "", false, errProjectBindingRoot
	}
	units := make([]uint16, length/2)
	for i := range units {
		units[i] = binary.LittleEndian.Uint16(payload[start+i*2:])
		if units[i] == 0 {
			return "", false, errProjectBindingRoot
		}
	}
	return windows.UTF16ToString(units), relative, nil
}

// ResolveRegisteredProjectDirectory observes a stored path relative to an
// already qualified local origin. It can resolve a verified same-volume alias.
func ResolveRegisteredProjectDirectory(origin, registered string) (string, error) {
	if !strings.EqualFold(filepath.VolumeName(origin), filepath.VolumeName(registered)) {
		return "", errProjectBindingRoot
	}
	if rel, err := filepath.Rel(registered, origin); err == nil && filepath.IsLocal(rel) {
		return registered, nil
	}
	// Ordinary short names and verified legacy aliases can name a physical
	// ancestor. Other volumes and unsupported redirects remain unopened.
	return walkWindowsProjectDirectory(registered, true)
}
