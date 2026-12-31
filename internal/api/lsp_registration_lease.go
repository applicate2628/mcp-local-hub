package api

import (
	"cmp"
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"
)

// LSPRegistrationKey identifies one registry row. Callers supply all affected
// keys, including any legacy aliases, from their registry snapshot.
type LSPRegistrationKey struct {
	WorkspaceKey string
	Language     string
}

// LSPRegistrationLease owns the selected row leases until Release. It is
// independent of the short registry lock used to read and publish rows.
type LSPRegistrationLease struct {
	release func() error
}

// Release settles every acquired leaf once and retains the first result for
// later calls. An unconfirmed release remains visible through the lock ledger.
func (l *LSPRegistrationLease) Release() error {
	if l == nil || l.release == nil {
		return nil
	}
	return l.release()
}

// TryLSPRegistrationLease tries the complete set without waiting. A clean
// contention returns (nil, false, nil). Acquisition or release failures return
// (nil, false, err), including a failure to unwind a partially acquired set.
func (r *Registry) TryLSPRegistrationLease(keys ...LSPRegistrationKey) (*LSPRegistrationLease, bool, error) {
	paths, err := r.lspRegistrationLeasePaths(keys)
	if err != nil {
		return nil, false, err
	}
	return tryLSPRegistrationLease(context.Background(), paths)
}

// AcquireLSPRegistrationLease retries clean contention until the supplied
// deadline or cancellation. Each unsuccessful attempt releases its full prefix
// before waiting. Callers must not hold the registry lock while acquiring it.
func (r *Registry) AcquireLSPRegistrationLease(ctx context.Context, keys ...LSPRegistrationKey) (*LSPRegistrationLease, error) {
	if ctx == nil {
		return nil, errors.New("LSP registration lease requires a context with a deadline")
	}
	if _, ok := ctx.Deadline(); !ok {
		return nil, errors.New("LSP registration lease requires a context with a deadline")
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	paths, err := r.lspRegistrationLeasePaths(keys)
	if err != nil {
		return nil, err
	}
	for {
		lease, locked, err := tryLSPRegistrationLease(ctx, paths)
		if err != nil || locked {
			return lease, err
		}
		timer := time.NewTimer(stateFileLockPollInterval)
		select {
		case <-ctx.Done():
			timer.Stop()
			return nil, ctx.Err()
		case <-timer.C:
		}
	}
}

func (r *Registry) lspRegistrationLeasePaths(keys []LSPRegistrationKey) ([]string, error) {
	if r == nil || r.path == "" || len(keys) == 0 {
		return nil, errors.New("LSP registration lease requires a registry and at least one key")
	}
	for _, key := range keys {
		if key.WorkspaceKey == "" || key.Language == "" || strings.HasPrefix(key.Language, "@") {
			return nil, errors.New("LSP registration lease requires a workspace key and a non-reserved language")
		}
	}
	ordered := slices.Clone(keys)
	slices.SortFunc(ordered, func(a, b LSPRegistrationKey) int {
		if order := cmp.Compare(a.WorkspaceKey, b.WorkspaceKey); order != 0 {
			return order
		}
		return cmp.Compare(a.Language, b.Language)
	})
	ordered = slices.Compact(ordered)

	dir := filepath.Dir(r.path)
	if err := os.MkdirAll(dir, 0700); err != nil {
		return nil, fmt.Errorf("mkdir registry dir: %w", err)
	}
	dir, err := CanonicalWorkspacePath(dir)
	if err != nil {
		return nil, fmt.Errorf("resolve LSP registration lease directory: %w", err)
	}
	base := filepath.Join(dir, filepath.Base(r.path))
	paths := make([]string, 0, len(ordered))
	for _, key := range ordered {
		// Length-frame the tuple before hashing so delimiters or path
		// characters in a registry key cannot alias another tuple or leaf.
		digest := sha256.Sum256([]byte(fmt.Sprintf("%d:%s%s", len(key.WorkspaceKey), key.WorkspaceKey, key.Language)))
		paths = append(paths, fmt.Sprintf("%s.lsp-registration-%x.lock", base, digest))
	}
	return paths, nil
}

func tryLSPRegistrationLease(ctx context.Context, paths []string) (*LSPRegistrationLease, bool, error) {
	releases := make([]func() error, 0, len(paths))
	releaseAll := func() (err error) {
		for i := len(releases) - 1; i >= 0; i-- {
			err = errors.Join(err, releases[i]())
		}
		return err
	}
	for _, path := range paths {
		if err := ctx.Err(); err != nil {
			return nil, false, errors.Join(err, releaseAll())
		}
		release, locked, err := tryLockLeafLedgered(path)
		if err != nil {
			return nil, false, errors.Join(fmt.Errorf("try LSP registration lease: %w", err), releaseAll())
		}
		if !locked {
			return nil, false, errors.Join(ctx.Err(), releaseAll())
		}
		releases = append(releases, release)
	}
	if err := ctx.Err(); err != nil {
		return nil, false, errors.Join(err, releaseAll())
	}
	return &LSPRegistrationLease{release: sync.OnceValue(releaseAll)}, true, nil
}
