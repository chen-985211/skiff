//go:build unix

package aria2

import (
	"fmt"

	"golang.org/x/sys/unix"
)

func directoryIdentity(path string) (string, error) {
	var stat unix.Stat_t
	if err := unix.Stat(path, &stat); err != nil {
		return "", err
	}
	return fmt.Sprintf("%x:%x", stat.Dev, stat.Ino), nil
}
