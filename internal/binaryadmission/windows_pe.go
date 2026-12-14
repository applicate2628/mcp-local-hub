// Package binaryadmission owns admission of Windows product binaries before
// any build, install, staging, promotion, scheduler, or supervisor mutation.
// It is intentionally host-neutral so Linux release jobs can inspect Windows
// PE artifacts without executing them or importing debug/pe.
package binaryadmission

import (
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"
)

const (
	WindowsGUISubsystem       uint16 = 2
	WindowsCUISubsystem       uint16 = 3
	WindowsPEFormatErrorID           = "E_WINDOWS_PE_FORMAT"
	WindowsPESubsystemErrorID        = "E_WINDOWS_PE_SUBSYSTEM"
	WindowsProductPairErrorID        = "E_WINDOWS_PRODUCT_PAIR_INCOMPLETE"

	maxWindowsPEHeaderOffset   = 1 << 20
	windowsPEMaxSingleRead     = 94
	windowsPEDLLCharacteristic = 0x2000
)

// WindowsArtifactRole names one exact Windows product-artifact identity.
// The role is part of persisted identity; subsystem inference is validation,
// never a replacement for an explicit role. CLI and windowless remain legacy
// pair roles, while product names the single-executable design.
type WindowsArtifactRole string

const (
	WindowsArtifactRoleCLI        WindowsArtifactRole = "cli"
	WindowsArtifactRoleWindowless WindowsArtifactRole = "windowless"
	WindowsArtifactRoleProduct    WindowsArtifactRole = "product"
	// A Go-test publisher is never an ordinary Product or canonical entry.
	WindowsArtifactRoleIntegrationPublisher WindowsArtifactRole = "integration-publisher"
)

// WindowsArtifact binds product metadata and exact bytes to one explicit role.
type WindowsArtifact struct {
	Path      string              `json:"-"`
	Role      WindowsArtifactRole `json:"role"`
	Version   string              `json:"version,omitempty"`
	Commit    string              `json:"commit,omitempty"`
	BuildDate string              `json:"build_date,omitempty"`
	SHA256    string              `json:"sha256"`
	Machine   uint16              `json:"-"`
	Subsystem uint16              `json:"-"`
}

// WindowsProductPair is the admitted role-keyed Windows product identity.
type WindowsProductPair struct {
	CLI        WindowsArtifact `json:"cli"`
	Windowless WindowsArtifact `json:"windowless"`
}

type Error struct {
	ID          string
	Path        string
	Expected    uint16
	ExpectedAny []uint16
	Actual      uint16
	Cause       error
}

func (e *Error) Error() string {
	if e.ID == WindowsPESubsystemErrorID {
		if len(e.ExpectedAny) > 0 {
			return fmt.Sprintf("%s: %s: expected one of %v, actual %d", e.ID, e.Path, e.ExpectedAny, e.Actual)
		}
		return fmt.Sprintf("%s: %s: expected %d, actual %d", e.ID, e.Path, e.Expected, e.Actual)
	}
	return fmt.Sprintf("%s: %s: %v", e.ID, e.Path, e.Cause)
}

func (e *Error) Unwrap() error     { return e.Cause }
func (e *Error) FailureID() string { return e.ID }

// AdmitWindowsGUI validates path without executing it and admits only a
// regular PE32 or PE32+ image whose Subsystem is WINDOWS_GUI (2).
func AdmitWindowsGUI(path string) error {
	subsystem, err := readWindowsPESubsystemFile(path)
	if err != nil {
		return err
	}
	if subsystem != WindowsGUISubsystem {
		return &Error{ID: WindowsPESubsystemErrorID, Path: path, Expected: WindowsGUISubsystem, Actual: subsystem}
	}
	return nil
}

// ValidateWindowsNativeImage admits a regular PE32 or PE32+ process image
// without executing it. It is generic: no product role, VERSIONINFO, hash, or
// filename policy is imposed. DLL images are rejected because they are not
// launchable process roots.
func ValidateWindowsNativeImage(path string) error {
	if _, err := readWindowsPESubsystemFile(path); err != nil {
		return err
	}
	characteristics, err := readWindowsPECharacteristicsFile(path)
	if err != nil {
		return err
	}
	if characteristics&windowsPEDLLCharacteristic != 0 {
		return formatError(path, fmt.Errorf("PE image is a DLL"))
	}
	return nil
}

// AdmitWindowsRole validates one exact Windows artifact role and returns its
// parsed identity and SHA-256 without executing the image.
func AdmitWindowsRole(artifact WindowsArtifact) (WindowsArtifact, error) {
	return admitWindowsRole(artifact, os.Open)
}

// AdmitWindowsRuntimeProduct admits the selected runtime Product with a
// read handle compatible with the retained Windows upgrade owner.
func AdmitWindowsRuntimeProduct(path string) (WindowsArtifact, error) {
	return admitWindowsRole(WindowsArtifact{Path: path, Role: WindowsArtifactRoleProduct}, openWindowsRuntimeProduct)
}

func admitWindowsRole(artifact WindowsArtifact, open func(string) (*os.File, error)) (WindowsArtifact, error) {
	expected := uint16(0)
	switch artifact.Role {
	case WindowsArtifactRoleCLI:
		expected = WindowsCUISubsystem
	case WindowsArtifactRoleWindowless, WindowsArtifactRoleProduct:
		expected = WindowsGUISubsystem
	default:
		return WindowsArtifact{}, fmt.Errorf("%s: %s: invalid artifact role %q", WindowsProductPairErrorID, artifact.Path, artifact.Role)
	}
	f, err := open(artifact.Path)
	if err != nil {
		return WindowsArtifact{}, formatError(artifact.Path, err)
	}
	admitted, err := readWindowsRoleFile(artifact, expected, f)
	closeErr := f.Close()
	if err != nil {
		return WindowsArtifact{}, err
	}
	if closeErr != nil {
		return WindowsArtifact{}, formatError(artifact.Path, closeErr)
	}
	if artifact.SHA256 != "" && !strings.EqualFold(artifact.SHA256, admitted.SHA256) {
		return WindowsArtifact{}, fmt.Errorf("%s: %s: SHA-256 mismatch", WindowsProductPairErrorID, artifact.Path)
	}
	return admitted, nil
}

func readWindowsRoleFile(artifact WindowsArtifact, expected uint16, f *os.File) (WindowsArtifact, error) {
	info, err := f.Stat()
	if err != nil {
		return WindowsArtifact{}, formatError(artifact.Path, err)
	}
	if !info.Mode().IsRegular() {
		return WindowsArtifact{}, formatError(artifact.Path, fmt.Errorf("not a regular file"))
	}
	header, err := readWindowsPEHeader(f, info.Size())
	if err != nil {
		return WindowsArtifact{}, formatError(artifact.Path, err)
	}
	if header.characteristics&windowsPEDLLCharacteristic != 0 {
		return WindowsArtifact{}, formatError(artifact.Path, fmt.Errorf("PE image is a DLL"))
	}
	if header.subsystem != expected {
		return WindowsArtifact{}, &Error{ID: WindowsPESubsystemErrorID, Path: artifact.Path, Expected: expected, Actual: header.subsystem}
	}
	identity, err := readWindowsBuildIdentityAt(f, info.Size())
	if err != nil {
		return WindowsArtifact{}, fmt.Errorf("%s: %s: VERSIONINFO: %w", WindowsProductPairErrorID, artifact.Path, err)
	}
	if identity.Role != artifact.Role {
		return WindowsArtifact{}, fmt.Errorf("%s: %s: VERSIONINFO role %q disagrees with expected role %q", WindowsProductPairErrorID, artifact.Path, identity.Role, artifact.Role)
	}
	digest, err := hashWindowsRoleFile(f, info.Size())
	if err != nil {
		return WindowsArtifact{}, formatError(artifact.Path, err)
	}
	artifact.Version = identity.Version
	artifact.Commit = identity.Commit
	artifact.BuildDate = identity.BuildDate
	artifact.SHA256 = digest
	artifact.Machine = header.machine
	artifact.Subsystem = header.subsystem
	return artifact, nil
}

// The PE readers above use ReaderAt, leaving the newly opened file at zero.
// Reading to EOF receives the whole file and detects a stale stat extent.
func hashWindowsRoleFile(f *os.File, size int64) (string, error) {
	h := sha256.New()
	n, err := io.Copy(h, f)
	if err != nil {
		return "", err
	}
	if n != size {
		return "", fmt.Errorf("file size changed during admission: expected %d bytes, read %d", size, n)
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

// AdmitWindowsProductPair requires the canonical CLI CUI role and the
// companion windowless GUI role to carry identical, non-empty build metadata.
// Both hashes are computed from the files read during this call.
func AdmitWindowsProductPair(cli, windowless WindowsArtifact) (WindowsProductPair, error) {
	if cli.Role != WindowsArtifactRoleCLI || windowless.Role != WindowsArtifactRoleWindowless {
		return WindowsProductPair{}, fmt.Errorf("%s: expected roles %q and %q, got %q and %q", WindowsProductPairErrorID, WindowsArtifactRoleCLI, WindowsArtifactRoleWindowless, cli.Role, windowless.Role)
	}
	admittedCLI, err := AdmitWindowsRole(cli)
	if err != nil {
		return WindowsProductPair{}, fmt.Errorf("%s: cli: %w", WindowsProductPairErrorID, err)
	}
	admittedWindowless, err := AdmitWindowsRole(windowless)
	if err != nil {
		return WindowsProductPair{}, fmt.Errorf("%s: windowless: %w", WindowsProductPairErrorID, err)
	}
	if admittedCLI.Version != admittedWindowless.Version || admittedCLI.Commit != admittedWindowless.Commit || admittedCLI.BuildDate != admittedWindowless.BuildDate {
		return WindowsProductPair{}, fmt.Errorf("%s: artifact-derived identity differs between roles", WindowsProductPairErrorID)
	}
	if admittedCLI.Machine != admittedWindowless.Machine {
		return WindowsProductPair{}, fmt.Errorf("%s: COFF machine differs between roles: cli %#x, windowless %#x", WindowsProductPairErrorID, admittedCLI.Machine, admittedWindowless.Machine)
	}
	return WindowsProductPair{CLI: admittedCLI, Windowless: admittedWindowless}, nil
}

// AdmitWindowsUpgradePrior validates a retained canonical binary without
// executing it. Historical product binaries may use either WINDOWS_GUI (2)
// or WINDOWS_CUI (3); all other subsystem values and malformed PE images are
// rejected.
func AdmitWindowsUpgradePrior(path string) (err error) {
	file, err := os.Open(path)
	if err != nil {
		return formatError(path, err)
	}
	defer func() {
		if closeErr := file.Close(); closeErr != nil {
			err = errors.Join(err, formatError(path, closeErr))
		}
	}()
	info, err := file.Stat()
	if err != nil {
		return formatError(path, err)
	}
	if !info.Mode().IsRegular() {
		return formatError(path, fmt.Errorf("not a regular file"))
	}
	return admitWindowsUpgradePriorAt(path, file, info.Size())
}

func admitWindowsUpgradePriorAt(path string, file io.ReaderAt, size int64) error {
	subsystem, err := ReadWindowsPESubsystem(file, size)
	if err != nil {
		return formatError(path, err)
	}
	if subsystem != WindowsGUISubsystem && subsystem != WindowsCUISubsystem {
		return &Error{
			ID:          WindowsPESubsystemErrorID,
			Path:        path,
			ExpectedAny: []uint16{WindowsGUISubsystem, WindowsCUISubsystem},
			Actual:      subsystem,
		}
	}
	// Preserve historical unmarked PE admission, but never reinterpret a
	// recognized integration publisher as a retained canonical Product.
	identity, err := readWindowsBuildIdentityAt(file, size)
	var readFailure windowsVersionResourceReadError
	if errors.As(err, &readFailure) {
		return formatError(path, err)
	}
	if err == nil && identity.Role == WindowsArtifactRoleIntegrationPublisher {
		return fmt.Errorf("PUBLISHER_IMAGE_PURPOSE_MISMATCH: integration publisher is not a canonical prior")
	}
	return nil
}

func readWindowsPESubsystemFile(path string) (uint16, error) {
	header, err := readWindowsPEHeaderFile(path)
	if err != nil {
		return 0, err
	}
	return header.subsystem, nil
}

func readWindowsPEHeaderFile(path string) (windowsPEHeader, error) {
	f, err := os.Open(path)
	if err != nil {
		return windowsPEHeader{}, formatError(path, err)
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return windowsPEHeader{}, formatError(path, err)
	}
	if !info.Mode().IsRegular() {
		return windowsPEHeader{}, formatError(path, fmt.Errorf("not a regular file"))
	}
	header, err := readWindowsPEHeader(f, info.Size())
	if err != nil {
		return windowsPEHeader{}, formatError(path, err)
	}
	return header, nil
}

func readWindowsPECharacteristicsFile(path string) (uint16, error) {
	f, err := os.Open(path)
	if err != nil {
		return 0, formatError(path, err)
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil || !info.Mode().IsRegular() {
		if err == nil {
			err = fmt.Errorf("not a regular file")
		}
		return 0, formatError(path, err)
	}
	var dos [64]byte
	if _, err := f.ReadAt(dos[:], 0); err != nil || string(dos[:2]) != "MZ" {
		if err == nil {
			err = fmt.Errorf("missing MZ signature")
		}
		return 0, formatError(path, err)
	}
	off := int64(binary.LittleEndian.Uint32(dos[0x3c:0x40]))
	if off < 64 || off > maxWindowsPEHeaderOffset || off > info.Size()-24 {
		return 0, formatError(path, fmt.Errorf("invalid PE header offset %d", off))
	}
	var coff [24]byte
	if _, err := f.ReadAt(coff[:], off); err != nil || string(coff[:4]) != "PE\x00\x00" {
		if err == nil {
			err = fmt.Errorf("missing PE signature")
		}
		return 0, formatError(path, err)
	}
	return binary.LittleEndian.Uint16(coff[22:24]), nil
}

func formatError(path string, err error) error {
	return &Error{ID: WindowsPEFormatErrorID, Path: path, Cause: err}
}

type windowsPEHeader struct {
	machine         uint16
	subsystem       uint16
	characteristics uint16
}

// ReadWindowsPESubsystem performs exactly two bounded random-access reads. It
// accepts only the PE32 and PE32+ optional-header shapes and never allocates
// from, maps, or executes candidate-controlled offsets.
func ReadWindowsPESubsystem(r io.ReaderAt, size int64) (uint16, error) {
	header, err := readWindowsPEHeader(r, size)
	if err != nil {
		return 0, err
	}
	return header.subsystem, nil
}

func readWindowsPEHeader(r io.ReaderAt, size int64) (windowsPEHeader, error) {
	if r == nil {
		return windowsPEHeader{}, fmt.Errorf("nil reader")
	}
	var dos [64]byte
	if size < int64(len(dos)) {
		return windowsPEHeader{}, fmt.Errorf("truncated DOS header: size %d", size)
	}
	if _, err := r.ReadAt(dos[:], 0); err != nil {
		return windowsPEHeader{}, fmt.Errorf("read DOS header: %w", err)
	}
	if dos[0] != 'M' || dos[1] != 'Z' {
		return windowsPEHeader{}, fmt.Errorf("missing MZ signature")
	}
	peOffset := int64(binary.LittleEndian.Uint32(dos[0x3c:0x40]))
	const bytesThroughSubsystem = 24 + 70
	if peOffset < int64(len(dos)) || peOffset > maxWindowsPEHeaderOffset ||
		peOffset > size-bytesThroughSubsystem {
		return windowsPEHeader{}, fmt.Errorf("invalid PE header offset %d for size %d", peOffset, size)
	}
	var header [bytesThroughSubsystem]byte
	if _, err := r.ReadAt(header[:], peOffset); err != nil {
		return windowsPEHeader{}, fmt.Errorf("read PE header: %w", err)
	}
	if string(header[:4]) != "PE\x00\x00" {
		return windowsPEHeader{}, fmt.Errorf("missing PE signature")
	}
	optionalSize := binary.LittleEndian.Uint16(header[20:22])
	if optionalSize < 70 {
		return windowsPEHeader{}, fmt.Errorf("optional header too small: %d", optionalSize)
	}
	magic := binary.LittleEndian.Uint16(header[24:26])
	if magic != 0x10b && magic != 0x20b {
		return windowsPEHeader{}, fmt.Errorf("unsupported optional-header magic %#x", magic)
	}
	return windowsPEHeader{
		machine:         binary.LittleEndian.Uint16(header[4:6]),
		subsystem:       binary.LittleEndian.Uint16(header[24+68 : 24+70]),
		characteristics: binary.LittleEndian.Uint16(header[22:24]),
	}, nil
}
