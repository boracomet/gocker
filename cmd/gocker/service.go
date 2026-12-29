package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"runtime"

	"github.com/kardianos/service"

	"github.com/boracomet/gocker/internal/cli"
	"github.com/boracomet/gocker/internal/config"
	"github.com/boracomet/gocker/internal/recent"
	gservice "github.com/boracomet/gocker/internal/service"
)

// program lets the system's service manager start and stop Gocker.
type program struct {
	cfg    config.Config
	cancel context.CancelFunc
	done   chan error
}

func (p *program) Start(s service.Service) error {
	ctx, cancel := context.WithCancel(context.Background())
	p.cancel = cancel
	p.done = make(chan error, 1)
	go func() {
		err := serveWithLog(ctx, p.cfg)
		p.done <- err
		if err != nil && ctx.Err() == nil {
			var logged *cli.ExitError
			if !errors.As(err, &logged) { // no log file yet: the event log of Windows is all there is
				if l, lerr := s.Logger(nil); lerr == nil {
					_ = l.Error(err)
				}
			}
			os.Exit(1) // the service manager starts it again
		}
	}()
	return nil
}

func (p *program) Stop(service.Service) error {
	p.cancel()
	return <-p.done
}

// ownService: a normal user on macOS or Linux gets a service of their own; administrators get a system one.
// windowless tells that nobody would see a window that Gocker opens.
func windowless() bool { return runtime.GOOS == "windows" && !service.Interactive() }

func ownService() bool { return runtime.GOOS != "windows" && os.Geteuid() != 0 }

// unitOf describes the service that runs the program exe with the settings of this moment.
func unitOf(cfg config.Config, exe string) gservice.Unit {
	own := ownService()
	env := map[string]string{}
	for _, k := range []string{"GOCKER_DATA", "GOCKER_ADDR", "GOCKER_HTTP", "GOCKER_HTTPS", "GOCKER_HTTPS_PORT", "GOCKER_FRONT", "GOCKER_ALLOW_PRIVATE_GIT", "DOCKER_HOST"} {
		if v := os.Getenv(k); v != "" {
			env[k] = v
		}
	}
	if env["GOCKER_DATA"] != "" {
		env["GOCKER_DATA"] = cfg.DataDir // a service does not start in the folder of today
	}
	if runtime.GOOS == "windows" {
		env["GOCKER_SERVICE"] = "1" // a service has no user folder: keep the data in ProgramData
	}
	if own {
		env["PATH"] = os.Getenv("PATH") // launchd and systemd start user services with an almost empty PATH
	}
	return gservice.Unit{Description: "Gocker panel, deploy engine and proxy", Exe: exe, Own: own, Env: env}
}

// newService is the service of this machine. exe is its program, "" for this one.
func newService(cfg config.Config, exe string) (service.Service, error) {
	if exe == "" {
		var err error
		if exe, err = os.Executable(); err != nil {
			return nil, err
		}
	}
	unit := unitOf(cfg, exe)
	own, env := unit.Own, unit.Env
	option := service.KeyValue{"UserService": own, "RunAtLoad": true, "KeepAlive": true, "OnFailure": "restart", "OnFailureDelayDuration": "5s"}
	switch service.Platform() {
	case "linux-systemd":
		option["SystemdScript"] = unit.Systemd()
	case "freebsd":
		option["SysvScript"] = unit.FreeBSD()
	case "linux-openrc", "unix-systemv": // the library writes "export NAME=value" into a shell script
		for k, v := range env {
			env[k] = gservice.ShellQuote(v)
		}
	}
	return service.New(&program{cfg: cfg}, &service.Config{
		Name: "gocker", DisplayName: "Gocker", Description: unit.Description, Executable: exe, Arguments: []string{"serve"}, EnvVars: env, Option: option,
	})
}

func serveOrService(ctx context.Context, cfg config.Config) error {
	if service.Interactive() || gservice.KeepsOutput(service.Platform()) {
		return serve(ctx, cfg)
	}
	if runtime.GOOS != "windows" {
		gservice.Trim(gservice.FreeBSDOutput)
		return serveWithLog(ctx, cfg)
	}
	s, err := newService(cfg, "")
	if err != nil {
		return err
	}
	return s.Run()
}

// serveWithLog is serve where nobody keeps what a service prints. When it answers a cli.ExitError, the reason is
// in the log.
func serveWithLog(ctx context.Context, cfg config.Config) error {
	if err := cfg.MakeDataDir(); err != nil {
		return err
	}
	l, err := gservice.OpenLog(gservice.LogFile(cfg.DataDir))
	if err != nil {
		slog.Error("there will be no log file", "err", err) // the sites matter more than the log
		return serve(ctx, cfg)
	}
	defer l.Close()
	slog.SetDefault(slog.New(recent.Keep(slog.NewTextHandler(l, nil))))
	if err := serve(ctx, cfg); err != nil {
		slog.Error("Gocker stopped", "err", err)
		return &cli.ExitError{Code: 1}
	}
	return nil
}

// definition is the file that makes Gocker a service, "" on Windows. OpenRC and SysV answer the same for a broken
// service and for none, so only the file tells.
func definition() string {
	home, _ := os.UserHomeDir()
	switch {
	case runtime.GOOS == "windows":
		return ""
	case runtime.GOOS == "darwin" && ownService():
		return filepath.Join(home, "Library/LaunchAgents/gocker.plist")
	case runtime.GOOS == "darwin":
		return "/Library/LaunchDaemons/gocker.plist"
	case runtime.GOOS == "freebsd":
		return "/usr/local/etc/rc.d/gocker"
	case service.Platform() == "linux-systemd" && ownService():
		return filepath.Join(home, ".config/systemd/user/gocker.service")
	case service.Platform() == "linux-systemd":
		return "/etc/systemd/system/gocker.service"
	}
	return "/etc/init.d/gocker"
}

func exists(name string) bool { _, err := os.Stat(name); return err == nil }

func controlService(cfg config.Config, action string) error {
	if runtime.GOOS == "windows" {
		_ = os.Setenv("GOCKER_SERVICE", "1")
		var err error
		if cfg, err = config.Load(); err != nil {
			return err
		}
	}
	exe, err := os.Executable()
	if err != nil {
		return err
	}
	s, err := newService(cfg, exe)
	if err != nil {
		return err
	}
	switch action {
	case "status":
		st, err := s.Status()
		if f := definition(); errors.Is(err, service.ErrNotInstalled) || f != "" && !exists(f) {
			fmt.Println("not installed")
			return nil
		}
		home, _ := os.UserHomeDir()
		if where := gservice.WhereLog(service.Platform(), ownService(), home, cfg.DataDir); where != "" {
			// Also when the service failed, and not on standard output: scripts compare the one word there.
			fmt.Fprintf(os.Stderr, say("The log: %s\n", "Günlük: %s\n"), where)
		}
		if on, err := bootOf().On(); err == nil && on {
			fmt.Fprintln(os.Stderr, say("It starts with this machine. To change that: gocker service disable", "Bu makineyle birlikte açılır. Değiştirmek için: gocker service disable"))
		} else if err == nil {
			fmt.Fprintln(os.Stderr, say("It does not start with this machine. To change that: gocker service enable", "Bu makineyle birlikte açılmaz. Değiştirmek için: gocker service enable"))
		}
		if err != nil {
			return err
		}
		fmt.Println(map[service.Status]string{service.StatusRunning: "running", service.StatusStopped: "stopped"}[st])
		return nil
	case "install":
		if cfg.Secret != "" {
			return errors.New(say("GOCKER_SECRET is set, but the service would not see it and would use a key file instead. Unset it and install again; only Gocker can read the key file. The passphrase is for people who start Gocker themselves",
				"GOCKER_SECRET ayarlı ama servis onu görmez, yerine bir anahtar dosyası kullanır. Değişkeni kaldırıp yeniden kurun; anahtar dosyasını yalnızca Gocker okuyabilir. Parola, Gocker'ı kendisi başlatanlar içindir"))
		}
		if serviceThere() {
			return changeService(cfg)
		}
		if err := otherKind(); err != nil {
			return err
		}
		if to := lasting(exe); to != "" {
			program, err := readProgram(exe)
			if err != nil {
				return err
			}
			if _, err := placeProgram(program, to); err != nil {
				return err
			}
			_ = os.Remove(to + ".before")
			if s, err = newService(cfg, to); err != nil {
				return err
			}
			fmt.Printf(say("Gocker was copied to %s, where it can stay.\n", "Gocker kalıcı yerine kopyalandı: %s\n"), to)
		}
		always := os.Getenv("AUTOSTART") != "no" // the installer leaves the question to the panel on a personal computer
		if err := installService(cfg, s, always); err != nil {
			return err
		}
		if always {
			fmt.Println(say("Gocker now runs in the background and starts with this machine.", "Gocker artık arka planda çalışıyor ve bu makineyle birlikte başlıyor."))
		} else {
			fmt.Println(say("Gocker now runs in the background. It does not start with this machine yet; the panel asks you about that, or: gocker service enable", "Gocker artık arka planda çalışıyor. Henüz bu makineyle birlikte açılmıyor; panel size bunu sorar, ya da: gocker service enable"))
		}
		if runtime.GOOS == "linux" && os.Geteuid() != 0 {
			fmt.Println(say("Linux stops your own services when you sign out. To keep Gocker running, run once: loginctl enable-linger", "Linux, oturumunuzu kapatınca size ait servisleri durdurur. Gocker çalışmaya devam etsin diye bir kez çalıştırın: loginctl enable-linger"))
		}
		return waitAndPrintSetup(cfg)
	case "uninstall":
		if err := removeService(s); err != nil {
			return err
		}
		fmt.Printf(say("Removed. Your data is still in %s\n", "Kaldırıldı. Verileriniz hâlâ %s içinde\n"), cfg.DataDir)
		fmt.Println(say("Apps in containers keep running. To remove them too:", "Konteynerdeki uygulamalar çalışmaya devam eder. Onları da kaldırmak için:") + "\n\n  docker rm -f $(docker ps -aq --filter label=dev.gocker.managed=true)\n")
		return nil
	case "enable", "disable":
		if !serviceThere() {
			if _, err := installed(cfg); err != nil { // somebody forgot sudo
				return err
			}
			return errors.New(say("Gocker is not installed as a service yet; this does both: gocker service install", "Gocker henüz servis olarak kurulu değil; şu komut ikisini birden yapar: gocker service install"))
		}
		on := action == "enable"
		if err := bootOf().Set(on); err != nil {
			return err
		}
		if on {
			fmt.Println(say("Gocker starts with this machine from now on.", "Gocker bundan sonra bu makineyle birlikte açılır."))
		} else {
			fmt.Println(say("Gocker no longer starts with this machine. It goes on running now; after a restart of the machine: gocker service start", "Gocker artık bu makineyle birlikte açılmaz. Şu an çalışmaya devam ediyor; makine yeniden başladıktan sonra: gocker service start"))
		}
		return nil
	case "start", "stop", "restart":
		return controlInstalled(s, action)
	}
	return fmt.Errorf("unknown service action %q", action)
}
