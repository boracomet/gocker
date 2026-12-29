package cli

import (
	"context"
	"net/http"
	"net/url"
	"strings"

	"github.com/boracomet/gocker/internal/tui"
)

// screenClient is the signed-in connection as the full-screen view uses it.
type screenClient struct{ p *panel }

func (c screenClient) Call(ctx context.Context, method, path string, in, out any) error {
	_, err := c.p.call(ctx, method, path, in, out)
	return err
}

func (c screenClient) Stream(ctx context.Context, path string, emit func(name string, data []byte) bool) error {
	_, err := c.p.stream(ctx, http.MethodGet, path, nil, func() { emit("", nil) }, func(e event) bool { return emit(e.name, e.data) })
	return err
}

func (s *session) tui(ctx context.Context, _ input) error {
	if !s.keyboard || !s.out.screen {
		return problem("no_terminal", "This needs a terminal with a keyboard. For scripts there are commands such as: gocker apps --json", "Bunun için klavyesi olan bir terminal gerekir. Betikler için şunun gibi komutlar var: gocker apps --json")
	}
	if err := s.signedIn(); err != nil {
		return err
	}
	return tui.Run(ctx, tui.Options{
		Client: screenClient{s.panel}, Address: s.panel.address, Locale: s.locale, Input: s.Stdin, Output: s.Stdout,
		Clean: func(text string, colours bool) string { return s.hide(clean(text, colours)) },
		Open:  func(address string) error { return s.show(ctx, address) },
		Speak: remember,
	})
}

// show opens an address in the browser. It fails when the address or this machine is not made for that.
func (s *session) show(ctx context.Context, address string) error {
	u, err := webAddress(address)
	if err != nil {
		return err
	}
	if isLocalName(u.Hostname()) && !s.appsAreHere(ctx, u) || !s.desktop() {
		return problem("no_browser", "The browser could not be opened. Open the address yourself.", "Tarayıcı açılamadı. Adresi kendiniz açın.")
	}
	return s.browse(u.String())
}

// webAddress accepts only what a browser should get from a panel.
func webAddress(address string) (*url.URL, error) {
	u, err := url.Parse(address)
	if err != nil || u.Scheme != "http" && u.Scheme != "https" || u.Host == "" || strings.ContainsFunc(address, unsafeRune) {
		return nil, errNotGocker
	}
	return u, nil
}
