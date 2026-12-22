package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"time"

	"github.com/boracomet/gocker/internal/auth"
	"github.com/boracomet/gocker/internal/backup"
	"github.com/boracomet/gocker/internal/config"
)

// people opens the database for one command. It is safe while the panel runs.
func people(cfg config.Config) (*auth.Service, func(), error) {
	st, err := openStore(cfg)
	if err != nil {
		return nil, nil, err
	}
	s, err := auth.New(auth.Options{Store: st, DataDir: cfg.DataDir, PanelURL: func() string { return "http://" + cfg.PanelAddr }})
	if err != nil {
		_ = st.Close()
		return nil, nil, err
	}
	return s, func() { _ = st.Close() }, nil
}

func printSetup(ctx context.Context, cfg config.Config) error {
	s, done, err := people(cfg)
	if err != nil {
		return err
	}
	defer done()
	token, needed, err := s.SetupToken(ctx)
	if err != nil {
		return err
	}
	if !needed {
		fmt.Printf("The panel is already set up. Open http://%s and sign in.\n", cfg.PanelAddr)
		return nil
	}
	printWelcome(cfg, token)
	return nil
}

func printWelcome(cfg config.Config, token string) {
	host, port, _ := net.SplitHostPort(cfg.PanelAddr)
	if ip := net.ParseIP(host); host == "" || ip != nil && ip.IsUnspecified() {
		host = "127.0.0.1"
	}
	fmt.Printf(`
  Open this address in your browser to create your account:
  Hesabınızı oluşturmak için bu adresi tarayıcınızda açın:

    http://%s/#/setup?token=%s

  Is this a remote server? Run this on your own computer first and keep it open:
  Uzak bir sunucu mu? Önce kendi bilgisayarınızda bunu çalıştırıp açık bırakın:

    ssh -L %s:127.0.0.1:%s YOUR-USER@YOUR-SERVER

`, net.JoinHostPort(host, port), url.QueryEscape(token), port, port)
}

// waitAndPrintSetup gives a service that was just started a moment to come up.
func waitAndPrintSetup(cfg config.Config) error {
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	for healthcheck(ctx, cfg) != nil {
		select {
		case <-ctx.Done():
			return errors.New("the service was installed but the panel does not answer yet; try: gocker service status")
		case <-time.After(300 * time.Millisecond):
		}
	}
	return printSetup(context.Background(), cfg)
}

func resetPassword(ctx context.Context, cfg config.Config, email string) error {
	s, done, err := people(cfg)
	if err != nil {
		return err
	}
	defer done()
	p, err := s.ResetPassword(ctx, email)
	if err != nil {
		return err
	}
	fmt.Printf("New password for %s: %s\nSign in with it and change it in Settings.\n", email, p)
	return nil
}

func disableTwoFactor(ctx context.Context, cfg config.Config, email string) error {
	s, done, err := people(cfg)
	if err != nil {
		return err
	}
	defer done()
	if err := s.DisableTwoFactor(ctx, email); err != nil {
		return err
	}
	fmt.Printf("Two-step sign-in is off for %s.\n", email)
	return nil
}

func writeBackup(ctx context.Context, cfg config.Config, file string) (err error) {
	st, err := openStore(cfg)
	if err != nil {
		return err
	}
	defer st.Close()
	f, err := os.OpenFile(file, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return err
	}
	defer func() {
		if cerr := f.Close(); err == nil {
			err = cerr
		}
		if err != nil {
			_ = os.Remove(file) // half a backup is worse than none
		}
	}()
	if err := backup.New(backup.Options{Store: st, DataDir: cfg.DataDir}).WriteBackup(ctx, f); err != nil {
		return err
	}
	fmt.Printf("Saved to %s. It contains your encryption key: keep it as safe as a password.\n", file)
	return nil
}

func restoreBackup(cfg config.Config, file string) error {
	if err := os.MkdirAll(cfg.DataDir, 0o700); err != nil {
		return err
	}
	if err := backup.RestorePanel(file, cfg.DataDir); err != nil {
		return err
	}
	fmt.Println("Restored. Start Gocker again; apps with stored data keep the data that is on this machine.")
	return nil
}

func healthcheck(ctx context.Context, cfg config.Config) error {
	_, port, err := net.SplitHostPort(cfg.PanelAddr)
	if err != nil {
		return err
	}
	host, _, _ := net.SplitHostPort(cfg.PanelAddr)
	if ip := net.ParseIP(host); host == "" || ip != nil && ip.IsUnspecified() {
		host = "127.0.0.1"
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://"+net.JoinHostPort(host, port)+"/healthz", nil)
	if err != nil {
		return err
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 1024))
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("the panel answered %s", resp.Status)
	}
	return nil
}
