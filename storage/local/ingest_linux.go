//go:build linux

package local

import (
	"errors"
	"os"
	"syscall"

	"github.com/krau/SaveAny-Bot/pkg/storagetypes"
	"golang.org/x/sys/unix"
)

func renameNoReplaceIntoDir(root *os.Root, dirFile *dirHandle, srcPath, clean, dstName string) error {
	raw, err := dirFile.SyscallConn()
	if err != nil {
		return err
	}
	var opErr error
	if ctrlErr := raw.Control(func(fd uintptr) {
		opErr = unix.Renameat2(unix.AT_FDCWD, srcPath, int(fd), dstName, unix.RENAME_NOREPLACE)
	}); ctrlErr != nil {
		return ctrlErr
	}
	if opErr == nil {
		return nil
	}
	if errors.Is(opErr, syscall.EEXIST) {
		return storagetypes.ErrAlreadyExists
	}
	if errors.Is(opErr, syscall.EXDEV) {
		return opErr
	}
	// Some filesystems (such as FUSE, rclone mounts, or CIFS/SMB) do not
	// implement RENAME_NOREPLACE; fall back to an Lstat check + plain renameat.
	if errors.Is(opErr, syscall.EINVAL) || errors.Is(opErr, syscall.ENOSYS) ||
		errors.Is(opErr, syscall.EOPNOTSUPP) || errors.Is(opErr, syscall.ENOTSUP) {
		if _, statErr := root.Lstat(clean); statErr == nil {
			return storagetypes.ErrAlreadyExists
		} else if !errors.Is(statErr, os.ErrNotExist) {
			return errors.Join(opErr, statErr)
		}
		return renameIntoDir(dirFile, srcPath, dstName)
	}
	return opErr
}
