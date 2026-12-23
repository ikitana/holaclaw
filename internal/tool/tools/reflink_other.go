//go:build !linux

package tools

import (
	"errors"
	"os"
)

// reflink is FICLONE, which only Linux has.
func reflink(_, _ *os.File) error { return errors.ErrUnsupported }
