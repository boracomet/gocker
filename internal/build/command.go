package build

import (
	"bytes"
	"encoding/json"
	"slices"
	"strings"
	"unicode"

	"github.com/boracomet/gocker/internal/core"
)

const maxCommand = 4096

// CheckCommand refuses commands that could not be written on one line of a Dockerfile.
// A line break there would start a new instruction.
func CheckCommand(field, cmd string) error {
	if len(cmd) > maxCommand {
		return core.Bad(field, "command_too_long", core.T(
			"This command is too long. Put it into a script in your repository and run the script.",
			"Bu komut çok uzun. Komutu deponuzdaki bir betiğe koyun ve betiği çalıştırın."))
	}
	if strings.ContainsFunc(cmd, func(r rune) bool {
		return r != '\t' && (unicode.IsControl(r) || r == '\u2028' || r == '\u2029' || r == unicode.ReplacementChar)
	}) {
		return core.Bad(field, "command_one_line", core.T(
			"Write the command on one line. Join several commands with && between them.",
			"Komutu tek satırda yazın. Birden fazla komutu aralarına && koyarak birleştirin."))
	}
	return nil
}

// withEnv sets variables for one command.
func withEnv(goos string, vars []string, cmd string) string {
	if goos != "windows" {
		return strings.Join(append(slices.Clone(vars), cmd), " ")
	}
	for _, kv := range slices.Backward(vars) {
		cmd = `set "` + kv + `" && ` + cmd
	}
	return cmd
}

// withDevPackages makes sure that an install command also brings the tools of the build. Package managers
// leave them out when the app's variables hold NODE_ENV=production.
func withDevPackages(goos, install string) string {
	if goos == "windows" {
		return `(set "NODE_ENV=" & ` + install + ")" // not &&: set fails when there is no such variable
	}
	return "NODE_ENV= " + install
}

// shellForm returns the JSON form of an instruction's arguments: ["sh","-c","<cmd>"].
// Docker reads it as data, so nothing inside cmd can become an instruction.
func shellForm(cmd string) string { return jsonList("sh", "-c", cmd) }

func jsonList(items ...string) string {
	var b bytes.Buffer
	e := json.NewEncoder(&b)
	e.SetEscapeHTML(false) // keep && readable
	_ = e.Encode(items)    // strings always encode
	return strings.TrimSpace(b.String())
}
