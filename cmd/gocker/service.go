package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"runtime"

	"github.com/kardianos/service"

	"github.com/boracomet/gocker/internal/config"
)

// program lets the system's service manager start and stop Gocker.
type program struct {
	cfg    config.Config
	cancel context.CancelFunc
	done   chan error
}

func (p *program) Start(service.Service) error {
	ctx, cancel := context.WithCancel(context.Background())
	p.cancel = cancel
	p.done = make(chan error, 1)
	go func() {
		err := serve(ctx, p.cfg)
		p.done <- err
		if err != nil && ctx.Err() == nil {
			fmt.Fprintln(os.Stderr, "gocker:", err)
			os.Exit(1) // the service manager starts it again
		}
	}()
	return nil
}

func (p *program) Stop(service.Service) error {
	p.cancel()
	return <-p.done
}

func newService(cfg config.Config) (service.Service, error) {
	// A normal user on macOS or Linux gets a service of their own; administrators get a system one.
	own := runtime.GOOS != "windows" && os.Geteuid() != 0
	env := map[string]string{}
	for _, k := range []string{"GOCKER_DATA", "GOCKER_ADDR", "GOCKER_HTTP", "GOCKER_HTTPS", "DOCKER_HOST"} {
		if v := os.Getenv(k); v != "" {
			env[k] = v
		}
	}
	if runtime.GOOS == "windows" {
		env["GOCKER_SERVICE"] = "1" // a service has no user folder: keep the data in ProgramData
	}
	if own {
		env["PATH"] = os.Getenv("PATH") // launchd and systemd start user services with an almost empty PATH
	}
	return service.New(&program{cfg: cfg}, &service.Config{
		Name:        "gocker",
		DisplayName: "Gocker",
		Description: "Gocker panel, deploy engine and proxy",
		Arguments:   []string{"serve"},
		EnvVars:     env,
		Option: service.KeyValue{
			"UserService": own, "RunAtLoad": true, "KeepAlive": true, "Restart": "always",
			"OnFailure": "restart", "OnFailureDelayDuration": "5s", "LimitNOFILE": 65536,
		},
	})
}

func serveOrService(ctx context.Context, cfg config.Config) error {
	if runtime.GOOS != "windows" || service.Interactive() {
		return serve(ctx, cfg)
	}
	s, err := newService(cfg)
	if err != nil {
		return err
	}
	return s.Run()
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
		if errors.Is(err, service.ErrNotInstalled) {
			fmt.Println("not installed")
			return nil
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
		fmt.Printf(say("Removed. Your data is still in %s\n", "Kaldırıldı. Verileriniz hâlâ %s içinde\n"), cfg.DataDir)
		fmt.Println(say("Apps in containers keep running. To remove them too:", "Konteynerdeki uygulamalar çalışmaya devam eder. Onları da kaldırmak için:") + "\n\n  docker rm -f $(docker ps -aq --filter label=dev.gocker.managed=true)\n")
		return nil
	case "start", "stop", "restart":
		return service.Control(s, action)
	}
	return fmt.Errorf("unknown service action %q", action)
}
