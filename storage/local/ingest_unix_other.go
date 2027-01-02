//go:build unix && !linux

package local

import (
	"errors"
	"os"

	"github.com/krau/SaveAny-Bot/pkg/storagetypes"
)

func renameNoReplaceIntoDir(root *os.Root, dirFile *dirHandle, srcPath, clean, dstName string) error {
	if _, statErr := root.Lstat(clean); statErr == nil {
		return storagetypes.ErrAlreadyExists
	} else if !errors.Is(statErr, os.ErrNotExist) {
		return statErr
	}
	return renameIntoDir(dirFile, srcPath, dstName)
}
