package config

import (
	"errors"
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
	if !inProgramData(dir) {
		return os.MkdirAll(dir, 0o700) // chosen by the owner; this only complains when it is not a folder
	}
	return takeOver(dir, self.User.Sid, sd)
}

func inProgramData(dir string) bool {
	all := os.Getenv("ProgramData")
	if all == "" {
		return false
	}
	rel, err := filepath.Rel(all, dir)
	return err == nil && rel != "." && rel != ".." && !strings.HasPrefix(rel, `..\`)
}

// takeOver accepts an existing folder in ProgramData only from ourselves, the system or an administrator: anybody
// may create one there, with a database whose apps the service would then run. It also closes a folder that an
// earlier Gocker left open to everybody.
func takeOver(dir string, self *windows.SID, sd *windows.SECURITY_DESCRIPTOR) error {
	if st, err := os.Lstat(dir); err != nil {
		return err
	} else if !st.IsDir() { // also a junction, which would lead us to somebody else's choice of folder
		return foreignFolder(dir)
	}
	now, err := windows.GetNamedSecurityInfo(dir, windows.SE_FILE_OBJECT, windows.OWNER_SECURITY_INFORMATION|windows.DACL_SECURITY_INFORMATION)
	if err != nil {
		return err
	}
	if now == nil { // a file system without owners
		return foreignFolder(dir)
	}
	owner, _, err := now.Owner()
	if err != nil {
		return err
	}
	ours := owner != nil && (owner.IsWellKnown(windows.WinLocalSystemSid) || owner.IsWellKnown(windows.WinBuiltinAdministratorsSid) ||
		!privileged() && owner.Equals(self))
	if !ours {
		return foreignFolder(dir)
	}
	if control, _, err := now.Control(); err != nil || control&windows.SE_DACL_PROTECTED != 0 {
		return err
	}
	dacl, _, err := sd.DACL()
	if err != nil {
		return err
	}
	return windows.SetNamedSecurityInfo(dir, windows.SE_FILE_OBJECT, windows.DACL_SECURITY_INFORMATION|windows.PROTECTED_DACL_SECURITY_INFORMATION, nil, nil, dacl, nil)
}
