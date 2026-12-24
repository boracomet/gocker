// Command gocker is the panel, the deploy engine and the proxy in one program.
package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"os/signal"
	"runtime"
	"slices"
	"syscall"
	"time"

	"github.com/boracomet/gocker/internal/cli"
	"github.com/boracomet/gocker/internal/config"
	"github.com/boracomet/gocker/internal/core"
	"github.com/boracomet/gocker/internal/gitsrc"
	gruntime "github.com/boracomet/gocker/internal/runtime"
	"github.com/boracomet/gocker/internal/store"
	"github.com/boracomet/gocker/internal/update"
)

// version is set by the release build.
var version = "dev"

const (
	usageEN = `Gocker puts your apps online from a web panel.

  gocker                          start the panel (same as: gocker serve)
  gocker setup-token              show the address and code for the first sign-in
  gocker service install          run in the background and start with the machine
  gocker service enable|disable   start with the machine, or not
  gocker service uninstall|start|stop|restart|status
  gocker reset-password <email>   give somebody a new password
  gocker disable-2fa <email>      turn off two-step sign-in for somebody who lost their phone
  gocker backup <file.tar.gz>     save the panel's settings, people and keys
  gocker restore <file.tar.gz>    put a backup back (stop Gocker first)
  gocker wake                     let a panel that moved to another computer go on here
  gocker takeover                 make the standby on this machine the panel now
  gocker firewall off             open every port again, when your own rules shut you out
  gocker healthcheck              exit 0 when the panel answers
  gocker version

Settings come from the environment: GOCKER_DATA, GOCKER_ADDR (127.0.0.1:7878),
GOCKER_HTTP, GOCKER_HTTPS, GOCKER_HTTPS_PORT, GOCKER_FRONT, GOCKER_SECRET,
GOCKER_DB (postgres://name:password@host/database instead of a file).
See the README.

With a panel, here or on a server (gocker help <command> tells more):

`
	usageTR = `Gocker uygulamalarınızı bir web panelinden yayına alır.

  gocker                          paneli başlatır (gocker serve ile aynı)
  gocker setup-token              ilk giriş için adresi ve kodu gösterir
  gocker service install          arka planda çalıştırır, makineyle birlikte başlatır
  gocker service enable|disable   makineyle birlikte açılsın ya da açılmasın
  gocker service uninstall|start|stop|restart|status
  gocker reset-password <e-posta> birine yeni parola verir
  gocker disable-2fa <e-posta>    telefonunu kaybeden birinin iki adımlı girişini kapatır
  gocker backup <dosya.tar.gz>    panelin ayarlarını, kişilerini ve anahtarlarını kaydeder
  gocker restore <dosya.tar.gz>   bir yedeği geri yükler (önce Gocker'ı durdurun)
  gocker wake                     başka bilgisayara taşınan paneli burada yeniden açar
  gocker takeover                 bu makinedeki yedek paneli hemen asıl panel yapar
  gocker firewall off             kendi kurallarınız sizi dışarıda bıraktıysa bütün portları açar
  gocker healthcheck              panel yanıt veriyorsa 0 ile çıkar
  gocker version

Ayarlar ortam değişkenlerinden okunur: GOCKER_DATA, GOCKER_ADDR (127.0.0.1:7878),
GOCKER_HTTP, GOCKER_HTTPS, GOCKER_HTTPS_PORT, GOCKER_FRONT, GOCKER_SECRET,
GOCKER_DB (dosya yerine postgres://ad:parola@sunucu/veritabanı).
Ayrıntılar README dosyasında.

Buradaki ya da bir sunucudaki panelle (ayrıntı için: gocker help <komut>):

`
)

// say picks the language of the person at the terminal.
func say(en, tr string) string { return core.T(en, tr).In(cli.Locale()) }

func main() {
	if gruntime.RunHelper() { // started by ourselves to serve a folder of web pages
		return
	}
	if code, called := gitsrc.SSHHelper(); called { // git called us in place of ssh
		os.Exit(code)
	}
	slog.SetDefault(slog.New(slog.NewTextHandler(os.Stderr, nil)))
	slog.SetLogLoggerLevel(slog.LevelDebug) // package log is only used by Go's HTTP client, when a broken app talks out of turn
	if err := run(os.Args[1:]); err != nil {
		var exit *cli.ExitError // the client already said what went wrong
		if errors.As(err, &exit) {
			os.Exit(exit.Code)
		}
		fmt.Fprintln(os.Stderr, "gocker:", plain(err))
		os.Exit(1)
	}
}

// plain is the sentence for the person in front of the terminal: in their language when we have it,
// with the technical reason behind it, because here it helps and nobody else reads it.
func plain(err error) string {
	var e *core.Error
	if !errors.As(err, &e) {
		return err.Error()
	}
	s := e.Message.In(cli.Locale())
	if e.Err != nil {
		s += " (" + e.Err.Error() + ")"
	}
	return s
}

func run(args []string) error {
	cmd := "serve"
	if len(args) > 0 {
		cmd, args = args[0], args[1:]
	}
	switch cmd {
	case "version", "--version", "-v":
		fmt.Printf("gocker %s %s/%s", version, runtime.GOOS, runtime.GOARCH)
		if slices.Contains(args, update.AskSchema) {
			fmt.Printf(" schema %d", store.Steps())
		}
		fmt.Println()
		return nil
	case "help", "--help", "-h":
		if len(args) == 0 {
			fmt.Print(say(usageEN, usageTR), cli.Commands())
			return nil
		}
		cmd, args = args[0], []string{"--help"}
	}
	stopOn := []os.Signal{os.Interrupt, syscall.SIGTERM}
	if !signal.Ignored(syscall.SIGHUP) { // nohup asks to live on
		stopOn = append(stopOn, syscall.SIGHUP) // the terminal was closed
	}
	ctx, stop := signal.NotifyContext(context.Background(), stopOn...)
	defer stop()
	if handled, err := cli.Run(ctx, cli.Env{Args: append([]string{cmd}, args...), Stdin: os.Stdin, Stdout: os.Stdout, Stderr: os.Stderr, Version: version, LocalToken: localToken}); handled {
		return err
	}
	if slices.Contains(args, "--help") || slices.Contains(args, "-h") { // "gocker backup --help" must not write a file of that name
		fmt.Print(say(usageEN, usageTR), cli.Commands())
		return nil
	}
	cfg, err := config.Load()
	if err != nil {
		return err
	}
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
		a, err := arg("install|uninstall|enable|disable|start|stop|restart|status")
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
	case "wake":
		return wake(ctx, cfg)
	case "takeover":
		return takeOver(cfg)
	case "firewall":
		if a, err := arg("off"); err != nil || a != "off" {
			return errFirewall
		}
		return firewallOff(ctx, cfg)
	case "healthcheck":
		ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
		defer cancel()
		if c, err := installed(cfg); err == nil { // on Windows the service has settings of its own
			cfg = c
		}
		return healthcheck(ctx, cfg)
	}
	return fmt.Errorf(say("there is no command %q; see: gocker help", "%q diye bir komut yok; bakınız: gocker help"), cmd)
}
