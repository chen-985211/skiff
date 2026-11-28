package aria2

import (
	"errors"
	"fmt"
	"strings"

	"golang.org/x/sys/windows"
)

func directoryWriteAccess(dir string, createSubdirectory bool) error {
	path, err := nativePath(dir)
	if err != nil {
		return err
	}
	// The file write and append rights on directories allow adding files and subdirectories.
	access := uint32(windows.FILE_WRITE_DATA)
	if createSubdirectory {
		access = windows.FILE_APPEND_DATA
	}
	handle, err := windows.CreateFile(path, access, windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE|windows.FILE_SHARE_DELETE,
		nil, windows.OPEN_EXISTING, windows.FILE_FLAG_BACKUP_SEMANTICS, 0)
	if err != nil {
		return err
	}
	return windows.CloseHandle(handle)
}

func nativePath(dir string) (*uint16, error) {
	// Use the extended Win32 spelling for absolute paths, including long UNC paths.
	switch {
	case strings.HasPrefix(dir, `\\?\`), strings.HasPrefix(dir, `\\.\`):
	case strings.HasPrefix(dir, `\\`):
		dir = `\\?\UNC\` + dir[2:]
	default:
		dir = `\\?\` + dir
	}
	return windows.UTF16PtrFromString(dir)
}

func renameNew(src, dst string) error {
	from, err := nativePath(src)
	if err != nil {
		return err
	}
	to, err := nativePath(dst)
	if err != nil {
		return err
	}
	return windows.MoveFileEx(from, to, windows.MOVEFILE_WRITE_THROUGH)
}

func isVolumeFull(err error) bool {
	return errors.Is(err, windows.ERROR_DISK_FULL) || errors.Is(err, windows.ERROR_HANDLE_DISK_FULL)
}

func directoryIdentity(dir string) (string, error) {
	path, err := nativePath(dir)
	if err != nil {
		return "", err
	}
	handle, err := windows.CreateFile(path, windows.FILE_READ_ATTRIBUTES, windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE|windows.FILE_SHARE_DELETE,
		nil, windows.OPEN_EXISTING, windows.FILE_FLAG_BACKUP_SEMANTICS, 0)
	if err != nil {
		return "", err
	}
	defer windows.CloseHandle(handle)
	var info windows.ByHandleFileInformation
	if err := windows.GetFileInformationByHandle(handle, &info); err != nil {
		return "", err
	}
	index := uint64(info.FileIndexHigh)<<32 | uint64(info.FileIndexLow)
	return fmt.Sprintf("%x:%x", info.VolumeSerialNumber, index), nil
}
