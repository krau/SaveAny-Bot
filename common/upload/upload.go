// Package upload provides the shared local-file upload path used by the CLI,
// watcher, and web upload task. It keeps retries, cancellation, and confirmed
// progress consistent across callers.
package upload

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"time"

	"github.com/krau/SaveAny-Bot/common/utils/ioutil"
	"github.com/krau/SaveAny-Bot/pkg/enums/ctxkey"
	"github.com/krau/SaveAny-Bot/pkg/storagetypes"
	"github.com/krau/SaveAny-Bot/storage"
)

type Options struct {
	Storage       storage.Storage
	Overwrite     bool
	Retries       int
	RetryDelay    time.Duration
	OnProgress    func(uploaded, total int64)
	RequireUpload bool
	// AllowHardLink permits same-filesystem hard-linking while keeping the
	// source path intact until the caller removes it. Only set this for
	// immutable staging files owned by the caller.
	AllowHardLink bool
}

func (o Options) validate() error {
	if o.Storage == nil {
		return errors.New("upload: storage is required")
	}
	if o.Retries < 1 {
		return errors.New("upload: retries must be at least 1")
	}
	if o.RetryDelay < 0 {
		return errors.New("upload: retry delay must not be negative")
	}
	return nil
}

// SaveFile uploads a local file, rewinding it for every retry.
func SaveFile(ctx context.Context, localPath, storagePath string, opts Options) error {
	_, err := SaveFileWithPath(ctx, localPath, storagePath, opts)
	return err
}

// SaveFileWithPath returns the actual destination if the storage can report it.
func SaveFileWithPath(ctx context.Context, localPath, storagePath string, opts Options) (_ string, retErr error) {
	if err := opts.validate(); err != nil {
		return "", err
	}
	if opts.AllowHardLink {
		if saver, ok := opts.Storage.(storage.StorageLocalFileSaver); ok {
			actualPath, handled, err := trySaveLocalFile(ctx, saver, localPath, storagePath, opts)
			if handled {
				return actualPath, err
			}
		}
	}
	file, err := os.Open(localPath)
	if err != nil {
		return "", fmt.Errorf("upload: open %s: %w", localPath, err)
	}
	defer func() {
		retErr = errors.Join(retErr, file.Close())
	}()

	info, err := file.Stat()
	if err != nil {
		return "", fmt.Errorf("upload: stat %s: %w", localPath, err)
	}
	if info.IsDir() {
		return "", fmt.Errorf("upload: %s is a directory", localPath)
	}
	return saveWithPath(ctx, file, info.Size(), storagePath, opts)
}

func trySaveLocalFile(
	ctx context.Context,
	saver storage.StorageLocalFileSaver,
	localPath string,
	storagePath string,
	opts Options,
) (string, bool, error) {
	info, err := os.Stat(localPath)
	if err != nil {
		return "", true, fmt.Errorf("upload: stat %s: %w", localPath, err)
	}
	if info.IsDir() {
		return "", true, fmt.Errorf("upload: %s is a directory", localPath)
	}
	uploadCtx := buildUploadContext(ctx, info.Size(), opts)

	var lastErr error
	for attempt := 0; attempt < opts.Retries; attempt++ {
		if err := ctx.Err(); err != nil {
			return "", true, err
		}
		actualPath, err := saver.SaveLocalFile(uploadCtx, localPath, storagePath, storagetypes.LocalFileLink)
		if err == nil {
			if opts.OnProgress != nil {
				opts.OnProgress(info.Size(), info.Size())
			}
			return actualPath, true, nil
		}
		if errors.Is(err, storagetypes.ErrLocalFileUnsupported) {
			return "", false, nil
		}
		if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) || errors.Is(err, storagetypes.ErrUploadSkipped) {
			return "", true, err
		}
		lastErr = err
		if attempt+1 >= opts.Retries {
			break
		}
		if err := sleepRetry(ctx, opts.RetryDelay); err != nil {
			return "", true, err
		}
	}
	return "", true, fmt.Errorf("upload failed after %d attempt(s): %w", opts.Retries, lastErr)
}

// Save uploads a seekable reader. The reader is rewound before each attempt so
// a retry never sends a partially consumed stream.
func Save(ctx context.Context, reader io.ReadSeeker, size int64, storagePath string, opts Options) error {
	_, err := saveWithPath(ctx, reader, size, storagePath, opts)
	return err
}

func saveWithPath(ctx context.Context, reader io.ReadSeeker, size int64, storagePath string, opts Options) (string, error) {
	if err := opts.validate(); err != nil {
		return "", err
	}
	uploadCtx := buildUploadContext(ctx, size, opts)

	var lastErr error
	for attempt := 0; attempt < opts.Retries; attempt++ {
		if err := ctx.Err(); err != nil {
			return "", err
		}
		if _, err := reader.Seek(0, io.SeekStart); err != nil {
			return "", fmt.Errorf("upload: rewind: %w", err)
		}
		actualPath, err := saveOnce(uploadCtx, reader, size, storagePath, opts)
		if err == nil {
			return actualPath, nil
		}
		if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) || errors.Is(err, storagetypes.ErrUploadSkipped) {
			return "", err
		}
		lastErr = err
		if attempt+1 >= opts.Retries {
			break
		}
		if err := sleepRetry(ctx, opts.RetryDelay); err != nil {
			return "", err
		}
	}
	return "", fmt.Errorf("upload failed after %d attempt(s): %w", opts.Retries, lastErr)
}

func buildUploadContext(ctx context.Context, size int64, opts Options) context.Context {
	uploadCtx := context.WithValue(ctx, ctxkey.ContentLength, size)
	if opts.Overwrite {
		uploadCtx = storage.WithOverwrite(uploadCtx)
	}
	if opts.RequireUpload {
		uploadCtx = storagetypes.WithRequiredUpload(uploadCtx)
	}
	return uploadCtx
}

func sleepRetry(ctx context.Context, delay time.Duration) error {
	if delay <= 0 {
		return nil
	}
	timer := time.NewTimer(delay)
	select {
	case <-ctx.Done():
		timer.Stop()
		return ctx.Err()
	case <-timer.C:
		return nil
	}
}

func saveOnce(ctx context.Context, reader io.ReadSeeker, size int64, storagePath string, opts Options) (string, error) {
	if _, reportsPath := opts.Storage.(storage.StoragePathSaver); !reportsPath {
		if progressSaver, ok := opts.Storage.(storage.StorageProgressSaver); ok {
			return storagePath, progressSaver.SaveWithProgress(ctx, reader, storagePath, opts.OnProgress)
		}
	}
	if opts.OnProgress != nil {
		reader = ioutil.NewProgressReader(reader, size, opts.OnProgress)
	}
	return storage.SaveWithPath(ctx, opts.Storage, reader, storagePath)
}
