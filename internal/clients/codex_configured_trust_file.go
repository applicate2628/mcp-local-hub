package clients

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
)

// CodexHomeFileObservation binds a logical Codex home file to the physical
// file opened through it. It is a read-only observation and holds no handles.
type CodexHomeFileObservation struct {
	logical, physical os.FileInfo
	linkTarget        string
}

// ObserveCodexHomeFile observes the selected config.toml or hooks.json file,
// including a link to a regular physical file. It reads no file contents.
func ObserveCodexHomeFile(path string) (CodexHomeFileObservation, error) {
	return observeCodexHomeFile(path, nil)
}

func (o CodexHomeFileObservation) IsSymlink() bool {
	return o.logical != nil && o.logical.Mode()&os.ModeSymlink != 0
}

func (o CodexHomeFileObservation) Same(other CodexHomeFileObservation) bool {
	return o.linkTarget == other.linkTarget &&
		sameCodexHomeFileInfo(o.logical, other.logical) && sameCodexHomeFileInfo(o.physical, other.physical)
}

// MatchesReferent checks that a path returned by the platform resolver still
// names the exact file observed through the selected Codex home path.
func (o CodexHomeFileObservation) MatchesReferent(path string) (bool, error) {
	if o.physical == nil || !filepath.IsAbs(path) || strings.ContainsRune(path, 0) {
		return false, ErrProjectClientInvalid
	}
	file, err := openCodexHomeReferent(path)
	if err != nil {
		return false, err
	}
	info, err := statCodexHomeReferent(file)
	if err := errors.Join(err, file.Close()); err != nil {
		return false, err
	}
	return sameCodexHomeFileInfo(o.physical, info), nil
}

func observeCodexHomeFile(path string, read func(*os.File, os.FileInfo) error) (out CodexHomeFileObservation, resultErr error) {
	base := filepath.Base(path)
	if !filepath.IsAbs(path) || strings.ContainsRune(path, 0) || (base != "config.toml" && base != "hooks.json") {
		return out, ErrProjectClientInvalid
	}
	logical, target, err := observeCodexHomeLogical(path)
	if err != nil {
		return out, err
	}
	file, err := openCodexHomeReferent(path)
	if err != nil {
		return out, errors.Join(ErrProjectClientPlanStale, err)
	}
	defer func() {
		resultErr = errors.Join(resultErr, file.Close())
		if resultErr != nil {
			out = CodexHomeFileObservation{}
		}
	}()
	physical, err := statCodexHomeReferent(file)
	if err != nil {
		return out, err
	}
	if target == "" && !os.SameFile(logical, physical) {
		return out, ErrProjectClientPlanStale
	}
	if read != nil {
		if err := read(file, physical); err != nil {
			return out, err
		}
	}
	current, err := statCodexHomeReferent(file)
	if err != nil || !sameCodexHomeFileInfo(physical, current) {
		return out, errors.Join(ErrProjectClientPlanStale, err)
	}
	out = CodexHomeFileObservation{logical: logical, physical: physical, linkTarget: target}
	match, err := out.MatchesReferent(path)
	if err != nil || !match {
		return out, errors.Join(ErrProjectClientPlanStale, err)
	}
	currentLogical, currentTarget, err := observeCodexHomeLogical(path)
	if err != nil || target != currentTarget || !sameCodexHomeFileInfo(logical, currentLogical) {
		return out, errors.Join(ErrProjectClientPlanStale, err)
	}
	return out, nil
}

func observeCodexHomeLogical(path string) (os.FileInfo, string, error) {
	info, err := os.Lstat(path)
	if err != nil {
		return nil, "", err
	}
	// On Windows, a plain-file Lstat can defer opening the path for its ID
	// until SameFile. Materialize that ID before observing the referent.
	if !os.SameFile(info, info) {
		return nil, "", ErrProjectClientPlanStale
	}
	if info.Mode()&os.ModeSymlink != 0 {
		target, err := os.Readlink(path)
		if err != nil {
			return nil, "", errors.Join(ErrProjectClientPlanStale, err)
		}
		return info, target, nil
	}
	// Windows can initially report a cloud placeholder as irregular.
	// Its opened handle is checked against the allowed disk file types.
	if !info.Mode().IsRegular() && info.Mode().Type() != os.ModeIrregular {
		return nil, "", ErrProjectClientInvalid
	}
	return info, "", nil
}

func sameCodexHomeFileInfo(a, b os.FileInfo) bool {
	return a != nil && b != nil && os.SameFile(a, b) &&
		a.Mode() == b.Mode() && a.Size() == b.Size() && a.ModTime().Equal(b.ModTime())
}
