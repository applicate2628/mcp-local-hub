//go:build windows && cst_vptr_probe

package process

import (
	"context"
	"crypto/sha256"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"
	"unicode/utf16"
	"unsafe"

	"golang.org/x/sys/windows"
)

const (
	cstD1MaxRows      = 10000
	cstD1MaxEntries   = 20000
	cstD1MaxFileBytes = int64(8 << 30)
	cstD1MaxTreeBytes = int64(16 << 30)
	cstD1MaxDepth     = 32
)

// The independent readback opens every component relative to a held directory
// and refuses reparse points before any file data read. It never copies bytes.
func cstD1OpenRoot(path string) (windows.Handle, error) {
	if !filepath.IsAbs(path) || filepath.Clean(path) != path {
		return 0, errors.New("invalid absolute audit root")
	}
	native := `\??\` + path
	if strings.HasPrefix(path, `\\`) {
		native = `\??\UNC\` + strings.TrimPrefix(path, `\\`)
	}
	name, err := windows.NewNTUnicodeString(native)
	if err != nil {
		return 0, err
	}
	attributes := &windows.OBJECT_ATTRIBUTES{ObjectName: name, Attributes: windows.OBJ_CASE_INSENSITIVE | windows.OBJ_DONT_REPARSE}
	attributes.Length = uint32(unsafe.Sizeof(*attributes))
	var status windows.IO_STATUS_BLOCK
	var allocation int64
	var handle windows.Handle
	err = windows.NtCreateFile(&handle, windows.FILE_TRAVERSE|windows.FILE_READ_DATA|windows.FILE_READ_ATTRIBUTES|windows.SYNCHRONIZE,
		attributes, &status, &allocation, windows.FILE_ATTRIBUTE_NORMAL,
		windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE|windows.FILE_SHARE_DELETE, windows.FILE_OPEN,
		windows.FILE_DIRECTORY_FILE|windows.FILE_SYNCHRONOUS_IO_NONALERT|windows.FILE_OPEN_REPARSE_POINT, 0, 0)
	return handle, err
}

func cstD1OpenRelative(parent windows.Handle, component string, directory bool) (windows.Handle, error) {
	if component == "" || component == "." || component == ".." || strings.ContainsAny(component, `\/:`) ||
		strings.HasSuffix(component, ".") || strings.HasSuffix(component, " ") {
		return 0, errors.New("invalid audit component")
	}
	name, err := windows.NewNTUnicodeString(component)
	if err != nil {
		return 0, err
	}
	attributes := &windows.OBJECT_ATTRIBUTES{RootDirectory: parent, ObjectName: name, Attributes: windows.OBJ_CASE_INSENSITIVE | windows.OBJ_DONT_REPARSE}
	attributes.Length = uint32(unsafe.Sizeof(*attributes))
	access := uint32(windows.FILE_READ_DATA | windows.FILE_READ_ATTRIBUTES | windows.SYNCHRONIZE)
	options := uint32(windows.FILE_SYNCHRONOUS_IO_NONALERT | windows.FILE_OPEN_REPARSE_POINT | windows.FILE_NON_DIRECTORY_FILE)
	if directory {
		access = windows.FILE_TRAVERSE | windows.FILE_READ_DATA | windows.FILE_READ_ATTRIBUTES | windows.SYNCHRONIZE
		options = windows.FILE_SYNCHRONOUS_IO_NONALERT | windows.FILE_OPEN_REPARSE_POINT | windows.FILE_DIRECTORY_FILE
	}
	var status windows.IO_STATUS_BLOCK
	var allocation int64
	var handle windows.Handle
	err = windows.NtCreateFile(&handle, access, attributes, &status, &allocation, windows.FILE_ATTRIBUTE_NORMAL,
		windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE|windows.FILE_SHARE_DELETE, windows.FILE_OPEN, options, 0, 0)
	return handle, err
}

func cstD1StreamNames(handle windows.Handle) ([]string, error) {
	buffer := make([]byte, 64<<10)
	if err := windows.GetFileInformationByHandleEx(handle, windows.FileStreamInfo, &buffer[0], uint32(len(buffer))); err != nil {
		return nil, fmt.Errorf("alternate stream enumeration failed or exceeded bound: %w", err)
	}
	var names []string
	for offset := 0; ; {
		if offset+24 > len(buffer) {
			return nil, errors.New("alternate stream metadata exceeds bound")
		}
		next := int(binary.LittleEndian.Uint32(buffer[offset:]))
		nameBytes := int(binary.LittleEndian.Uint32(buffer[offset+4:]))
		if nameBytes == 0 || nameBytes%2 != 0 || offset+24+nameBytes > len(buffer) {
			return nil, errors.New("alternate stream name invalid")
		}
		units := make([]uint16, nameBytes/2)
		for i := range units {
			units[i] = binary.LittleEndian.Uint16(buffer[offset+24+i*2:])
		}
		names = append(names, string(utf16.Decode(units)))
		if len(names) > 16 {
			return nil, errors.New("alternate stream count exceeds bound")
		}
		if next == 0 {
			return names, nil
		}
		if next < 24+nameBytes || offset+next <= offset {
			return nil, errors.New("alternate stream link invalid")
		}
		offset += next
	}
}

func cstD1HandleInfo(handle windows.Handle, directory bool) (windows.ByHandleFileInformation, error) {
	var info windows.ByHandleFileInformation
	if err := windows.GetFileInformationByHandle(handle, &info); err != nil {
		return info, err
	}
	if info.FileAttributes&windows.FILE_ATTRIBUTE_REPARSE_POINT != 0 {
		return info, errors.New("reparse audit object")
	}
	if (info.FileAttributes&windows.FILE_ATTRIBUTE_DIRECTORY != 0) != directory {
		return info, errors.New("audit object kind mismatch")
	}
	if info.NumberOfLinks != 1 {
		return info, errors.New("multi_link audit object")
	}
	if !directory {
		streams, err := cstD1StreamNames(handle)
		if err != nil {
			return info, err
		}
		if len(streams) != 1 || streams[0] != "::$DATA" {
			return info, fmt.Errorf("alternate_stream audit object: %v", streams)
		}
	}
	return info, nil
}

type cstD1NoFollowScan struct {
	ctx       context.Context
	rows      []cstD1ManifestRow
	entries   int
	totalSize int64
}

func (scan *cstD1NoFollowScan) file(parent windows.Handle, name, relative string) (retErr error) {
	if err := scan.ctx.Err(); err != nil {
		return err
	}
	if len(scan.rows) >= cstD1MaxRows || scan.entries >= cstD1MaxEntries {
		return errors.New("D1 audit row bound")
	}
	handle, err := cstD1OpenRelative(parent, name, false)
	if err != nil {
		return fmt.Errorf("open no-follow row %s: %w", relative, err)
	}
	defer func() { retErr = errors.Join(retErr, windows.CloseHandle(handle)) }()
	before, err := cstD1HandleInfo(handle, false)
	if err != nil {
		return fmt.Errorf("unsafe row %s: %w", relative, err)
	}
	size := int64(before.FileSizeHigh)<<32 | int64(before.FileSizeLow)
	if size < 0 || size > cstD1MaxFileBytes || scan.totalSize > cstD1MaxTreeBytes-size {
		return fmt.Errorf("D1 audit byte bound at %s", relative)
	}
	hash := sha256.New()
	buffer := make([]byte, 64<<10)
	var count int64
	for {
		if err := scan.ctx.Err(); err != nil {
			return err
		}
		var read uint32
		readErr := windows.ReadFile(handle, buffer, &read, nil)
		if read > 0 {
			count += int64(read)
			if count > size {
				return fmt.Errorf("D1 audit row grew while read: %s", relative)
			}
			_, _ = hash.Write(buffer[:read])
		}
		if readErr == windows.ERROR_HANDLE_EOF || (readErr == nil && read == 0) {
			break
		}
		if readErr != nil {
			return readErr
		}
	}
	after, err := cstD1HandleInfo(handle, false)
	if err != nil {
		return err
	}
	if count != size || before.VolumeSerialNumber != after.VolumeSerialNumber || before.FileIndexHigh != after.FileIndexHigh ||
		before.FileIndexLow != after.FileIndexLow || before.FileSizeHigh != after.FileSizeHigh || before.FileSizeLow != after.FileSizeLow ||
		before.LastWriteTime != after.LastWriteTime {
		return fmt.Errorf("D1 audit row changed while read: %s", relative)
	}
	scan.totalSize += count
	scan.rows = append(scan.rows, cstD1ManifestRow{Path: relative, Type: "regular", Stream: "::$DATA", Size: count,
		SHA256: fmt.Sprintf("%x", hash.Sum(nil)), ModifiedNS: before.LastWriteTime.Nanoseconds()})
	return nil
}

func cstD1ReadDirNames(handle windows.Handle) (_ []os.DirEntry, retErr error) {
	var duplicated windows.Handle
	if err := windows.DuplicateHandle(windows.CurrentProcess(), handle, windows.CurrentProcess(), &duplicated, 0, false, windows.DUPLICATE_SAME_ACCESS); err != nil {
		return nil, err
	}
	file := os.NewFile(uintptr(duplicated), "d1-held-directory")
	defer func() { retErr = errors.Join(retErr, file.Close()) }()
	var entries []os.DirEntry
	for {
		chunk, err := file.ReadDir(256)
		entries = append(entries, chunk...)
		if len(entries) > cstD1MaxEntries {
			return nil, errors.New("D1 directory entry bound")
		}
		if err == io.EOF {
			return entries, nil
		}
		if err != nil {
			return nil, err
		}
	}
}

func (scan *cstD1NoFollowScan) directory(handle windows.Handle, relative string, depth int) error {
	if depth > cstD1MaxDepth {
		return errors.New("D1 audit directory depth bound")
	}
	entries, err := cstD1ReadDirNames(handle)
	if err != nil {
		return err
	}
	for _, entry := range entries {
		if err := scan.ctx.Err(); err != nil {
			return err
		}
		scan.entries++
		if scan.entries > cstD1MaxEntries {
			return errors.New("D1 audit entry bound")
		}
		name := entry.Name()
		if name == "" || name == "." || name == ".." || strings.ContainsAny(name, `\/:`) ||
			strings.HasSuffix(name, ".") || strings.HasSuffix(name, " ") {
			return errors.New("unsafe D1 directory entry name")
		}
		childRelative := relative + "/" + name
		if entry.IsDir() {
			child, err := cstD1OpenRelative(handle, name, true)
			if err != nil {
				return err
			}
			if _, err := cstD1HandleInfo(child, true); err != nil {
				return errors.Join(err, windows.CloseHandle(child))
			}
			walkErr := scan.directory(child, childRelative, depth+1)
			if closeErr := windows.CloseHandle(child); closeErr != nil || walkErr != nil {
				return errors.Join(walkErr, closeErr)
			}
		} else if err := scan.file(handle, name, childRelative); err != nil {
			return err
		}
	}
	return nil
}

func cstD1NoFollowBundle(project string, exactCopy bool) (out cstD1Manifest, retErr error) {
	if !filepath.IsAbs(project) || filepath.Clean(project) != project || !strings.EqualFold(filepath.Ext(project), ".cst") {
		return out, errors.New("invalid D1 project path")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	root, err := cstD1OpenRoot(filepath.Dir(project))
	if err != nil {
		return out, err
	}
	defer func() {
		if closeErr := windows.CloseHandle(root); closeErr != nil {
			out = cstD1Manifest{}
			retErr = errors.Join(retErr, closeErr)
		}
	}()
	if _, err := cstD1HandleInfo(root, true); err != nil {
		return out, err
	}
	stem := strings.TrimSuffix(filepath.Base(project), filepath.Ext(project))
	if exactCopy {
		entries, err := cstD1ReadDirNames(root)
		if err != nil {
			return out, err
		}
		if len(entries) != 2 {
			return out, errors.New("D1 copied root has unexpected entries")
		}
		seen := map[string]bool{}
		for _, entry := range entries {
			seen[entry.Name()] = true
		}
		if !seen[filepath.Base(project)] || !seen[stem] {
			return out, errors.New("D1 copied root has unexpected names")
		}
	}
	scan := &cstD1NoFollowScan{ctx: ctx}
	if err := scan.file(root, filepath.Base(project), filepath.Base(project)); err != nil {
		return out, err
	}
	stemHandle, err := cstD1OpenRelative(root, stem, true)
	if err != nil {
		return out, err
	}
	defer func() { retErr = errors.Join(retErr, windows.CloseHandle(stemHandle)) }()
	if _, err := cstD1HandleInfo(stemHandle, true); err != nil {
		return out, err
	}
	if exactCopy {
		entries, err := cstD1ReadDirNames(stemHandle)
		if err != nil || len(entries) != 1 || entries[0].Name() != "Result" || !entries[0].IsDir() {
			return out, fmt.Errorf("D1 copied project tree has unexpected entries: %w", err)
		}
	}
	result, err := cstD1OpenRelative(stemHandle, "Result", true)
	if err != nil {
		return out, err
	}
	defer func() { retErr = errors.Join(retErr, windows.CloseHandle(result)) }()
	if _, err := cstD1HandleInfo(result, true); err != nil {
		return out, err
	}
	if err := scan.directory(result, stem+"/Result", 2); err != nil {
		return out, err
	}
	sort.Slice(scan.rows, func(i, j int) bool { return scan.rows[i].Path < scan.rows[j].Path })
	aggregate := sha256.New()
	for _, row := range scan.rows {
		fmt.Fprintf(aggregate, "%s\x00%s\x00%s\x00%d\x00%s\x00%d\n", row.Path, row.Type, row.Stream, row.Size, row.SHA256, row.ModifiedNS)
	}
	out = cstD1Manifest{Rows: scan.rows, AggregateSHA256: fmt.Sprintf("%x", aggregate.Sum(nil))}
	return out, nil
}
