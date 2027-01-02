package storagetypes

import "errors"

// LocalFileMode controls how a backend may ingest an existing local file
// without copying its contents.
type LocalFileMode int

const (
	// LocalFileLink permits hard-linking the source file on the same filesystem
	// while keeping the source path intact until the caller removes it.
	LocalFileLink LocalFileMode = iota
	// LocalFileMove permits hard-linking or moving (renaming) a disposable
	// source file on the same filesystem. After a successful save, the source
	// path may no longer exist.
	LocalFileMove
)

// ErrLocalFileUnsupported indicates that a storage cannot ingest a local file
// directly (for example across filesystems or on an unsupported filesystem) and
// the caller should fall back to streaming via Save/SaveWithPath.
var ErrLocalFileUnsupported = errors.New("storage: direct local file save unsupported")
