package main

import (
	"os"
	"path/filepath"
	"strings"
	"unsafe"

	"golang.org/x/sys/windows"
)

func createBackupFile(path string) (*os.File, error) {
	failed := func(err error) (*os.File, error) {
		return nil, &os.PathError{Op: "create private backup", Path: path, Err: err}
	}
	user, err := windows.GetCurrentProcessToken().GetTokenUser()
	if err != nil {
		return failed(err)
	}
	// Match the data directory's trusted identities. P prevents inheritance
	// from the destination directory, which may be readable by other users.
	sd, err := windows.SecurityDescriptorFromString("D:P(A;;FA;;;SY)(A;;FA;;;BA)(A;;FA;;;" + user.User.Sid.String() + ")")
	if err != nil {
		return failed(err)
	}
	name, err := backupFileName(path)
	if err != nil {
		return failed(err)
	}
	sa := windows.SecurityAttributes{Length: uint32(unsafe.Sizeof(windows.SecurityAttributes{})), SecurityDescriptor: sd}
	h, err := windows.CreateFile(name, windows.GENERIC_WRITE, windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE,
		&sa, windows.CREATE_NEW, windows.FILE_ATTRIBUTE_NORMAL|windows.FILE_FLAG_OPEN_REPARSE_POINT, 0)
	if err != nil {
		return failed(err)
	}
	// Check the ACL on the opened file. Some destinations do not support
	// private ACLs, even if CreateFile accepts the security descriptor.
	if err := checkBackupACL(h, sd); err != nil {
		_ = windows.CloseHandle(h)
		_ = os.Remove(path)
		return failed(err)
	}
	return os.NewFile(uintptr(h), path), nil
}

func checkBackupACL(h windows.Handle, want *windows.SECURITY_DESCRIPTOR) error {
	got, err := windows.GetSecurityInfo(h, windows.SE_FILE_OBJECT, windows.DACL_SECURITY_INFORMATION)
	if err != nil {
		return err
	}
	control, _, err := got.Control()
	if err != nil {
		return err
	}
	// Compare the ACEs separately; Windows can add DACL control flags.
	_, actual, ok := strings.Cut(got.String(), "(")
	_, expected, valid := strings.Cut(want.String(), "(")
	if control&windows.SE_DACL_PROTECTED == 0 || !ok || !valid || actual != expected {
		return windows.ERROR_NOT_SUPPORTED
	}
	return nil
}

func backupFileName(path string) (*uint16, error) {
	// A named stream can be created on an existing file and shares its ACL.
	if path == "" || strings.Contains(path[len(filepath.VolumeName(path)):], ":") {
		return nil, windows.ERROR_INVALID_NAME
	}
	name, err := windows.FullPath(path)
	if err != nil {
		return nil, err
	}
	// Direct CreateFile calls need the extended prefix for long paths.
	if len(name) >= 248 && !strings.HasPrefix(name, `\\?\`) && !strings.HasPrefix(name, `\\.\`) && !strings.HasPrefix(name, `\??\`) {
		if strings.HasPrefix(name, `\\`) {
			name = `\\?\UNC\` + name[2:]
		} else {
			name = `\\?\` + name
		}
	}
	return windows.UTF16PtrFromString(name)
}
