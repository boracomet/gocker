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
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"time"

	"github.com/boracomet/gocker/internal/auth"
	"github.com/boracomet/gocker/internal/backup"
	"github.com/boracomet/gocker/internal/cli"
	"github.com/boracomet/gocker/internal/config"
	"github.com/boracomet/gocker/internal/core"
)

// installed finds the panel a command is meant for. Without it, somebody who forgets "sudo" would look at a
// new, empty panel in their own folder and wonder where everything went.
func installed(cfg config.Config) (config.Config, error) {
	has := func(dir string) bool {
		return exists(filepath.Join(dir, config.DatabaseFile)) || exists(filepath.Join(dir, "secret.key")) || exists(filepath.Join(dir, config.ServiceFile))
	}
	system := config.SystemDataDir()
	if os.Getenv("GOCKER_DATA") == "" && system != "" && cfg.DataDir != system {
		if runtime.GOOS == "windows" && has(system) {
			_ = os.Setenv("GOCKER_SERVICE", "1")
			return config.Load()
		}
		if _, err := os.Stat(system); err == nil && !has(cfg.DataDir) {
			if runtime.GOOS == "windows" {
				return cfg, core.Conflict("system_service", core.T("Gocker runs as a service here. Open the terminal with \"Run as administrator\" and try again.", "Gocker burada servis olarak çalışıyor. Terminali \"Yönetici olarak çalıştır\" ile açıp yeniden deneyin."))
			}
			return cfg, core.Conflict("system_service", core.T("Gocker runs as a system service here. Run the same command with sudo in front.", "Gocker burada sistem servisi olarak çalışıyor. Aynı komutu başına sudo yazarak çalıştırın."))
		}
	}
	return cfg, nil
}

// existing is installed for commands that make no sense before Gocker ran once.
func existing(cfg config.Config) (config.Config, error) {
	cfg, err := installed(cfg)
	if err != nil {
		return cfg, err
	}
	there := exists(cfg.Path(config.DatabaseFile))
	if cfg.Database != "" {
		if there {
			return cfg, errors.New(say("GOCKER_DB is set, but the data is still in the file. Start Gocker once: it moves everything to PostgreSQL by itself", "GOCKER_DB ayarlı ama veriler hâlâ dosyada. Gocker'ı bir kez başlatın: her şeyi PostgreSQL'e kendisi taşır"))
		}
		there = cfg.Secret != "" || exists(cfg.Path("secret.key"))
	}
	if !there {
		return cfg, fmt.Errorf(say("there is no Gocker data in %s yet. Start Gocker first, or set GOCKER_DATA to its folder", "%s klasöründe henüz Gocker verisi yok. Önce Gocker'ı başlatın ya da GOCKER_DATA ile klasörünü belirtin"), cfg.DataDir)
	}
	return cfg, nil
}

// people opens the database for one command. It is safe while the panel runs.
func people(cfg config.Config) (*auth.Service, func(), error) {
	cfg, err := existing(cfg)
	if err != nil {
		return nil, nil, err
	}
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

// localToken lets "gocker login" without an address sign in to the panel on this machine.
func localToken(ctx context.Context) (file, token string, err error) {
	cfg, err := config.Load()
	if err != nil {
		return "", "", err
	}
	if cfg, err = existing(cfg); err != nil {
		return "", "", err
	}
	if _, err := findRunning(ctx, cfg); err != nil {
		return "", "", err
	}
	r, err := readRunning(cfg)
	if err != nil {
		return "", "", errNotRunning.With(err)
	}
	if r.Local.Pin == "" {
		return "", "", core.Conflict("old_local_panel", core.T(
			"Restart the panel with the updated version of Gocker before signing in locally.",
			"Yerel giriş yapmadan önce paneli güncellenmiş Gocker sürümüyle yeniden başlatın."))
	}
	s, done, err := people(cfg)
	if err != nil {
		return "", "", err
	}
	defer done()
	host, _ := os.Hostname()
	token, err = s.LocalToken(ctx, strings.TrimSpace("gocker "+host))
	return cfg.Path(runningFile), token, err
}

// localAddr is the address of the panel as seen from this machine.
func localAddr(panel string) string {
	host, port, err := net.SplitHostPort(panel)
	if err != nil {
		return panel
	}
	if ip := net.ParseIP(host); host == "" || ip != nil && ip.IsUnspecified() {
		host = "127.0.0.1"
	}
	return net.JoinHostPort(host, port)
}

// browserAddr is localAddr with a name of the panel's own. Apps run on 127.0.0.1 too, and a browser sends
// the cookies of one address to every port of it; under this name the panel keeps its cookie to itself.
func browserAddr(panel string) string {
	addr := localAddr(panel)
	host, port, err := net.SplitHostPort(addr)
	if ip := net.ParseIP(host); err == nil && ip != nil && ip.IsLoopback() {
		return net.JoinHostPort("gocker.localhost", port)
	}
	return addr
}

func printSetup(ctx context.Context, cfg config.Config) error {
	s, done, err := people(cfg)
	if err != nil {
		return err
	}
	defer done()
	if at, err := installed(cfg); err == nil && backup.StandsBy(at.DataDir) {
		return errors.New(say("this Gocker stands by for a panel on another machine, so it needs no account", "bu Gocker başka bir makinedeki panelin yedeği, hesaba gerek yok"))
	}
	token, needed, err := s.SetupToken(ctx)
	if err != nil {
		return err
	}
	if !needed {
		fmt.Printf(say("The panel is already set up. Open http://%s and sign in.\n", "Panel zaten kurulu. http://%s adresini açıp giriş yapın.\n"), browserAddr(cfg.PanelAddr))
		return nil
	}
	printWelcome(cfg, token)
	return nil
}

// secondPort is a port for one's own computer when the usual one is taken there.
func secondPort(port string) string {
	if n, err := strconv.Atoi(port); err == nil && n < 50000 {
		return strconv.Itoa(n + 10000)
	}
	return "17878"
}

func printWelcome(cfg config.Config, token string) {
	addr := browserAddr(cfg.PanelAddr)
	_, port, _ := net.SplitHostPort(addr)
	fmt.Printf("\n  %s\n\n    http://%s/#/setup?token=%s\n\n  %s\n\n    ssh -o ExitOnForwardFailure=yes -L %s:127.0.0.1:%s YOUR-USER@YOUR-SERVER\n\n  %s\n\n  %s\n\n",
		say("Open this address in your browser to create your account:", "Hesabınızı oluşturmak için bu adresi tarayıcınızda açın:"), addr, url.QueryEscape(token),
		say("Is this a remote server? Run this on your own computer first and keep it open:", "Uzak bir sunucu mu? Önce kendi bilgisayarınızda bunu çalıştırıp açık bırakın:"), port, port,
		fmt.Sprintf(say("Is port %[1]s in use on your own computer, for example by a Gocker there? Then write -L %[2]s:127.0.0.1:%[1]s, and in the address %[2]s instead of %[1]s.", "%[1]s numaralı port kendi bilgisayarınızda dolu mu, örneğin orada da Gocker mı var? O zaman -L %[2]s:127.0.0.1:%[1]s yazın, adreste de %[1]s yerine %[2]s kullanın."), port, secondPort(port)),
		say("Does the address not open? Write 127.0.0.1 instead of gocker.localhost.", "Adres açılmıyor mu? gocker.localhost yerine 127.0.0.1 yazın."))
}

// waitAndPrintSetup gives a service that was just started a moment to come up.
func waitAndPrintSetup(cfg config.Config) error {
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	for { // not with healthcheck: another program, or another Gocker, may answer on that port
		if _, err := findRunning(ctx, cfg); err == nil {
			break
		}
		select {
		case <-ctx.Done():
			return errors.New(say("the service was installed but the panel does not answer yet; try: gocker service status", "servis kuruldu ama panel henüz yanıt vermiyor; deneyin: gocker service status"))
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
	fmt.Printf(say("New password for %s: %s\nSign in with it and change it in Settings.\nAll sessions of this person were ended and their API keys were deleted. Programs that used one need a new one.\n",
		"%s için yeni parola: %s\nBununla giriş yapıp Ayarlar'dan değiştirin.\nBu kişinin tüm oturumları kapatıldı ve API anahtarları silindi. Onları kullanan programlara yeni bir anahtar gerekir.\n"), email, p)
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
	fmt.Printf(say("Two-step sign-in is off for %s.\n", "%s için iki adımlı giriş kapatıldı.\n"), email)
	return nil
}

func writeBackup(ctx context.Context, cfg config.Config, file string) (err error) {
	if cfg, err = existing(cfg); err != nil {
		return err
	}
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
	if cfg.Secret != "" {
		fmt.Printf(say("Saved to %s. Your passphrase (GOCKER_SECRET) is not in it, and without it the backup cannot be opened: keep both.\n", "%s dosyasına kaydedildi. Parolanız (GOCKER_SECRET) içinde yok ve onsuz yedek açılamaz: ikisini de saklayın.\n"), file)
		return nil
	}
	fmt.Printf(say("Saved to %s. It contains your encryption key: keep it as safe as a password.\n", "%s dosyasına kaydedildi. Şifreleme anahtarınızı içerir: bir parola gibi saklayın.\n"), file)
	return nil
}

func restoreBackup(cfg config.Config, file string) error {
	cfg, err := installed(cfg)
	if err != nil {
		return err
	}
	if err := cfg.MakeDataDir(); err != nil {
		return err
	}
	passphrase := os.Getenv("GOCKER_BACKUP_PASSPHRASE")
	if moved, err := takeMove(cfg, file, passphrase); moved || err != nil {
		return err
	}
	plain, done, err := backup.Unlock(context.Background(), file, passphrase, cfg.DataDir)
	if err != nil {
		return err
	}
	defer done()
	note, err := backup.PutPanelBack(plain, cfg.DataDir, cfg.Source())
	if err != nil {
		return err
	}
	fmt.Println(say("Restored. Start Gocker again; apps with stored data keep the data that is on this machine.\nThe panel is now as it was on the day of the backup. Look through People and roles and the API keys: whoever you removed since then is back.\nThe panel does not know servers that you opened at a company after that day, and they go on costing money. Look at the company's own page.",
		"Geri yüklendi. Gocker'ı yeniden başlatın; verisi olan uygulamalar bu makinedeki verilerini korur.\nPanel artık yedeğin alındığı günkü halinde. Kişiler ve roller ile API anahtarlarına bakın: o günden sonra çıkardığınız kişiler geri gelmiştir.\nPanel, o günden sonra bir firmada açtığınız sunucuları bilmez; onlar ücret yazmaya devam eder. Firmanın kendi sayfasına bakın."))
	if !note.IsZero() {
		fmt.Println("\n" + note.In(cli.Locale()))
	}
	return nil
}

func healthcheck(ctx context.Context, cfg config.Config) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://"+localAddr(cfg.PanelAddr)+"/healthz", nil)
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
