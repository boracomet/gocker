package runtime

import (
	"errors"
	"os"
	"strconv"
	"strings"
)

// systemStart tells one run of a program from every other one. Linux counts from the boot, so the start of the
// machine is part of it. Clock time would not do: it shifts when the clock is corrected after the boot.
func systemStart(pid int) (string, error) {
	stat, err := os.ReadFile("/proc/" + strconv.Itoa(pid) + "/stat")
	if err != nil {
		return "", err
	}
	boot, err := os.ReadFile("/proc/sys/kernel/random/boot_id")
	if err != nil {
		return "", err
	}
	// The second field is the name in brackets, and it may contain spaces and brackets itself.
	rest := string(stat)
	fields := strings.Fields(rest[strings.LastIndexByte(rest, ')')+1:])
	const start = 22 - 3 // the 22nd field, counted from the third
	if len(fields) <= start {
		return "", errors.New("unexpected content of /proc/<pid>/stat")
	}
	return strings.TrimSpace(string(boot)) + "/" + fields[start], nil
}
