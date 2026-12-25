// Package core holds the types and interfaces every Gocker module shares.
// It imports only the standard library and the languages.
package core

import (
	"crypto/rand"
	"encoding/base32"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/boracomet/gocker/internal/lang"
	"github.com/boracomet/gocker/internal/lazyre"
)

// Text is a short human sentence in every language Gocker speaks.
// It is sent to the browser as is; the page picks the user's language. English and Turkish are ready to read.
// The other languages are looked up by the English sentence, or by Key when the sentence has values in it.
type Text struct {
	EN   string `json:"en"`
	TR   string `json:"tr"`
	Key  string `json:"key,omitempty"`  // the English sentence with {0}, {1}… where values stand
	Args []Arg  `json:"args,omitempty"` // those values
}

// UnmarshalJSON starts from nothing, so that parts an answer leaves out do not survive from an earlier one.
func (t *Text) UnmarshalJSON(b []byte) error {
	type plain Text
	var p plain
	if err := json.Unmarshal(b, &p); err != nil {
		return err
	}
	*t = Text(p)
	return nil
}

// Arg is a value inside a sentence: words that are the same in every language, or a Text of its own.
type Arg struct {
	Plain string
	Text  *Text
}

func (a Arg) MarshalJSON() ([]byte, error) {
	if a.Text != nil {
		return json.Marshal(a.Text)
	}
	return json.Marshal(a.Plain)
}

func (a *Arg) UnmarshalJSON(b []byte) error {
	if len(b) > 0 && b[0] == '{' {
		a.Text = new(Text)
		return json.Unmarshal(b, a.Text)
	}
	return json.Unmarshal(b, &a.Plain)
}

// T builds a Text. Both sentences must stand in the code as they are, so that the translations can be checked;
// a sentence with values in it needs Tf.
func T(en, tr string) Text { return Text{EN: en, TR: tr} }

// Plain is a Text for words that are the same in every language, such as the name of an app.
func Plain(s string) Text { return Text{EN: s, TR: s, Key: "{0}", Args: []Arg{{Plain: s}}} }

// Number is a number with the decimal sign of each language that differs from English.
func Number(v float64, digits int) Text {
	n := strconv.FormatFloat(v, 'f', digits, 64)
	return Text{EN: n, TR: strings.Replace(n, ".", ",", 1)}
}

// Tf builds a Text whose two formats take the same arguments in the same order. An argument may be a Text.
func Tf(enFormat, trFormat string, args ...any) Text {
	key, verbs := Template(enFormat)
	t := Text{Key: key, Args: make([]Arg, len(args))}
	en, tr := make([]any, len(args)), make([]any, len(args))
	for i, a := range args {
		en[i], tr[i] = a, a
		if in, ok := a.(Text); ok {
			en[i], tr[i], t.Args[i].Text = in.EN, in.TR, &in
			continue
		}
		verb := verbs[i]
		if verb == "" {
			verb = "%v"
		}
		t.Args[i].Plain = fmt.Sprintf(verb, a)
	}
	t.EN, t.TR = fmt.Sprintf(enFormat, en...), fmt.Sprintf(trFormat, tr...)
	return t
}

// Join puts texts after each other, with sep between them. Empty ones are left out.
func Join(sep string, texts ...Text) Text {
	texts = slices.DeleteFunc(slices.Clone(texts), Text.IsZero)
	switch len(texts) {
	case 0:
		return Text{}
	case 1:
		return texts[0]
	}
	var t Text
	for i, one := range texts {
		if i > 0 {
			t.EN, t.TR, t.Key = t.EN+sep, t.TR+sep, t.Key+sep
		}
		t.EN, t.TR, t.Key = t.EN+one.EN, t.TR+one.TR, t.Key+"{"+strconv.Itoa(i)+"}"
		t.Args = append(t.Args, Arg{Text: &one})
	}
	return t
}

// Template turns a format such as "%s has %[2]d apps" into "{0} has {1} apps" and tells the verb of every argument.
func Template(format string) (template string, verbs map[int]string) {
	verbs = map[int]string{}
	next := 0
	return verbPattern.ReplaceAllStringFunc(format, func(m string) string {
		if m == "%%" {
			return "%"
		}
		p := verbPattern.FindStringSubmatch(m)
		if p[2] != "" {
			next, _ = strconv.Atoi(p[2])
			next--
		}
		n := next
		next++
		if verbs[n] == "" {
			verbs[n] = "%" + p[1] + p[3]
		}
		return "{" + strconv.Itoa(n) + "}"
	}), verbs
}

var verbPattern = lazyre.New(`%%|%([-+# 0-9.]*)(?:\[(\d+)\])?([a-zA-Z])`)

// In returns the sentence for a language, or in English when Gocker does not have it in that language.
func (t Text) In(locale string) string {
	code := lang.Match(locale)
	switch {
	case code == "tr" && t.TR != "":
		return t.TR
	case code == "" || code == "en" || code == "tr":
		return t.EN
	case t.Key == "":
		if s := lang.Lookup(code, t.EN); s != "" {
			return s
		}
		return t.EN
	}
	s := lang.Lookup(code, t.Key)
	if s == "" {
		s = t.Key
	}
	pairs := make([]string, 0, 2*len(t.Args))
	for i, a := range t.Args {
		value := a.Plain
		if a.Text != nil {
			value = a.Text.In(code)
		}
		pairs = append(pairs, "{"+strconv.Itoa(i)+"}", value)
	}
	return strings.NewReplacer(pairs...).Replace(s) // in one pass, so a value cannot bring a placeholder of its own
}

// IsZero reports whether no text was set.
func (t Text) IsZero() bool { return t.EN == "" && t.TR == "" }

// Error is an error that is safe to show to the person using the panel.
// Anything that is not an *Error is logged and shown as a generic failure.
type Error struct {
	Status  int    // HTTP status
	Code    string // stable, snake_case
	Message Text
	Field   string // the form field it belongs to, if any
	Err     error  // internal cause: logged, never sent
}

func (e *Error) Error() string {
	if e.Err != nil {
		return e.Code + ": " + e.Message.EN + ": " + e.Err.Error()
	}
	return e.Code + ": " + e.Message.EN
}

func (e *Error) Unwrap() error { return e.Err }

// Is matches two *Error values by code, so errors.Is(err, core.ErrNotFound) works.
func (e *Error) Is(target error) bool {
	var t *Error
	return errors.As(target, &t) && t.Code == e.Code
}

// With returns a copy that carries an internal cause.
func (e *Error) With(cause error) *Error { c := *e; c.Err = cause; return &c }

// Bad is a 400 for one form field.
func Bad(field, code string, msg Text) *Error {
	return &Error{Status: 400, Code: code, Message: msg, Field: field}
}

// Conflict is a 409.
func Conflict(code string, msg Text) *Error {
	return &Error{Status: 409, Code: code, Message: msg}
}

// Unavailable is a 503: something the request needs is not running.
func Unavailable(code string, msg Text) *Error {
	return &Error{Status: 503, Code: code, Message: msg}
}

var (
	ErrNotFound     = &Error{Status: 404, Code: "not_found", Message: T("We could not find that.", "Bunu bulamadık.")}
	ErrUnauthorized = &Error{Status: 401, Code: "unauthorized", Message: T("Please sign in.", "Lütfen giriş yapın.")}
	ErrForbidden    = &Error{Status: 403, Code: "forbidden", Message: T("Your role does not allow this.", "Rolünüz buna izin vermiyor.")}
	ErrNoTunnel     = &Error{Status: 409, Code: "no_tunnel", Field: "host", Message: T("The permanent tunnel only works for domains at Cloudflare. For this domain Gocker can make a DNS record that leads straight to your machine.", "Kalıcı tünel yalnızca Cloudflare’deki alan adlarıyla çalışır. Bu alan adı için Gocker, doğrudan makinenize götüren bir DNS kaydı oluşturabilir.")}
	ErrNoDomain     = &Error{Status: 400, Code: "domain_not_connected", Field: "host", Message: T("This name belongs to no domain of a connected account.", "Bu ad, bağlı hesaplardaki hiçbir alan adına ait değil.")}
	ErrTooMany      = &Error{Status: 429, Code: "too_many_requests", Message: T("Too many attempts. Please wait a little.", "Çok fazla deneme. Lütfen biraz bekleyin.")}
)

var idEncoding = base32.NewEncoding("abcdefghijkmnpqrstuvwxyz23456789").WithPadding(base32.NoPadding)

// NewID returns a random identifier such as "app_k3v9…".
func NewID(prefix string) string {
	b := make([]byte, 10)
	_, _ = rand.Read(b) // crypto/rand.Read never fails since Go 1.24
	return prefix + "_" + idEncoding.EncodeToString(b)
}

// NewSecret returns n random bytes as lower-case text, for tokens.
func NewSecret(n int) string {
	b := make([]byte, n)
	_, _ = rand.Read(b)
	return idEncoding.EncodeToString(b)
}

// Now is the current time in the form the database and the API use: unix milliseconds.
func Now() int64 { return time.Now().UnixMilli() }

// JSON is how a column keeps a sentence; "" for none.
func (t Text) JSON() string {
	if t.IsZero() {
		return ""
	}
	raw, _ := json.Marshal(t) // strings only
	return string(raw)
}

// ReadText is the way back.
func ReadText(s string) (t Text, err error) {
	if s != "" {
		err = json.Unmarshal([]byte(s), &t)
	}
	return t, err
}
