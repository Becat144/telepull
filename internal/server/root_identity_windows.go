package server

import (
	"fmt"
	"os"
	"unsafe"

	"golang.org/x/sys/windows"
)

// 组合卷序列号、文件索引与创建时间，避免同名目录替换后复用授权。
func directoryIdentity(path string, _ os.FileInfo) (string, error) {
	name, err := windows.UTF16PtrFromString(path)
	if err != nil {
		return "", err
	}
	h, err := windows.CreateFile(name, windows.FILE_READ_ATTRIBUTES, windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE|windows.FILE_SHARE_DELETE, nil, windows.OPEN_EXISTING, windows.FILE_FLAG_BACKUP_SEMANTICS|windows.FILE_FLAG_OPEN_REPARSE_POINT, 0)
	if err != nil {
		return "", err
	}
	defer windows.CloseHandle(h)
	return handleIdentity(h)
}

func handleIdentity(h windows.Handle) (string, error) {
	var data windows.ByHandleFileInformation
	if err := windows.GetFileInformationByHandle(h, &data); err != nil {
		return "", err
	}
	if data.FileAttributes&windows.FILE_ATTRIBUTE_REPARSE_POINT != 0 || data.FileAttributes&windows.FILE_ATTRIBUTE_DIRECTORY == 0 {
		return "", fmt.Errorf("目录已被替换")
	}
	return fmt.Sprintf("%x:%x:%x:%x", data.VolumeSerialNumber, data.FileIndexHigh, data.FileIndexLow, data.CreationTime.Nanoseconds()), nil
}

// 以已固定的父目录为起点打开单个路径段，不解析重解析点。
func openRelative(parent *os.File, name string, probe bool) (*os.File, error) {
	obj, err := windows.NewNTUnicodeString(name)
	if err != nil {
		return nil, err
	}
	oa := windows.OBJECT_ATTRIBUTES{RootDirectory: windows.Handle(parent.Fd()), ObjectName: obj, Attributes: windows.OBJ_CASE_INSENSITIVE}
	oa.Length = uint32(unsafe.Sizeof(oa))
	var h windows.Handle
	var status windows.IO_STATUS_BLOCK
	access := uint32(windows.FILE_GENERIC_READ)
	disposition := uint32(windows.FILE_OPEN)
	flags := uint32(windows.FILE_DIRECTORY_FILE)
	if probe {
		access = windows.FILE_GENERIC_WRITE | windows.DELETE
		disposition = windows.FILE_CREATE
		flags = windows.FILE_NON_DIRECTORY_FILE | windows.FILE_DELETE_ON_CLOSE
	}
	err = windows.NtCreateFile(&h, access, &oa, &status, nil, 0, windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE|windows.FILE_SHARE_DELETE, disposition,
		flags|windows.FILE_OPEN_REPARSE_POINT|windows.FILE_SYNCHRONOUS_IO_NONALERT, 0, 0)
	if err != nil {
		return nil, err
	}
	if !probe {
		if _, err := handleIdentity(h); err != nil {
			windows.CloseHandle(h)
			return nil, err
		}
	}
	return os.NewFile(uintptr(h), name), nil
}

func openGrant(g rootGrant) (*os.File, error) {
	name, err := windows.UTF16PtrFromString(g.Path)
	if err != nil {
		return nil, err
	}
	h, err := windows.CreateFile(name, windows.FILE_GENERIC_READ, windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE|windows.FILE_SHARE_DELETE, nil, windows.OPEN_EXISTING, windows.FILE_FLAG_BACKUP_SEMANTICS|windows.FILE_FLAG_OPEN_REPARSE_POINT, 0)
	if err != nil {
		return nil, err
	}
	id, err := handleIdentity(h)
	if err != nil || id != g.Identity {
		windows.CloseHandle(h)
		return nil, fmt.Errorf("授权目录身份已变化")
	}
	return os.NewFile(uintptr(h), g.Path), nil
}

func probeHandle(parent *os.File, name string) error {
	f, err := openRelative(parent, name, true)
	if err != nil {
		return err
	}
	return f.Close()
}
