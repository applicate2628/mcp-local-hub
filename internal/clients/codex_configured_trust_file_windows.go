//go:build windows

package clients

import (
	"errors"
	"os"
	"unsafe"

	"golang.org/x/sys/windows"
)

func openCodexHomeReferent(path string) (*os.File, error) {
	name, err := windows.UTF16PtrFromString(path)
	if err != nil {
		return nil, err
	}
	// Follow the selected link using the kernel. Deny writer and delete
	// sharing while observing or reading this particular disk object.
	handle, err := windows.CreateFile(name, windows.GENERIC_READ, windows.FILE_SHARE_READ, nil, windows.OPEN_EXISTING, 0, 0)
	if err != nil {
		return nil, err
	}
	file := os.NewFile(uintptr(handle), path)
	if file == nil {
		return nil, errors.Join(ErrProjectClientInvalid, windows.CloseHandle(handle))
	}
	return file, nil
}

func statCodexHomeReferent(file *os.File) (os.FileInfo, error) {
	handle := windows.Handle(file.Fd())
	kind, err := windows.GetFileType(handle)
	if err != nil || kind != windows.FILE_TYPE_DISK {
		return nil, errors.Join(ErrProjectClientInvalid, err)
	}
	info, err := file.Stat()
	if err != nil || info.Mode().IsRegular() {
		return info, err
	}
	if info.Mode().Type() != os.ModeIrregular {
		return nil, ErrProjectClientInvalid
	}
	// FILE_ATTRIBUTE_TAG_INFO and IO_REPARSE_TAG_CLOUD(_1 ... _F) are Win32
	// definitions. Only the Cloud Files provider variant bits may vary.
	var tagInfo struct{ attributes, tag uint32 }
	err = windows.GetFileInformationByHandleEx(handle, windows.FileAttributeTagInfo, (*byte)(unsafe.Pointer(&tagInfo)), uint32(unsafe.Sizeof(tagInfo)))
	if err != nil || tagInfo.attributes&windows.FILE_ATTRIBUTE_DIRECTORY != 0 || tagInfo.tag&^uint32(0x0000f000) != 0x9000001a {
		return nil, errors.Join(ErrProjectClientInvalid, err)
	}
	return info, nil
}
