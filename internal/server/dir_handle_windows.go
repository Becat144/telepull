package server

import (
	"errors"
	"os"
	"unsafe"

	"golang.org/x/sys/windows"
)

// mkdirRelative 以已打开的父目录为根创建或打开子目录，带 OBJ_DONT_REPARSE / FILE_OPEN_REPARSE_POINT 拒绝跟随链接。
func mkdirRelative(parent *os.File, name string, perm os.FileMode) (*os.File, error) {
	obj, err := windows.NewNTUnicodeString(name)
	if err != nil {
		return nil, err
	}
	oa := windows.OBJECT_ATTRIBUTES{RootDirectory: windows.Handle(parent.Fd()), ObjectName: obj, Attributes: windows.OBJ_CASE_INSENSITIVE}
	oa.Length = uint32(unsafe.Sizeof(oa))
	_ = perm
	for attempt := 0; attempt < 2; attempt++ {
		var h windows.Handle
		var status windows.IO_STATUS_BLOCK
		disposition := uint32(windows.FILE_CREATE)
		if attempt == 1 {
			disposition = windows.FILE_OPEN
		}
		err = windows.NtCreateFile(&h, windows.FILE_GENERIC_READ, &oa, &status, nil, 0, windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE|windows.FILE_SHARE_DELETE, disposition,
			windows.FILE_DIRECTORY_FILE|windows.FILE_OPEN_REPARSE_POINT|windows.FILE_SYNCHRONOUS_IO_NONALERT, 0, 0)
		if err == nil {
			if _, idErr := handleIdentity(h); idErr != nil {
				windows.CloseHandle(h)
				return nil, idErr
			}
			return os.NewFile(uintptr(h), name), nil
		}
		// NtCreateFile 的 NTStatus 直接作为返回的 error（不是 status.Status），已存在同名目录时回退为打开。
		if errors.Is(err, windows.NTStatus(windows.STATUS_OBJECT_NAME_COLLISION)) ||
			errors.Is(err, windows.NTStatus(windows.STATUS_OBJECT_NAME_EXISTS)) ||
			errors.Is(err, windows.ERROR_ALREADY_EXISTS) {
			continue
		}
		return nil, err
	}
	return nil, os.ErrExist
}

func isMissingOpenErr(err error) bool {
	return err != nil && (os.IsNotExist(err) || errors.Is(err, windows.STATUS_OBJECT_PATH_NOT_FOUND) ||
		errors.Is(err, windows.STATUS_OBJECT_NAME_NOT_FOUND) || errors.Is(err, windows.ERROR_PATH_NOT_FOUND) ||
		errors.Is(err, windows.ERROR_FILE_NOT_FOUND))
}

func openHandleIdentity(f *os.File) (string, error) {
	return handleIdentity(windows.Handle(f.Fd()))
}
