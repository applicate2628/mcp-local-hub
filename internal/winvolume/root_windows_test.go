package winvolume

import (
	"encoding/binary"
	"os"
	"testing"
	"unicode/utf16"
	"unsafe"

	"golang.org/x/sys/windows"
)

func TestWindows10WorkstationSelectsCompatibilityBeforeOpen(t *testing.T) {
	for _, c := range []struct {
		name                string
		major, minor, build uint32
		product             byte
		want                bool
	}{
		{"affected-workstation", 10, 0, 19045, workstation, true},
		{"windows11", 10, 0, 22000, workstation, false},
		{"server", 10, 0, 20348, 3, false},
		{"earlier-family", 6, 3, 9600, workstation, false},
		{"missing-version", 10, 0, 0, workstation, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			if got := windows10Workstation(c.major, c.minor, c.build, c.product); got != c.want {
				t.Fatalf("compatibility = %t, want %t", got, c.want)
			}
		})
	}
}

func TestSingleDOSDeviceRefusesAliases(t *testing.T) {
	const local = "\\Device\\HarddiskVolume8"
	for _, c := range []struct {
		name, mapping string
		want          bool
	}{
		{"direct", local + "\x00\x00", true},
		{"unterminated", local, false},
		{"subst", "\\??\\C:\\nested\x00\x00", false},
		{"remote", "\\Device\\LanmanRedirector\\share\x00\x00", false},
		{"volume-subdirectory", local + "\\nested\x00\x00", false},
		{"historical-mappings", local + "\x00\\Device\\HarddiskVolume4\x00\x00", false},
	} {
		t.Run(c.name, func(t *testing.T) {
			got, err := singleDOSDevice(utf16.Encode([]rune(c.mapping)))
			if (err == nil) != c.want || (c.want && got != local) {
				t.Fatalf("mapping accepted = %t, want %t", err == nil, c.want)
			}
		})
	}
}

func exactMountPointReply(link, device string, id []byte) []byte {
	reply := make([]byte, mountPointsHeaderSize+mountPointRecordSize)
	for i, field := range [][]byte{mountPointFixtureText(link), id, mountPointFixtureText(device)} {
		off := mountPointsHeaderSize + 8*i
		binary.LittleEndian.PutUint32(reply[off:], uint32(len(reply)))
		binary.LittleEndian.PutUint16(reply[off+4:], uint16(len(field)))
		reply = append(reply, field...)
	}
	binary.LittleEndian.PutUint32(reply[:4], uint32(len(reply)))
	binary.LittleEndian.PutUint32(reply[4:8], 1)
	return reply
}

func mountPointFixtureText(s string) []byte {
	chars := utf16.Encode([]rune(s))
	bytes := make([]byte, 2*len(chars))
	for i, c := range chars {
		binary.LittleEndian.PutUint16(bytes[2*i:], c)
	}
	return bytes
}

func TestMountPointRejectsMalformedOrAmbiguousAssignments(t *testing.T) {
	const link = "\\DosDevices\\R:"
	const device = "\\Device\\HarddiskVolume8"
	id := []byte{0x00, 0x42, 0xff}
	point, err := parseMountPoint(exactMountPointReply(link, device, id), link)
	if err != nil || !point.matches(mountPoint{device: device, uniqueID: string(id)}) {
		t.Fatalf("exact assignment was not preserved: %v", err)
	}
	if point.matches(mountPoint{device: device, uniqueID: "changed"}) ||
		point.matches(mountPoint{device: "\\Device\\HarddiskVolume9", uniqueID: string(id)}) {
		t.Fatal("different mount identities matched")
	}
	for _, c := range []struct {
		name string
		edit func([]byte) []byte
	}{
		{"truncated", func(b []byte) []byte { return b[:len(b)-1] }},
		{"multiple-rows", func(b []byte) []byte {
			binary.LittleEndian.PutUint32(b[4:8], 2)
			return b
		}},
		{"offset-wrap", func(b []byte) []byte {
			binary.LittleEndian.PutUint32(b[16:20], ^uint32(0))
			return b
		}},
		{"overlap", func(b []byte) []byte {
			copy(b[16:20], b[8:12])
			return b
		}},
		{"missing-identity", func(b []byte) []byte {
			binary.LittleEndian.PutUint16(b[20:22], 0)
			return b
		}},
		{"wrong-link", func([]byte) []byte { return exactMountPointReply("\\DosDevices\\S:", device, id) }},
		{"redirected-device", func([]byte) []byte { return exactMountPointReply(link, device+"\\nested", id) }},
	} {
		t.Run(c.name, func(t *testing.T) {
			if _, err := parseMountPoint(c.edit(exactMountPointReply(link, device, id)), link); err == nil {
				t.Fatal("invalid mount assignment was accepted")
			}
		})
	}
}

func TestMountGUIDLinkRequiresExactRoot(t *testing.T) {
	const guid = "{00000000-0000-0000-0000-000000000001}"
	good := "\\\\?\\Volume" + guid + "\\"
	got, err := mountGUIDLink(good)
	if err != nil || got != "\\??\\Volume"+guid {
		t.Fatalf("volume GUID root was not preserved: %v", err)
	}
	for _, path := range []string{good + "nested", good[:len(good)-1], "\\\\?\\Volume{invalid}\\", "R:\\"} {
		if _, err := mountGUIDLink(path); err == nil {
			t.Fatal("non-root volume path was accepted")
		}
	}
}

func TestNativeLocalDriveRoot(t *testing.T) {
	drive := os.Getenv("MCPHUB_TEST_WINVOLUME_DRIVE")
	if drive == "" {
		t.Skip("explicit normal local test drive required")
	}
	root, err := ResolveLocalDriveRoot(drive)
	if err != nil {
		t.Fatal(err)
	}
	name, err := windows.NewNTUnicodeString(root.NativePath())
	if err != nil {
		t.Fatal(err)
	}
	oa := windows.OBJECT_ATTRIBUTES{ObjectName: name, Attributes: windows.OBJ_CASE_INSENSITIVE | windows.OBJ_DONT_REPARSE}
	oa.Length = uint32(unsafe.Sizeof(oa))
	var h windows.Handle
	var status windows.IO_STATUS_BLOCK
	var allocation int64
	if err := windows.NtCreateFile(&h, windows.FILE_TRAVERSE|windows.FILE_READ_ATTRIBUTES|windows.SYNCHRONIZE,
		&oa, &status, &allocation, windows.FILE_ATTRIBUTE_NORMAL, windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE,
		windows.FILE_OPEN, windows.FILE_DIRECTORY_FILE|windows.FILE_SYNCHRONOUS_IO_NONALERT|windows.FILE_OPEN_REPARSE_POINT, 0, 0); err != nil {
		t.Fatalf("open native root: %v", err)
	}
	t.Cleanup(func() {
		if err := windows.CloseHandle(h); err != nil {
			t.Errorf("close owned root: %v", err)
		}
	})
	if err := root.VerifyHeld(h); err != nil {
		t.Fatal(err)
	}
	t.Logf("native root and assignments verified, compatibility selected=%t", NeedsLocalDriveRoot())
}
