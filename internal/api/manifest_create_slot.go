package api

import (
	"context"
	"os"
)

// A bound slot retains its exact ordinary directory until Close. VerifyBinding
// verifies that the canonical path still names that directory. File names are
// single leaves relative to the retained directory.
type manifestCreateSlot interface {
	Identity() string
	VerifyBinding(context.Context) error
	Census(context.Context) ([]manifestCreateSlotEntry, error)
	CreateStage(context.Context, string) (*os.File, string, error)
	PublishStageNoReplace(context.Context, manifestCreateSlotEntry, string) (sourceConsumed bool, err error)
	RemoveOwnedStage(context.Context, string, string) error
	ReadManifest(context.Context, string) ([]byte, manifestCreateSlotEntry, error)
	Close() error
}

// Census supplies name, identity and size for ordinary single-link entries.
// SHA256 is reserved for verifying the newly staged or published content.
type manifestCreateSlotEntry struct {
	Name     string
	Identity string
	SHA256   string
	Size     int64
}
