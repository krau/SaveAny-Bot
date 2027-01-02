//go:build windows

package local

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"

	"github.com/krau/SaveAny-Bot/pkg/storagetypes"
	"golang.org/x/sys/windows"
)

type dirHandle struct {
	path string
}

func (*dirHandle) Close() error { return nil }

func openDestDir(root *os.Root, basePath, dir string) (*dirHandle, error) {
	info, err := root.Stat(dir)
	if err != nil {
		return nil, err
	}
	if !info.IsDir() {
		return nil, fmt.Errorf("local: destination parent %s is not a directory", dir)
	}
	realBase, err := filepath.EvalSymlinks(basePath)
	if err != nil {
		return nil, err
	}
	realDir, err := filepath.EvalSymlinks(filepath.Join(basePath, dir))
	if err != nil {
		return nil, err
	}
	rel, err := filepath.Rel(realBase, realDir)
	if err != nil || (rel != "." && !filepath.IsLocal(rel)) {
		return nil, fmt.Errorf("local: storage path escapes base directory: %s", dir)
	}
	return &dirHandle{path: realDir}, nil
}

func linkIntoDir(h *dirHandle, srcPath, dstName string) error {
	return os.Link(srcPath, filepath.Join(h.path, dstName))
}

func renameIntoDir(h *dirHandle, srcPath, dstName string) error {
	return os.Rename(srcPath, filepath.Join(h.path, dstName))
}

func renameNoReplaceIntoDir(_ *os.Root, h *dirHandle, srcPath, _, dstName string) error {
	from, err := windows.UTF16PtrFromString(srcPath)
	if err != nil {
		return err
	}
	to, err := windows.UTF16PtrFromString(filepath.Join(h.path, dstName))
	if err != nil {
		return err
	}
	err = windows.MoveFileEx(from, to, 0)
	if err == nil {
		return nil
	}
	if errors.Is(err, windows.ERROR_ALREADY_EXISTS) || errors.Is(err, windows.ERROR_FILE_EXISTS) || errors.Is(err, os.ErrExist) {
		return storagetypes.ErrAlreadyExists
	}
	return err
}

func isCrossDevice(err error) bool {
	return errors.Is(err, windows.ERROR_NOT_SAME_DEVICE)
}

func crossDeviceErr() error {
	return windows.ERROR_NOT_SAME_DEVICE
}
