//go:build windows

package process

import (
	"errors"
	"fmt"
	"strconv"
	"strings"
	"unsafe"

	"golang.org/x/sys/windows"
)

// QueryWindowsIdentityIntegrityRID reads the mandatory label from a borrowed
// token handle. The caller owns the token and its lifetime.
func QueryWindowsIdentityIntegrityRID(token windows.Token) (uint32, error) {
	var needed uint32
	if err := windows.GetTokenInformation(token, windows.TokenIntegrityLevel, nil, 0, &needed); err != nil && err != windows.ERROR_INSUFFICIENT_BUFFER {
		return 0, fmt.Errorf("size Windows token integrity label: %w", err)
	}
	labelSize := uint32(unsafe.Sizeof(windows.Tokenmandatorylabel{}))
	if needed < labelSize {
		return 0, errors.New("Windows token integrity label size is invalid")
	}
	buf := make([]byte, needed)
	if err := windows.GetTokenInformation(token, windows.TokenIntegrityLevel, &buf[0], uint32(len(buf)), &needed); err != nil {
		return 0, fmt.Errorf("query Windows token integrity label: %w", err)
	}
	if needed < labelSize || needed > uint32(len(buf)) {
		return 0, errors.New("Windows token integrity label length is invalid")
	}
	label := (*windows.Tokenmandatorylabel)(unsafe.Pointer(&buf[0]))
	if label.Label.Sid == nil {
		return 0, errors.New("Windows token integrity SID is missing")
	}

	// Windows supplies canonical SID text without returning pointers into the
	// Go-owned token buffer through Win32's SID sub-authority accessors.
	var sidText *uint16
	if err := windows.ConvertSidToStringSid(label.Label.Sid, &sidText); err != nil {
		return 0, fmt.Errorf("convert Windows token integrity SID: %w", err)
	}
	if sidText == nil {
		return 0, errors.New("Windows token integrity SID conversion returned no text")
	}
	text := windows.UTF16PtrToString(sidText)
	if _, err := windows.LocalFree(windows.Handle(unsafe.Pointer(sidText))); err != nil {
		return 0, fmt.Errorf("free Windows token integrity SID text: %w", err)
	}
	return windowsIntegrityRIDFromSIDText(text)
}

func windowsIntegrityRIDFromSIDText(text string) (uint32, error) {
	const mandatoryLabelPrefix = "S-1-16-"
	digits, found := strings.CutPrefix(text, mandatoryLabelPrefix)
	if !found {
		return 0, errors.New("Windows token integrity SID has an invalid label authority")
	}
	rid, err := strconv.ParseUint(digits, 10, 32)
	if err != nil || strconv.FormatUint(rid, 10) != digits {
		return 0, errors.New("Windows token integrity SID has an invalid RID")
	}
	return uint32(rid), nil
}
