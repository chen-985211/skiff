//go:build !darwin && !linux && !windows

package aria2

import "errors"

func renameNew(src, dst string) error { return errors.ErrUnsupported }
