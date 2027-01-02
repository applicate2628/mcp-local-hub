package install

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"unicode"
	"unicode/utf8"

	"mcp-local-hub/internal/clients"
	"mcp-local-hub/internal/process"
)

const trailProjectMap = ".trail/cache"
const trailProjectLegacyMap = "graft"
const trailProjectStamp = ".cache/wiring-stamp.json"
const trailProjectGitExclude = ".git/info/exclude"
const trailProjectExcludeRule = "/.trail"

type trailProjectPreimage struct {
	root, index fs.FileInfo
	legacy      bool
	files       map[string]trailProjectIndexEntry
	agents      []byte
	exclude     []byte
	readOnly    map[string][]byte
}

type trailProjectIndexEntry struct {
	directory bool
	digest    [sha256.Size]byte
}

func captureTrailProjectPreimage(ctx context.Context, root *os.Root) (trailProjectPreimage, error) {
	before := trailProjectPreimage{readOnly: make(map[string][]byte)}
	var err error
	before.root, err = root.Stat(".")
	if err != nil {
		return before, err
	}
	git, err := trailProjectPath(root, ".git", true)
	if err != nil || git == nil {
		return before, errors.Join(fmt.Errorf("%w: Trail init requires an ordinary checkout root", ErrProviderUpdateUnsafe), err)
	}
	for _, path := range []string{".git/commondir", "graft/workspace.json", ".trail/cache/workspace.json", "git.exe", "git.com"} {
		info, err := trailProjectPath(root, path, false)
		if err != nil || info != nil {
			return before, errors.Join(fmt.Errorf("%w: unexpected Trail init input %s", ErrProviderUpdateUnsafe, path), err)
		}
	}
	if err := checkTrailProjectWritePaths(root, "AGENTS.md", trailProjectGitExclude, ".trail/.gitignore", ".trail/README.md", ".trail/learnings/README.md",
		trailProjectMap+"/"+trailProjectStamp, trailProjectLegacyMap+"/"+trailProjectStamp); err != nil {
		return before, err
	}
	before.exclude, err = trailProjectRead(root, trailProjectGitExclude)
	if err != nil {
		return before, err
	}
	if !utf8.Valid(before.exclude) && !trailProjectHasExcludeRule(before.exclude) {
		return before, fmt.Errorf("%w: adding Trail's Git exclude would rewrite unrelated bytes", ErrProviderUpdateUnsafe)
	}
	for _, path := range []string{".codex/config.toml", ".codex/hooks.json", ".mcp.json"} {
		before.readOnly[path], err = trailProjectRead(root, path)
		if err != nil {
			return before, err
		}
	}
	before.agents, err = trailProjectRead(root, "AGENTS.md")
	if err != nil {
		return before, err
	}
	if !utf8.Valid(before.agents) {
		return before, fmt.Errorf("%w: AGENTS.md requires valid UTF-8", ErrProviderUpdateUnsafe)
	}
	if start, _, marked := trailProjectInstructionSpan(before.agents); marked {
		// Upstream replaces the whole marker line and normalizes the line endings
		// of the entire file when a managed section already exists.
		usesCRLF := bytes.Contains(before.agents, []byte("\r\n"))
		mixed := usesCRLF && bytes.Contains(bytes.ReplaceAll(before.agents, []byte("\r\n"), nil), []byte("\n"))
		if mixed || start == 0 && bytes.HasPrefix(before.agents, []byte("\ufeff")) {
			return before, fmt.Errorf("%w: Trail would rewrite unrelated AGENTS.md bytes", ErrProviderUpdateUnsafe)
		}
	}
	legacy, err := trailProjectPath(root, trailProjectLegacyMap, true)
	if err != nil {
		return before, err
	}
	current, err := trailProjectPath(root, trailProjectMap, true)
	if err != nil {
		return before, err
	}
	mapDir := trailProjectMap
	before.index = current
	if legacy != nil {
		index, err := trailProjectPath(root, "graft/INDEX.md", false)
		if err != nil {
			return before, err
		}
		graph, err := trailProjectPath(root, "graft/.graph", true)
		if err != nil {
			return before, err
		}
		if current != nil || index == nil && graph == nil {
			return before, fmt.Errorf("%w: ambiguous legacy Trail map", ErrProviderUpdateUnsafe)
		}
		before.legacy, before.index, mapDir = true, legacy, trailProjectLegacyMap
	}
	if before.index != nil {
		before.files, err = trailProjectIndex(ctx, root, mapDir)
	}
	return before, err
}

func (before trailProjectPreimage) verify(ctx context.Context, root *os.Root) error {
	currentRoot, err := os.Lstat(root.Name())
	if err != nil || !os.SameFile(before.root, currentRoot) {
		return errors.Join(ErrProviderUpdateStale, err)
	}
	for path, original := range before.readOnly {
		current, err := trailProjectRead(root, path)
		if err != nil || (current == nil) != (original == nil) || !bytes.Equal(current, original) {
			return errors.Join(fmt.Errorf("Trail init changed project route input %s", path), err)
		}
	}
	agents, err := trailProjectRead(root, "AGENTS.md")
	if err != nil || !trailProjectInstructionsPreserved(before.agents, agents) {
		return errors.Join(errors.New("Trail init did not preserve unrelated AGENTS.md bytes"), err)
	}
	exclude, err := trailProjectRead(root, trailProjectGitExclude)
	if err != nil || !trailProjectExcludePreserved(before.exclude, exclude) {
		return errors.Join(errors.New("Trail init did not preserve the clone's Git exclude rules"), err)
	}
	if before.legacy {
		left, err := trailProjectPath(root, trailProjectLegacyMap, true)
		if err != nil || left != nil {
			return errors.Join(errors.New("legacy Trail map did not move"), err)
		}
	}
	if before.index != nil {
		current, err := trailProjectPath(root, trailProjectMap, true)
		if err != nil || current == nil || !os.SameFile(before.index, current) {
			return errors.Join(errors.New("original Trail map directory identity changed"), err)
		}
		files, err := trailProjectIndex(ctx, root, trailProjectMap)
		if err != nil {
			return err
		}
		for path, original := range before.files {
			if current, ok := files[path]; !ok || current != original {
				return fmt.Errorf("original Trail map entry changed at %s", path)
			}
		}
	}
	return ctx.Err()
}

func trailProjectRead(root *os.Root, path string) ([]byte, error) {
	file, err := trailProjectPath(root, path, false)
	if file == nil || err != nil {
		return nil, err
	}
	return root.ReadFile(filepath.FromSlash(path))
}

func checkTrailProjectWritePaths(root *os.Root, paths ...string) error {
	for _, path := range paths {
		info, err := trailProjectPath(root, path, false)
		if err != nil {
			return err
		}
		if info != nil {
			if err := checkTrailProjectWriteFile(root, path, info); err != nil {
				return err
			}
		}
	}
	return nil
}

// Trail's init records the checkout even with --no-global. Check its fixed
// home paths and the per-repository paths already bound to this checkout by
// Trail's known-repos inventory. Trail owns remote and alias resolution.
func checkTrailProjectHomeWrites(ctx context.Context, project, homePath string) (retErr error) {
	physicalHome, err := process.CanonicalizePathStrict(homePath)
	if err != nil || clients.CanonicalProjectKey(physicalHome) != clients.CanonicalProjectKey(homePath) {
		return errors.Join(fmt.Errorf("%w: Trail home is not ordinary", ErrProviderUpdateUnsafe), err)
	}
	home, err := os.OpenRoot(physicalHome)
	if err != nil {
		return err
	}
	defer func() { retErr = errors.Join(retErr, home.Close()) }()
	const knownPath = "repos/known.json"
	physicalProject, err := process.CanonicalizePathStrict(project)
	if err != nil {
		return err
	}
	if err := checkTrailProjectWritePaths(home, "README.md", "repos/index.json", knownPath,
		trailProjectInstallRecord(physicalProject), trailProjectInstallRecord(project)); err != nil {
		return err
	}
	raw, err := trailProjectRead(home, knownPath)
	if err != nil || raw == nil {
		return errors.Join(err, ctx.Err())
	}
	var known map[string]json.RawMessage
	if err := json.Unmarshal(raw, &known); err != nil {
		return fmt.Errorf("%w: Trail known-repos inventory is unreadable", ErrProviderUpdateUnsafe)
	}
	for key, entry := range known {
		if err := ctx.Err(); err != nil {
			return err
		}
		var row struct{ Path string }
		if json.Unmarshal(entry, &row) != nil || !filepath.IsAbs(row.Path) ||
			clients.CanonicalProjectKey(row.Path) != clients.CanonicalProjectKey(project) {
			continue
		}
		if !fs.ValidPath(key) || key == "." || strings.ContainsAny(key, "\\:\x00") || !filepath.IsLocal(filepath.FromSlash(key)) {
			return fmt.Errorf("%w: nonlocal Trail repo key for the selected checkout", ErrProviderUpdateUnsafe)
		}
		prefix := "repos/" + key
		if _, err := trailProjectPath(home, prefix+"/notes", true); err != nil {
			return err
		}
		if err := checkTrailProjectWritePaths(home, prefix+"/just-me"); err != nil {
			return err
		}
	}
	return ctx.Err()
}

func trailProjectInstallRecord(checkout string) string {
	digest := sha256.Sum256([]byte(checkout))
	return fmt.Sprintf("state/installed/%x.json", digest[:8])
}

// The retained root confines reads. Every component of an affected path must
// additionally have the expected ordinary type before the external CLI uses it.
func trailProjectPath(root *os.Root, path string, directory bool) (fs.FileInfo, error) {
	var current string
	var info fs.FileInfo
	parts := strings.Split(path, "/")
	for i, part := range parts {
		current = filepath.Join(current, part)
		next, err := root.Lstat(current)
		if errors.Is(err, fs.ErrNotExist) {
			return nil, nil
		}
		if err != nil {
			return nil, err
		}
		wantDirectory := directory || i != len(parts)-1
		if wantDirectory && next.Mode().Type() != fs.ModeDir || !wantDirectory && !next.Mode().IsRegular() {
			return nil, fmt.Errorf("%w: nonordinary Trail project path %s", ErrProviderUpdateUnsafe, current)
		}
		info = next
	}
	return info, nil
}

func trailProjectIndex(ctx context.Context, root *os.Root, dir string) (map[string]trailProjectIndexEntry, error) {
	files := make(map[string]trailProjectIndexEntry)
	err := fs.WalkDir(root.FS(), dir, func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		rel := strings.TrimPrefix(path, dir+"/")
		switch {
		case entry.IsDir():
			if path != dir {
				files[rel] = trailProjectIndexEntry{directory: true}
			}
		case entry.Type().IsRegular():
			if rel == trailProjectStamp {
				return nil
			}
			file, err := root.Open(filepath.FromSlash(path))
			if err != nil {
				return err
			}
			hash := sha256.New()
			_, err = io.Copy(hash, file)
			if err = errors.Join(err, file.Close(), ctx.Err()); err != nil {
				return err
			}
			files[rel] = trailProjectIndexEntry{digest: [sha256.Size]byte(hash.Sum(nil))}
		default:
			return fmt.Errorf("%w: nonordinary Trail map entry %s", ErrProviderUpdateUnsafe, path)
		}
		return nil
	})
	return files, err
}

// The API verifies section grammar; this only locates the owned span so the
// exact bytes beside it can be compared independently after the CLI returns.
func trailProjectInstructionSpan(raw []byte) (start, end int, found bool) {
	offset := 0
	var closing string
	for line := range bytes.SplitSeq(raw, []byte{'\n'}) {
		marker := string(bytes.TrimFunc(line, func(r rune) bool {
			return unicode.Is(unicode.Zs, r) || strings.ContainsRune("\t\v\f\r\n\u2028\u2029\ufeff", r)
		}))
		switch {
		case marker == "<!-- graft:start -->":
			start, closing = offset, "<!-- graft:end -->"
		case marker == "<!-- trail:start -->":
			start, closing = offset, "<!-- trail:end -->"
		case closing != "" && marker == closing:
			return start, offset + len(bytes.TrimSuffix(line, []byte{'\r'})), true
		}
		offset += len(line) + 1
	}
	return 0, 0, false
}

func trailProjectInstructionsPreserved(before, after []byte) bool {
	start, end, found := trailProjectInstructionSpan(after)
	if !found {
		return false
	}
	if oldStart, oldEnd, replaced := trailProjectInstructionSpan(before); replaced {
		return bytes.Equal(before[:oldStart], after[:start]) && bytes.Equal(before[oldEnd:], after[end:])
	}
	return bytes.HasPrefix(after[:start], before) && len(bytes.Trim(after[len(before):start], "\r\n")) == 0 &&
		len(bytes.Trim(after[end:], "\r\n")) == 0
}

func trailProjectHasExcludeRule(raw []byte) bool {
	for line := range bytes.SplitSeq(raw, []byte{'\n'}) {
		if string(bytes.TrimSuffix(line, []byte{'\r'})) == trailProjectExcludeRule {
			return true
		}
	}
	return false
}

func trailProjectExcludePreserved(before, after []byte) bool {
	if trailProjectHasExcludeRule(before) {
		return bytes.Equal(before, after)
	}
	if !bytes.HasPrefix(after, before) {
		return false
	}
	added := after[len(before):]
	for _, eol := range []string{"\n", "\r\n"} {
		newRule := trailProjectExcludeRule + eol
		if len(before) != 0 && before[len(before)-1] != '\n' {
			newRule = eol + newRule
		}
		if string(added) == newRule {
			return true
		}
	}
	return false
}
