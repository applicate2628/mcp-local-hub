package clients

import (
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
)

// TrustedCodexProjectRoots lists project candidates from the anchored native
// global profile selected by the Codex client. Candidates are clean, absolute,
// deduplicated, and sorted. The caller must verify the actual project and its
// current trust before using a candidate for a project operation.
func TrustedCodexProjectRoots(ctx context.Context) ([]string, error) {
	if ctx == nil {
		return nil, ErrProjectClientInvalid
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	home, err := resolveCodexHome()
	if err != nil {
		return nil, err
	}
	profile, err := readCodexTrustProfile(filepath.Join(home, "config.toml"))
	if err != nil {
		return nil, err
	}
	document, err := decodeCodexTOMLBytes(profile)
	if err != nil {
		return nil, err
	}
	projects, err := codexConfiguredProjectTrust(document)
	if err != nil {
		return nil, err
	}
	var roots []string
	for _, project := range projects {
		if !project.refused && project.root != "" {
			roots = append(roots, project.root)
		}
	}
	slices.Sort(roots)
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	return roots, nil
}

func readCodexTrustProfile(path string) ([]byte, error) {
	var raw []byte
	_, err := observeCodexHomeFile(path, func(file *os.File, info os.FileInfo) error {
		if info.Size() > codexGlobalProfileReadLimit {
			return errors.New("configured source exceeds read bound")
		}
		var err error
		raw, err = io.ReadAll(io.LimitReader(file, codexGlobalProfileReadLimit+1))
		if err != nil {
			return err
		}
		if int64(len(raw)) != info.Size() {
			return ErrProjectClientPlanStale
		}
		return nil
	})
	if err != nil {
		return nil, errors.Join(err, errors.New("native global source unavailable"))
	}
	return raw, nil
}

type codexProjectTrust struct {
	root    string
	refused bool
}

// codexConfiguredProjectTrust owns the trust decision for each project key.
// Every equivalent entry must agree on explicit trust. The representative
// path is selected only from usable spellings, independent of map order.
func codexConfiguredProjectTrust(document map[string]any) (map[string]codexProjectTrust, error) {
	raw, present := document["projects"]
	if !present {
		return nil, nil
	}
	rows, ok := raw.(map[string]any)
	if !ok {
		return nil, errors.New("native project trust table unavailable")
	}
	projects := make(map[string]codexProjectTrust)
	for spelling, value := range rows {
		key := CanonicalProjectKey(spelling)
		project := projects[key]
		fields, ok := value.(map[string]any)
		project.refused = project.refused || !ok || fields["trust_level"] != "trusted"
		if filepath.IsAbs(spelling) && !strings.ContainsRune(spelling, 0) {
			root := filepath.Clean(spelling)
			if project.root == "" || root < project.root {
				project.root = root
			}
		}
		projects[key] = project
	}
	return projects, nil
}
