// Command gocker is the panel, the deploy engine and the proxy in one program.
package main

import (
	"context"
	"fmt"
	"log/slog"
	"os"
	"os/signal"
	"runtime"
	"syscall"
	"time"

	"github.com/boracomet/gocker/internal/config"
)

// version is set by the release build.
var version = "dev"

const usage = `Gocker puts your apps online from a web panel.

  gocker                          start the panel (same as: gocker serve)
  gocker setup-token              show the address and code for the first sign-in
  gocker service install          run in the background and start with the machine
  gocker service uninstall|start|stop|restart|status
  gocker reset-password <email>   give somebody a new password
  gocker disable-2fa <email>      turn off two-step sign-in for somebody who lost their phone
  gocker backup <file.tar.gz>     save the panel's settings, people and keys
  gocker restore <file.tar.gz>    put a backup back (stop Gocker first)
  gocker healthcheck              exit 0 when the panel answers
  gocker version

Settings come from the environment: GOCKER_DATA, GOCKER_ADDR (127.0.0.1:7878),
GOCKER_HTTP, GOCKER_HTTPS, GOCKER_SECRET. See the README.
`

func main() {
	slog.SetDefault(slog.New(slog.NewTextHandler(os.Stderr, nil)))
	if err := run(os.Args[1:]); err != nil {
		fmt.Fprintln(os.Stderr, "gocker:", err)
		os.Exit(1)
	}
}

func run(args []string) error {
	cmd := "serve"
	if len(args) > 0 {
		cmd, args = args[0], args[1:]
	}
	switch cmd {
	case "version", "--version", "-v":
		fmt.Printf("gocker %s %s/%s\n", version, runtime.GOOS, runtime.GOARCH)
		return nil
	case "help", "--help", "-h":
		fmt.Print(usage)
		return nil
	}
	cfg, err := config.Load()
	if err != nil {
		return err
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	arg := func(what string) (string, error) {
		if len(args) != 1 {
			return "", fmt.Errorf("usage: gocker %s <%s>", cmd, what)
		}
		return args[0], nil
	}
	switch cmd {
	case "serve":
		return serveOrService(ctx, cfg)
	case "service":
		a, err := arg("install|uninstall|start|stop|restart|status")
		if err != nil {
			return err
		}
		return controlService(cfg, a)
	case "setup-token":
		return printSetup(ctx, cfg)
	case "reset-password":
		email, err := arg("email")
		if err != nil {
			return err
		}
		return resetPassword(ctx, cfg, email)
	case "disable-2fa":
		email, err := arg("email")
		if err != nil {
			return err
		}
		return disableTwoFactor(ctx, cfg, email)
	case "backup":
		file, err := arg("file.tar.gz")
		if err != nil {
			return err
		}
		return writeBackup(ctx, cfg, file)
	case "restore":
		file, err := arg("file.tar.gz")
		if err != nil {
			return err
		}
		return restoreBackup(cfg, file)
	case "healthcheck":
		ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
		defer cancel()
		return healthcheck(ctx, cfg)
	}
	fmt.Fprint(os.Stderr, usage)
	return fmt.Errorf("unknown command %q", cmd)
}
