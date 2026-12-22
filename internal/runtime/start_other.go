//go:build !linux

package runtime

import (
	"strconv"

	"github.com/shirou/gopsutil/v4/process"
)

// systemStart tells one run of a program from every other one.
func systemStart(pid int) (string, error) {
	at, err := (&process.Process{Pid: int32(pid)}).CreateTime()
	return strconv.FormatInt(at, 10), err
}
