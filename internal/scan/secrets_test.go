package scan

import (
	"encoding/base64"
	"encoding/json"
	"strings"
	"testing"
	"unicode/utf16"
)

func pem(kind, body string) string {
	return "-----BEGIN " + kind + "PRIVATE KEY-----\n" + body + "\n-----END " + kind + "PRIVATE KEY-----\n"
}

type sample struct{ name, title, severity, text, secret string }

func samples() []sample {
	awsID, awsKey := "AK"+"IA"+random(base32, 16, 1), random(alnum+"/+", 40, 2)
	discord := strings.TrimRight(base64.RawURLEncoding.EncodeToString([]byte("1"+random(digits, 17, 3))), "=")
	one := func(name, title, severity string, parts ...string) sample {
		v := strings.Join(parts, "")
		return sample{name, title, severity, "a := 1\nkey = \"" + v + "\"\n", v}
	}
	db := random(alnum, 14, 4)
	body := random(alnum+"+/", 64, 5)
	return []sample{
		{"private key", "Private key", Critical, "x\n" + pem("RSA ", body), body},
		{"private key in code", "Private key", Critical, "x\nk = \"" + strings.ReplaceAll(pem("", body), "\n", `\n`) + "\"", body},
		{"locked private key", "Private key", Medium, "x\n" + pem("ENCRYPTED ", body), body},
		{"aws", "AWS", Critical, "\nAWS_ACCESS_KEY_ID=" + awsID + "\nAWS_SECRET_ACCESS_KEY=" + awsKey + "\n", awsKey},
		one("github classic", "GitHub", Critical, "gh", "p_", random(alnum, 36, 6)),
		one("github fine", "GitHub", Critical, "github", "_pat_", random(alnum, 22, 7), "_", random(alnum, 59, 8)),
		one("gitlab", "GitLab", Critical, "gl", "pat-", random(alnum, 20, 9)),
		one("slack", "Slack token", High, "xo", "xb-", random(digits, 12, 10), "-", random(digits, 12, 11), "-", random(alnum, 24, 12)),
		one("slack webhook", "Slack webhook", Medium, "https://hooks.slack", ".com/services/T", random(base32, 9, 13), "/B", random(base32, 9, 14), "/", random(alnum, 24, 15)),
		one("stripe", "Stripe", Critical, "sk", "_live_", random(alnum, 24, 16)),
		one("google", "Google", Medium, "AI", "za", random(alnum+"-_", 34, 17), "x"),
		one("npm", "npm", Critical, "np", "m_", random(alnum, 36, 18)),
		one("pypi", "PyPI", Critical, "py", "pi-AgEIcHlwaS5vcmc", random(alnum, 90, 19)),
		one("sendgrid", "SendGrid", High, "S", "G.", random(alnum, 22, 20), ".", random(alnum, 43, 21)),
		one("telegram", "Telegram", High, random(digits[1:], 10, 22), ":A", "A", random(alnum, 33, 23)),
		one("discord", "Discord", High, discord, ".", random(alnum, 6, 24), ".", random(alnum, 38, 25)),
		one("openai", "OpenAI", High, "sk", "-proj-", random(alnum, 40, 26), "T3Blbk", "FJ", random(alnum, 40, 27)),
		one("anthropic", "Anthropic", High, "sk", "-ant-api03-", random(alnum, 93, 28), "AA"),
		{"database", "Database address", High, "x\nurl: postgres://app:" + db + "@db.shop.com:5432/shop", db},
		{"database with a driver", "Database address", High, "x\nurl: 'mongodb+srv://app:" + db + "@cluster0.shop.net/'", db},
		{"database inside", "Database address", Medium, "x\nurl: mysql://app:" + db + "@db/shop", db},
	}
}

func TestSecretsAreFound(t *testing.T) {
	for _, c := range samples() {
		t.Run(c.name, func(t *testing.T) {
			r := scanFiles(t, map[string]string{"src/app.txt": c.text})
			if len(r.Findings) != 1 {
				t.Fatalf("found:\n%s", brief(r.Findings))
			}
			f := r.Findings[0]
			if !strings.Contains(f.Title.EN, c.title) || f.Severity != c.severity || f.Kind != KindSecret || f.Line != 2 || f.File != "src/app.txt" {
				t.Errorf("got %s %q at %s:%d", f.Severity, f.Title.EN, f.File, f.Line)
			}
			raw, _ := json.Marshal(r)
			for i := 0; i+8 <= len(c.secret); i++ {
				if strings.Contains(string(raw), c.secret[i:i+8]) {
					t.Fatal("a part of the secret is in the report")
				}
			}
			for _, x := range []string{f.Title.TR, f.Detail.EN, f.Detail.TR, f.Fix.EN, f.Fix.TR} {
				if x == "" {
					t.Error("a sentence is missing")
				}
			}
			// The same key in a test folder is no reason to wake anybody up.
			r = scanFiles(t, map[string]string{"tests/app.txt": c.text, "README.md": c.text})
			if len(r.Findings) != 2 || r.Counts.Critical+r.Counts.High > 0 {
				t.Errorf("in tests and docs:\n%s", brief(r.Findings))
			}
		})
	}
}

func TestExamplesAreNotReported(t *testing.T) {
	id := "AK" + "IA" + random(base32, 16, 1)
	for name, text := range map[string]string{
		"documentation key":     "AWS_ACCESS_KEY_ID=AK" + "IAIOSFODNN7EXAMPLE\nAWS_SECRET_ACCESS_KEY=wJalrXUtnFEMI/K7MDENG/bPxRfiCY" + "EXAMPLEKEY",
		"key ID alone":          "id = " + id,
		"key ID and a commit":   "id = " + id + "\ncommit = " + random(hexes, 40, 2),
		"xxxx":                  "token = gh" + "p_" + strings.Repeat("x", 36),
		"row of letters":        "token = gh" + "p_abcdefghijklmnopqrstuvwxyz0123456789",
		"stripe test key":       "key = sk" + "_test_" + random(alnum, 24, 3),
		"part of a longer word": "sum = a" + "gh" + "p_" + random(alnum, 36, 4),
		"code that reads keys":  "if strings.HasPrefix(s, \"-----BEGIN " + "PRIVATE KEY-----\") { return parse(s) }",
		"public key":            "-----BEGIN PUBLIC KEY-----\n" + random(alnum, 64, 5),
		"cut private key":       pem("", "MIIEvQ..."),
		"telegram guide":        "token 110201543:A" + "AHdqTcvCH1vGWJxfSeofSAs0K5PALDsaw",
		"web token":             "jwt = " + base64.RawURLEncoding.EncodeToString([]byte(`{"alg":"HS256","typ":"JWT"}`)) + ".eyJzdWIiOiIxIn0." + random(alnum, 43, 6),
		"variable":              "postgres://app:${DB_PASSWORD}@db.shop.com/x\nmysql://root:$PASS@db.shop.com/x\nredis://:{{ pw }}@r.shop.com\nmysql://u:{password}@h.shop.com\npostgres://u:%s@h.shop.com",
		"default password":      "postgres://postgres:postgres@db.shop.com/x\nmysql://root:my-secret-pw1@db.shop.com\npostgres://user:password123@db.shop.com\nredis://default:changeme@r.shop.com",
		"local database":        "postgres://app:" + random(alnum, 14, 7) + "@localhost:5432/x\nmysql://app:" + random(alnum, 14, 7) + "@127.0.0.1/x",
		"example host":          "postgres://app:" + random(alnum, 14, 7) + "@db.example.com/x",
		"no password":           "postgres://db.shop.com:5432/shop?mail=a@b.com",
		"web address":           "https://app:" + random(alnum, 14, 7) + "@shop.com/",
	} {
		t.Run(name, func(t *testing.T) {
			if r := scanFiles(t, map[string]string{"main.go": text}); len(r.Findings) > 0 {
				t.Errorf("false alarm: %s %q", brief(r.Findings), r.Findings[0].Title.EN)
			}
		})
	}
}

func TestFirebaseKeyIsMeantToBePublic(t *testing.T) {
	text := `const c = { apiKey: "AI` + `za` + random(alnum, 35, 1) + `", authDomain: "shop.firebaseapp.com" }`
	r := scanFiles(t, map[string]string{"web.js": text})
	if len(r.Findings) != 1 || r.Findings[0].Severity != Low {
		t.Errorf("got:\n%s", brief(r.Findings))
	}
}

func TestEnvFile(t *testing.T) {
	real := random(alnum, 32, 1)
	for name, c := range map[string]struct {
		file, text string
		line       int // 0 = nothing found
	}{
		"real":              {".env", "PORT=3000\n# note\nexport SESSION_SECRET=\"" + real + "\" # main\n", 3},
		"production":        {"apps/web/.env.production", "API_KEY=" + real, 1},
		"named":             {"prod.env", "DB_PASSWORD='" + real + "'", 1},
		"example file":      {".env.example", "API_KEY=" + real, 0},
		"placeholders":      {".env", "API_KEY=your-api-key\nDB_PASSWORD=changeme\nJWT_SECRET=mysupersecretkey\nTOKEN=\nAPP_KEY=${KEY}\nADMIN_PASSWORD=password123\nX_SECRET=<fill in>", 0},
		"public by design":  {".env", "NEXT_PUBLIC_API_KEY=" + real + "\nVITE_TOKEN=" + real, 0},
		"not a secret name": {".env", "BUILD_ID=" + real, 0},
		"test keys":         {".env", "STRIPE_SECRET_KEY=sk" + "_test_" + real, 0},
		"encrypted":         {".env", "API_KEY=\"encrypted:" + real + "\"", 0},
		"file name":         {".env", "TLS_PRIVATE_KEY=/run/secrets/tls.key\nSSH_PRIVATE_KEY=./id", 0},
	} {
		t.Run(name, func(t *testing.T) {
			r := scanFiles(t, map[string]string{c.file: c.text})
			if c.line == 0 {
				if len(r.Findings) > 0 {
					t.Errorf("false alarm: %q", r.Findings[0].Title.EN)
				}
				return
			}
			if len(r.Findings) != 1 || r.Findings[0].Line != c.line || r.Findings[0].Severity != High {
				t.Fatalf("got:\n%s", brief(r.Findings))
			}
			if raw, _ := json.Marshal(r); strings.Contains(string(raw), real[:8]) {
				t.Error("the value is in the report")
			}
		})
	}
}

// Windows PowerShell writes UTF-16 when a command's output goes into a file.
func TestWideText(t *testing.T) {
	b := []byte{0xff, 0xfe}
	for _, u := range utf16.Encode([]rune("ü\nTOKEN=gh" + "p_" + random(alnum, 36, 1))) {
		b = append(b, byte(u), byte(u>>8))
	}
	r := scanFiles(t, map[string]string{"notes.txt": string(b)})
	if len(r.Findings) != 1 || r.Findings[0].Line != 2 {
		t.Errorf("got:\n%s", brief(r.Findings))
	}
}

func TestKeyStaysWhenLinesMove(t *testing.T) {
	line := "t = gh" + "p_" + random(alnum, 36, 1) + "\n"
	a := scanFiles(t, map[string]string{"a.py": line}).Findings
	b := scanFiles(t, map[string]string{"a.py": "\n\n" + line + "t = gh" + "p_" + random(alnum, 36, 2) + "\n"}).Findings
	c := scanFiles(t, map[string]string{"b.py": line}).Findings
	if len(a) != 1 || len(b) != 1 || len(c) != 1 {
		t.Fatalf("%d, %d and %d findings", len(a), len(b), len(c))
	}
	if a[0].Key != b[0].Key || b[0].Line != 3 {
		t.Errorf("key %s became %s at line %d", a[0].Key, b[0].Key, b[0].Line)
	}
	if !strings.Contains(b[0].Detail.EN, "2 times") {
		t.Errorf("the second one is not mentioned: %s", b[0].Detail.EN)
	}
	if a[0].Key == c[0].Key {
		t.Error("two files share a key")
	}
}
