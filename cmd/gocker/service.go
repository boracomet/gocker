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
	gservice "github.com/boracomet/gocker/internal/service"
	"github.com/boracomet/gocker/internal/update"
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
func ownService() bool { return runtime.GOOS != "windows" && os.Geteuid() != 0 }

// serviceEnv is what a service keeps of the settings around it.
var serviceEnv = []string{"GOCKER_DATA", "GOCKER_ADDR", "GOCKER_HTTP", "GOCKER_HTTPS", "GOCKER_HTTPS_PORT", "GOCKER_FRONT", "DOCKER_HOST"}

func newService(cfg config.Config) (service.Service, error) {
	own := ownService()
	env := map[string]string{}
	for _, k := range serviceEnv {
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
	exe, err := os.Executable()
	if err != nil {
		return nil, err
	}
	unit := gservice.Unit{Description: "Gocker panel, deploy engine and proxy", Exe: exe, Own: own, Env: env}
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
		Name: "gocker", DisplayName: "Gocker", Description: unit.Description, Arguments: []string{"serve"}, EnvVars: env, Option: option,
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
	s, err := newService(cfg)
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
	slog.SetDefault(slog.New(slog.NewTextHandler(l, nil)))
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

// canReplaceItself is nil when this program is the one the installer put here, runs as its service, and can therefore
// be replaced by the installer without anybody at the machine.
func canReplaceItself(cfg config.Config) error {
	exe, err := os.Executable()
	if err == nil {
		exe, err = filepath.EvalSymlinks(exe)
	}
	if err != nil {
		return update.ErrByHand.With(err)
	}
	home, _ := os.UserHomeDir()
	want := "/usr/local/bin/gocker"
	switch {
	case runtime.GOOS == "windows":
		want = filepath.Join(os.Getenv("ProgramFiles"), "Gocker", "gocker.exe")
	case ownService():
		want = filepath.Join(home, ".local/bin/gocker")
	}
	if real, err := filepath.EvalSymlinks(want); err != nil || real != exe {
		return update.ErrByHand
	}
	if f := definition(); f != "" && !exists(f) {
		return update.ErrByHand
	}
	s, err := newService(cfg)
	if err != nil {
		return update.ErrByHand.With(err)
	}
	if st, err := s.Status(); err != nil || st != service.StatusRunning {
		return update.ErrByHand.With(err)
	}
	return nil
}

// launchInstaller starts the installer so that it goes on when this service stops.
func launchInstaller(ctx context.Context, cfg config.Config, script []byte, env []string, log string) error {
	for _, k := range serviceEnv {
		if v := os.Getenv(k); v != "" {
			env = append(env, k+"="+v)
		}
	}
	return update.Launch(ctx, update.Way{Systemd: service.Platform() == "linux-systemd", Own: ownService()}, cfg.DataDir, script, env, log)
}

func controlService(cfg config.Config, action string) error {
	if runtime.GOOS == "windows" {
		_ = os.Setenv("GOCKER_SERVICE", "1")
		var err error
		if cfg, err = config.Load(); err != nil {
			return err
		}
	}
	s, err := newService(cfg)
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
		if err := cfg.MakeDataDir(); err != nil { // better refused here than later, where nobody looks
			return err
		}
		if err := cfg.SaveServiceFile(); err != nil {
			return err
		}
		if err := s.Install(); err != nil {
			return err
		}
		if err := s.Start(); err != nil {
			return fmt.Errorf("installed, but it did not start: %w", err)
		}
		fmt.Println(say("Gocker now runs in the background and starts with this machine.", "Gocker artık arka planda çalışıyor ve bu makineyle birlikte başlıyor."))
		if runtime.GOOS == "linux" && os.Geteuid() != 0 {
			fmt.Println(say("Linux stops your own services when you sign out. To keep Gocker running, run once: loginctl enable-linger", "Linux, oturumunuzu kapatınca size ait servisleri durdurur. Gocker çalışmaya devam etsin diye bir kez çalıştırın: loginctl enable-linger"))
		}
		return waitAndPrintSetup(cfg)
	case "uninstall":
		_ = s.Stop() // it may not be running
		if err := s.Uninstall(); err != nil {
			return err
		}
		if err := config.RemoveServiceFile(); err != nil {
			return err
		}
		fmt.Printf(say("Removed. Your data is still in %s\n", "Kaldırıldı. Verileriniz hâlâ %s içinde\n"), cfg.DataDir)
		fmt.Println(say("Apps in containers keep running. To remove them too:", "Konteynerdeki uygulamalar çalışmaya devam eder. Onları da kaldırmak için:") + "\n\n  docker rm -f $(docker ps -aq --filter label=dev.gocker.managed=true)\n")
		return nil
	case "start", "stop", "restart":
		return service.Control(s, action)
	}
	return fmt.Errorf("unknown service action %q", action)
}
