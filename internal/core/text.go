// Package core holds the types and interfaces every Gocker module shares.
// It imports only the standard library.
package core

import (
	"crypto/rand"
	"encoding/base32"
	"errors"
	"fmt"
	"strings"
	"time"
)

// Text is a short human sentence in every language the panel speaks.
// It is sent to the browser as is; the page picks the user's language.
type Text struct {
	EN string `json:"en"`
	TR string `json:"tr"`
}

// T builds a Text.
func T(en, tr string) Text { return Text{EN: en, TR: tr} }

// Tf builds a Text whose two formats take the same arguments in the same order.
func Tf(en, tr string, args ...any) Text {
	return Text{EN: fmt.Sprintf(en, args...), TR: fmt.Sprintf(tr, args...)}
}

// In returns the sentence for a locale ("tr" or anything else for English).
func (t Text) In(locale string) string {
	if strings.HasPrefix(locale, "tr") && t.TR != "" {
		return t.TR
	}
	return t.EN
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
