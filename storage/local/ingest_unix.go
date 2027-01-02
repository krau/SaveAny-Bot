//go:build unix

package local

import (
	"errors"
	"os"
	"syscall"

	"golang.org/x/sys/unix"
)

type dirHandle = os.File

func openDestDir(root *os.Root, _, dir string) (*dirHandle, error) {
	return root.Open(dir)
}

func linkIntoDir(dirFile *dirHandle, srcPath, dstName string) error {
	raw, err := dirFile.SyscallConn()
	if err != nil {
		return err
	}
	var opErr error
	if ctrlErr := raw.Control(func(fd uintptr) {
		opErr = unix.Linkat(unix.AT_FDCWD, srcPath, int(fd), dstName, 0)
	}); ctrlErr != nil {
		return ctrlErr
	}
	return opErr
}

func renameIntoDir(dirFile *dirHandle, srcPath, dstName string) error {
	raw, err := dirFile.SyscallConn()
	if err != nil {
		return err
	}
	var opErr error
	if ctrlErr := raw.Control(func(fd uintptr) {
		opErr = unix.Renameat(unix.AT_FDCWD, srcPath, int(fd), dstName)
	}); ctrlErr != nil {
		return ctrlErr
	}
	return opErr
}

func isCrossDevice(err error) bool {
	return errors.Is(err, syscall.EXDEV)
}

func crossDeviceErr() error {
	return syscall.EXDEV
}
