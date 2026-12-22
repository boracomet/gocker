package runtime

import "os/exec"

func sessionOf(pid int) int { return pid }

func ownSession(*exec.Cmd) {}
