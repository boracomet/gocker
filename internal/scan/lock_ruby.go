package scan

import "github.com/boracomet/gocker/internal/lazyre"

var gemLine = lazyre.New(`^    ([A-Za-z0-9][\w.-]*) \(([0-9][0-9A-Za-z.]*)(?:-[\w.-]+)?\)$`) // the end is the platform

// parseGemfile reads the GEM parts of Gemfile.lock. What a gem needs stands two spaces deeper and is no exact version.
func parseGemfile(l *lockFile) error {
	inGems := false
	return l.eachLine(func(n int, line string) {
		if line != "" && line[0] != ' ' {
			inGems = line == "GEM"
			return
		}
		if m := gemLine.FindStringSubmatch(line); inGems && m != nil {
			l.add(m[1], m[2], n, false)
		}
	})
}
