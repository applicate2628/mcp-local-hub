package winvolume

import (
	"encoding/binary"
	"errors"
	"fmt"
	"strings"
	"sync"
	"unicode/utf16"
	"unsafe"

	"golang.org/x/sys/windows"
)

const (
	workstation         = 1 // VER_NT_WORKSTATION
	firstWindows10Build = 10240
	firstWindows11Build = 22000
	volumeNameGUID      = 1 // VOLUME_NAME_GUID
	volumeNameNT        = 2 // VOLUME_NAME_NT
)

var needsLocalDriveRoot = sync.OnceValue(func() bool {
	v := windows.RtlGetVersion()
	return windows10Workstation(v.MajorVersion, v.MinorVersion, v.BuildNumber, v.ProductType)
})

// NeedsLocalDriveRoot selects the Windows 10 workstation compatibility path
// before the caller opens any root.
func NeedsLocalDriveRoot() bool { return needsLocalDriveRoot() }

func windows10Workstation(major, minor, build uint32, product byte) bool {
	return major == 10 && minor == 0 && product == workstation &&
		build >= firstWindows10Build && build < firstWindows11Build
}

// LocalDriveRoot binds a caller's drive letter to a system volume assignment.
// The caller owns and closes any drive-root handle it opens.
type LocalDriveRoot struct {
	drive string
	point mountPoint
}

// ResolveLocalDriveRoot checks the current DOS mapping against the system
// Mount Manager's exact drive-letter assignment.
func ResolveLocalDriveRoot(drive string) (LocalDriveRoot, error) {
	if len(drive) != 2 || drive[1] != ':' || !asciiDriveLetter(drive[0]) {
		return LocalDriveRoot{}, errors.New("expected one local drive letter")
	}
	drive = strings.ToUpper(drive)
	var point mountPoint
	err := withMountManager(func(manager windows.Handle) error {
		var err error
		point, err = currentDriveMount(manager, drive)
		return err
	})
	if err != nil {
		return LocalDriveRoot{}, err
	}
	return LocalDriveRoot{drive: drive, point: point}, nil
}

// NativePath is the exact NT object name for the bound root directory.
func (r LocalDriveRoot) NativePath() string {
	if r.point.device == "" {
		return ""
	}
	return r.point.device + "\\"
}

// VerifyHeld verifies the root already retained by the caller, then rechecks
// the drive-letter and volume GUID assignments against the resolved identity.
func (r LocalDriveRoot) VerifyHeld(h windows.Handle) error {
	if r.drive == "" || r.point.device == "" || r.point.uniqueID == "" || h == 0 || h == windows.InvalidHandle {
		return errors.New("resolved drive and retained root handle required")
	}
	var info windows.ByHandleFileInformation
	if err := windows.GetFileInformationByHandle(h, &info); err != nil {
		return fmt.Errorf("inspect retained volume root: %w", err)
	}
	if info.FileAttributes&windows.FILE_ATTRIBUTE_DIRECTORY == 0 ||
		info.FileAttributes&windows.FILE_ATTRIBUTE_REPARSE_POINT != 0 {
		return errors.New("retained volume root is not an ordinary directory")
	}
	ntPath, err := finalRootPath(h, volumeNameNT)
	if err != nil {
		return fmt.Errorf("query retained NT root name: %w", err)
	}
	if !strings.EqualFold(ntPath, r.NativePath()) {
		return errors.New("retained directory differs from the bound NT volume root")
	}
	guidPath, err := finalRootPath(h, volumeNameGUID)
	if err != nil {
		return fmt.Errorf("query retained volume GUID root: %w", err)
	}
	guidLink, err := mountGUIDLink(guidPath)
	if err != nil {
		return err
	}
	return withMountManager(func(manager windows.Handle) error {
		guid, err := queryMountPoint(manager, guidLink)
		if err != nil {
			return fmt.Errorf("query retained volume GUID assignment: %w", err)
		}
		if !r.point.matches(guid) {
			return errors.New("retained volume GUID differs from the drive assignment")
		}
		current, err := currentDriveMount(manager, r.drive)
		if err != nil {
			return err
		}
		if !r.point.matches(current) {
			return errors.New("drive assignment changed during root acquisition")
		}
		return nil
	})
}

func asciiDriveLetter(c byte) bool {
	return ('A' <= c && c <= 'Z') || ('a' <= c && c <= 'z')
}

func currentDriveMount(manager windows.Handle, drive string) (mountPoint, error) {
	point, err := queryMountPoint(manager, "\\DosDevices\\"+drive)
	if err != nil {
		return mountPoint{}, fmt.Errorf("query system drive assignment: %w", err)
	}
	target, err := queryDOSDrive(drive)
	if err != nil {
		return mountPoint{}, fmt.Errorf("query current drive mapping: %w", err)
	}
	if !strings.EqualFold(target, point.device) {
		return mountPoint{}, errors.New("current and system drive mappings differ")
	}
	return point, nil
}

func queryDOSDrive(drive string) (string, error) {
	name, err := windows.UTF16PtrFromString(drive)
	if err != nil {
		return "", err
	}
	// A supported direct device name is short. Overlong or historical
	// mappings are refused without interpreting them as another path type.
	var path [128]uint16
	n, err := windows.QueryDosDevice(name, &path[0], uint32(len(path)))
	if err != nil {
		return "", err
	}
	if n == 0 || n > uint32(len(path)) {
		return "", errors.New("invalid drive mapping length")
	}
	return singleDOSDevice(path[:n])
}

func singleDOSDevice(path []uint16) (string, error) {
	for i, char := range path {
		if char != 0 {
			continue
		}
		// QueryDosDevice returns a MULTI_SZ. Only a single target is
		// supported, and no nonzero units can follow its terminator.
		for _, tail := range path[i+1:] {
			if tail != 0 {
				return "", errors.New("drive has more than one DOS mapping")
			}
		}
		target := string(utf16.Decode(path[:i]))
		if supportedLocalDevice(target) {
			return target, nil
		}
		break
	}
	return "", errors.New("drive is not mapped directly to a supported local disk volume")
}

func supportedLocalDevice(path string) bool {
	const prefix = "\\Device\\HarddiskVolume"
	if len(path) <= len(prefix) || !strings.EqualFold(path[:len(prefix)], prefix) {
		return false
	}
	for _, c := range path[len(prefix):] {
		if c < '0' || c > '9' {
			return false
		}
	}
	return true
}

func finalRootPath(h windows.Handle, flags uint32) (string, error) {
	// The accepted normal forms are a native disk-volume name or a volume GUID.
	var path [128]uint16
	n, err := windows.GetFinalPathNameByHandle(h, &path[0], uint32(len(path)), flags)
	if err != nil {
		return "", err
	}
	if n == 0 || n >= uint32(len(path)) || path[n] != 0 {
		return "", errors.New("retained root name missing or too long")
	}
	return string(utf16.Decode(path[:n])), nil
}

func mountGUIDLink(path string) (string, error) {
	const prefix = "\\\\?\\Volume"
	const guidLength = len("{00000000-0000-0000-0000-000000000000}")
	if len(path) != len(prefix)+guidLength+1 || !strings.EqualFold(path[:len(prefix)], prefix) ||
		path[len(path)-1] != '\\' {
		return "", errors.New("retained directory is not an exact volume GUID root")
	}
	guid := path[len(prefix) : len(path)-1]
	if guid[0] != '{' || guid[len(guid)-1] != '}' {
		return "", errors.New("retained volume GUID has an invalid form")
	}
	if _, err := windows.GUIDFromString(guid); err != nil {
		return "", fmt.Errorf("invalid retained volume GUID: %w", err)
	}
	return "\\??\\Volume" + guid, nil
}

const (
	mountManagerDevice      = "\\Device\\MountPointManager"
	mountManagerQueryPoints = uint32('m')<<16 | 2<<2 // METHOD_BUFFERED, FILE_ANY_ACCESS

	mountPointsHeaderSize = 8
	mountPointRecordSize  = 24
	// One exact symbolic-link result contains one record and three USHORT
	// byte-length payloads, each allowing alignment to a UTF-16 boundary.
	maxExactMountPointReply = mountPointsHeaderSize + mountPointRecordSize + 3*(1<<16)
)

type mountPoint struct {
	device   string
	uniqueID string
}

func (p mountPoint) matches(other mountPoint) bool {
	return p.uniqueID != "" && p.uniqueID == other.uniqueID && strings.EqualFold(p.device, other.device)
}

func withMountManager(use func(windows.Handle) error) (retErr error) {
	name, err := windows.NewNTUnicodeString(mountManagerDevice)
	if err != nil {
		return err
	}
	oa := windows.OBJECT_ATTRIBUTES{
		ObjectName: name,
		Attributes: windows.OBJ_CASE_INSENSITIVE | windows.OBJ_DONT_REPARSE,
	}
	oa.Length = uint32(unsafe.Sizeof(oa))
	var h windows.Handle
	var iosb windows.IO_STATUS_BLOCK
	var allocation int64
	err = windows.NtCreateFile(&h, windows.SYNCHRONIZE, &oa, &iosb, &allocation, windows.FILE_ATTRIBUTE_NORMAL,
		windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE, windows.FILE_OPEN,
		windows.FILE_NON_DIRECTORY_FILE|windows.FILE_SYNCHRONOUS_IO_NONALERT|windows.FILE_OPEN_REPARSE_POINT, 0, 0)
	if err != nil {
		return fmt.Errorf("open native Mount Manager device: %w", err)
	}
	if h == 0 || h == windows.InvalidHandle {
		return errors.New("Mount Manager returned no handle")
	}
	defer func() {
		if closeErr := windows.CloseHandle(h); closeErr != nil {
			retErr = errors.Join(retErr, fmt.Errorf("close Mount Manager device: %w", closeErr))
		}
	}()
	return use(h)
}

func queryMountPoint(h windows.Handle, link string) (mountPoint, error) {
	name, err := windows.UTF16FromString(link)
	if err != nil {
		return mountPoint{}, err
	}
	name = name[:len(name)-1]
	input := make([]byte, mountPointRecordSize+2*len(name))
	binary.LittleEndian.PutUint32(input[0:4], mountPointRecordSize)
	binary.LittleEndian.PutUint16(input[4:6], uint16(2*len(name)))
	for i, c := range name {
		binary.LittleEndian.PutUint16(input[mountPointRecordSize+2*i:], c)
	}

	var output [512]byte
	reply := output[:]
	var returned uint32
	query := func() error {
		return windows.DeviceIoControl(h, mountManagerQueryPoints, &input[0], uint32(len(input)),
			&reply[0], uint32(len(reply)), &returned, nil)
	}
	err = query()
	if errors.Is(err, windows.ERROR_MORE_DATA) {
		if returned < mountPointsHeaderSize || returned > uint32(len(reply)) {
			return mountPoint{}, errors.New("Mount Manager did not return a complete size header")
		}
		size := binary.LittleEndian.Uint32(reply[:4])
		if size <= uint32(len(reply)) || size > maxExactMountPointReply || binary.LittleEndian.Uint32(reply[4:8]) != 1 {
			return mountPoint{}, errors.New("Mount Manager requested an invalid exact-match buffer")
		}
		reply = make([]byte, size)
		returned = 0
		err = query()
	}
	if err != nil {
		return mountPoint{}, err
	}
	if returned > uint32(len(reply)) {
		return mountPoint{}, errors.New("Mount Manager response exceeds its buffer")
	}
	return parseMountPoint(reply[:returned], link)
}

func parseMountPoint(reply []byte, link string) (mountPoint, error) {
	const payload = mountPointsHeaderSize + mountPointRecordSize
	if len(reply) < payload || len(reply) > maxExactMountPointReply ||
		binary.LittleEndian.Uint32(reply[:4]) != uint32(len(reply)) ||
		binary.LittleEndian.Uint32(reply[4:8]) != 1 {
		return mountPoint{}, errors.New("Mount Manager did not return one exact assignment")
	}

	type span struct{ start, end uint32 }
	var fields [3]span
	for i := range fields {
		off := mountPointsHeaderSize + 8*i
		start := binary.LittleEndian.Uint32(reply[off:])
		length := uint32(binary.LittleEndian.Uint16(reply[off+4:]))
		size := uint32(len(reply))
		if start < payload || start > size || length == 0 || length > size-start {
			return mountPoint{}, errors.New("invalid Mount Manager assignment field range")
		}
		for _, previous := range fields[:i] {
			if start < previous.end && previous.start < start+length {
				return mountPoint{}, errors.New("overlapping Mount Manager assignment fields")
			}
		}
		fields[i] = span{start, start + length}
	}
	linkBytes := reply[fields[0].start:fields[0].end]
	deviceBytes := reply[fields[2].start:fields[2].end]
	if !strings.EqualFold(mountPointText(linkBytes), link) {
		return mountPoint{}, errors.New("Mount Manager assignment names a different link")
	}
	device := mountPointText(deviceBytes)
	if !supportedLocalDevice(device) {
		return mountPoint{}, errors.New("Mount Manager assignment is not a direct local disk volume")
	}
	return mountPoint{device: device, uniqueID: string(reply[fields[1].start:fields[1].end])}, nil
}

func mountPointText(raw []byte) string {
	if len(raw)%2 != 0 {
		return ""
	}
	chars := make([]uint16, len(raw)/2)
	for i := range chars {
		chars[i] = binary.LittleEndian.Uint16(raw[2*i:])
		if chars[i] == 0 {
			return ""
		}
	}
	return string(utf16.Decode(chars))
}
