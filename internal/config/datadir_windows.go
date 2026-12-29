package config

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"unsafe"

	"golang.org/x/sys/windows"
)

// makeDataDir gives the folder its own list of who may enter. File modes mean nothing on Windows: a new folder
// takes over the rights of its parent, and everybody on the machine may read and create files in ProgramData.
func makeDataDir(dir string) error {
	self, err := windows.GetCurrentProcessToken().GetTokenUser()
	if err != nil {
		return err
	}
	// Full access for the system and the administrators, inherited by everything inside, and nothing (P) from above.
	rights := "D:P(A;OICI;FA;;;SY)(A;OICI;FA;;;BA)"
	if privileged() {
		rights = "O:BA" + rights // whoever installs the service: the service itself must accept the owner later
	} else {
		rights += "(A;OICI;FA;;;" + self.User.Sid.String() + ")"
	}
	sd, err := windows.SecurityDescriptorFromString(rights)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(dir), 0o700); err != nil {
		return err
	}
	name, err := windows.UTF16PtrFromString(dir)
	if err != nil {
		return err
	}
	err = windows.CreateDirectory(name, &windows.SecurityAttributes{Length: uint32(unsafe.Sizeof(windows.SecurityAttributes{})), SecurityDescriptor: sd})
	if errors.Is(err, windows.ERROR_INVALID_OWNER) { // only an administrator may give it to the administrators
		return windows.ERROR_ACCESS_DENIED
	}
	if !errors.Is(err, windows.ERROR_ALREADY_EXISTS) {
		return err
	}
	return takeOver(dir, self.User.Sid, sd, strings.ReplaceAll(rights, "OICI", ""))
}

// A service may keep its settings in ProgramData while its database lives elsewhere.
func secureServiceSettings(dir string) (bool, error) {
	canRead := false
	for _, name := range []string{ServiceFile, ServiceFile + ".new"} {
		if _, err := os.Lstat(filepath.Join(dir, name)); err == nil {
			if err := makeDataDir(dir); err != nil {
				return false, err
			}
			canRead = name == ServiceFile
			break
		} else if !errors.Is(err, fs.ErrNotExist) && !errors.Is(err, fs.ErrPermission) {
			return false, err
		}
	}
	return canRead, nil
}

// An existing folder must belong to a trusted account, wherever it was configured.
func takeOver(dir string, self *windows.SID, sd *windows.SECURITY_DESCRIPTOR, fileRights string) error {
	h, err := openPrivateObject(dir, true)
	if err != nil {
		return err
	}
	defer windows.CloseHandle(h)
	if err := enforceDACL(h, dir, self, sd); err != nil {
		return err
	}

	// Updating the parent only changes inherited ACEs. Replace the ACL on existing files that may
	// contain credentials or SQLite data, including copies left by a move, restore or interrupted write.
	files, err := os.ReadDir(dir)
	if err != nil {
		return err
	}
	fileSD, err := windows.SecurityDescriptorFromString(fileRights)
	if err != nil {
		return err
	}
	for _, file := range files {
		name := strings.ToLower(file.Name())
		if name != ServiceFile && name != ServiceFile+".new" &&
			name != "secret.key" && !strings.HasPrefix(name, "secret.key.") &&
			name != DatabaseFile && !strings.HasPrefix(name, DatabaseFile+"-") && !strings.HasPrefix(name, DatabaseFile+".") {
			continue
		}
		path := filepath.Join(dir, file.Name())
		h, err := openPrivateObject(path, false)
		if errors.Is(err, windows.ERROR_FILE_NOT_FOUND) {
			continue // SQLite may remove a sidecar as another command closes it
		}
		if err != nil {
			return err
		}
		err = enforceDACL(h, path, self, fileSD)
		windows.CloseHandle(h)
		if err != nil {
			return err
		}
	}
	return nil
}

// Check and change permissions on the same object, without following junctions or symlinks.
func openPrivateObject(path string, dir bool) (windows.Handle, error) {
	name, err := windows.UTF16PtrFromString(path)
	if err != nil {
		return 0, err
	}
	h, err := windows.CreateFile(name, windows.READ_CONTROL|windows.WRITE_DAC,
		windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE, nil, windows.OPEN_EXISTING,
		windows.FILE_FLAG_BACKUP_SEMANTICS|windows.FILE_FLAG_OPEN_REPARSE_POINT, 0)
	if err != nil {
		return 0, &os.PathError{Op: "open for ACL check", Path: path, Err: err}
	}
	var info windows.ByHandleFileInformation
	if err := windows.GetFileInformationByHandle(h, &info); err != nil {
		windows.CloseHandle(h)
		return 0, err
	}
	if info.FileAttributes&windows.FILE_ATTRIBUTE_REPARSE_POINT != 0 ||
		(info.FileAttributes&windows.FILE_ATTRIBUTE_DIRECTORY != 0) != dir {
		windows.CloseHandle(h)
		return 0, foreignFolder(path)
	}
	return h, nil
}

func enforceDACL(h windows.Handle, path string, self *windows.SID, want *windows.SECURITY_DESCRIPTOR) error {
	now, err := windows.GetSecurityInfo(h, windows.SE_FILE_OBJECT, windows.OWNER_SECURITY_INFORMATION|windows.DACL_SECURITY_INFORMATION)
	if err != nil {
		return fmt.Errorf("read ACL of %s: %w", path, err)
	}
	owner, _, err := now.Owner()
	if err != nil {
		return err
	}
	if owner == nil || !(owner.IsWellKnown(windows.WinLocalSystemSid) || owner.IsWellKnown(windows.WinBuiltinAdministratorsSid) ||
		!privileged() && owner.Equals(self)) {
		return foreignFolder(path)
	}
	control, _, err := now.Control()
	if err != nil {
		return err
	}
	// Avoid rewriting an already private ACL, which on a directory can visit its children.
	// Compare the ACEs separately from the owner and the DACL control flags.
	oldACEs, ok := aclEntries(now)
	newACEs, _ := aclEntries(want)
	if control&windows.SE_DACL_PROTECTED != 0 && ok && oldACEs == newACEs {
		return nil
	}
	dacl, _, err := want.DACL()
	if err != nil {
		return err
	}
	if err := windows.SetSecurityInfo(h, windows.SE_FILE_OBJECT, windows.DACL_SECURITY_INFORMATION|windows.PROTECTED_DACL_SECURITY_INFORMATION, nil, nil, dacl, nil); err != nil {
		return fmt.Errorf("set private ACL on %s: %w", path, err)
	}
	return nil
}

func aclEntries(sd *windows.SECURITY_DESCRIPTOR) (string, bool) {
	_, dacl, _ := strings.Cut(sd.String(), "D:")
	_, entries, ok := strings.Cut(dacl, "(")
	return entries, ok
}
