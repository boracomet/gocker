package scan

import (
	"math"
	"strings"
)

// The weights of https://www.first.org/cvss/v3.1/specification-document, section 7.4.
var cvssWeights = map[string]map[string]float64{
	"AV": {"N": 0.85, "A": 0.62, "L": 0.55, "P": 0.2},
	"AC": {"L": 0.77, "H": 0.44},
	"PR": {"N": 0.85, "L": 0.62, "H": 0.27},
	"UI": {"N": 0.85, "R": 0.62},
	"C":  {"H": 0.56, "L": 0.22, "N": 0},
	"I":  {"H": 0.56, "L": 0.22, "N": 0},
	"A":  {"H": 0.56, "L": 0.22, "N": 0},
}

// cvssBase works out the base score of a CVSS 3.0 or 3.1 vector.
func cvssBase(vector string) (score float64, ok bool) {
	rest, ok := strings.CutPrefix(vector, "CVSS:3.1/")
	if !ok {
		if rest, ok = strings.CutPrefix(vector, "CVSS:3.0/"); !ok {
			return 0, false
		}
	}
	w, scope := map[string]float64{}, ""
	for part := range strings.SplitSeq(rest, "/") {
		name, value, _ := strings.Cut(part, ":")
		if name == "S" {
			scope = value
			continue
		}
		weights, base := cvssWeights[name]
		if !base {
			continue // temporal and environmental parts do not belong to the base score
		}
		x, known := weights[value]
		if _, twice := w[name]; !known || twice {
			return 0, false
		}
		if w[name] = x; name == "PR" && value != "N" && strings.Contains("/"+rest+"/", "/S:C/") {
			w[name] = map[string]float64{"L": 0.68, "H": 0.5}[value]
		}
	}
	if len(w) != len(cvssWeights) || scope != "U" && scope != "C" {
		return 0, false
	}
	iss := 1 - (1-w["C"])*(1-w["I"])*(1-w["A"])
	impact := 6.42 * iss
	if scope == "C" {
		impact = 7.52*(iss-0.029) - 3.25*math.Pow(iss-0.02, 15)
	}
	if impact <= 0 {
		return 0, true
	}
	sum := impact + 8.22*w["AV"]*w["AC"]*w["PR"]*w["UI"]
	if scope == "C" {
		sum *= 1.08
	}
	return roundUp(min(sum, 10)), true
}

// roundUp is the Roundup function of the specification, which avoids surprises of floating point numbers.
func roundUp(x float64) float64 {
	n := int(math.Round(x * 100000))
	if n%10000 == 0 {
		return float64(n) / 100000
	}
	return float64(n/10000+1) / 10
}

func severityOfScore(score float64) string {
	switch {
	case score >= 9:
		return Critical
	case score >= 7:
		return High
	case score >= 4:
		return Medium
	}
	return Low
}
