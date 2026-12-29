package main

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/kardianos/service"

	"github.com/boracomet/gocker/internal/backup"
	"github.com/boracomet/gocker/internal/config"
	"github.com/boracomet/gocker/internal/core"
	gruntime "github.com/boracomet/gocker/internal/runtime"
	gservice "github.com/boracomet/gocker/internal/service"
	"github.com/boracomet/gocker/internal/startup"
)

// bootOf asks and answers whether the service starts with this machine.
func bootOf() gservice.Boot {
	b := gservice.Boot{Platform: service.Platform(), Own: ownService(), UID: os.Getuid()}
	if b.Platform == "freebsd" {
		exe, err := os.Executable()
		if cfg, cerr := config.Load(); err == nil && cerr == nil {
			b.Script = unitOf(cfg, exe).FreeBSD()
		}
	}
	return b
}

// serviceThere reports whether Gocker is installed as a service, for this person or, as an administrator, for all.
func serviceThere() bool {
	if f := definition(); f != "" {
		return exists(f)
	}
	_, err := bootOf().On()
	return err == nil
}

// otherKind refuses a second Gocker beside the first: one for the whole computer next to one for a single person.
// Both would want the same port, and whichever starts first would show its own, perhaps empty, panel.
func otherKind() error {
	if ownService() {
		if serviceForAll() {
			return errors.New(say("Gocker is installed here for the whole computer. Run this again with sudo", "Gocker burada bilgisayarın tamamı için kurulu. Bunu sudo ile yeniden çalıştırın"))
		}
		return nil
	}
	if u, err := user.Lookup(os.Getenv("SUDO_USER")); err == nil && u.Uid != "0" && serviceOf(u.HomeDir) {
		return errors.New(say("Gocker is installed here only for you. Run this again without sudo", "Gocker burada yalnızca sizin için kurulu. Bunu sudo olmadan yeniden çalıştırın"))
	}
	return nil
}

// serviceOf reports whether the person with this home folder has a Gocker of their own in the background.
func serviceOf(home string) bool {
	return exists(filepath.Join(home, "Library/LaunchAgents/gocker.plist")) || exists(filepath.Join(home, ".config/systemd/user/gocker.service"))
}

// serviceForAll is a service that somebody without administrator rights can see but not change.
func serviceForAll() bool {
	return slices.ContainsFunc([]string{"/Library/LaunchDaemons/gocker.plist", "/etc/systemd/system/gocker.service", "/etc/init.d/gocker", "/usr/local/etc/rc.d/gocker"}, exists)
}

// byService reports whether the installed service is what started this program.
func byService() bool {
	if runtime.GOOS == "darwin" {
		return os.Getenv("XPC_SERVICE_NAME") == "gocker"
	}
	return !service.Interactive()
}

// byAnother reports whether something that Gocker did not set up keeps this program running, and would start it again.
func byAnother() bool {
	switch runtime.GOOS {
	case "darwin": // a terminal leaves its own name behind, which begins with "application."
		n := os.Getenv("XPC_SERVICE_NAME")
		return os.Getppid() == 1 && n != "" && n != "0" && !strings.HasPrefix(n, "application.")
	case "linux":
		return os.Getenv("SYSTEMD_EXEC_PID") == strconv.Itoa(os.Getpid())
	}
	return !service.Interactive()
}

func inContainer() bool { return exists("/.dockerenv") || exists("/run/.containerenv") }

func sameFolder(a, b string) bool {
	x, err := os.Stat(a)
	y, yerr := os.Stat(b)
	return err == nil && yerr == nil && os.SameFile(x, y)
}

// lingers reports whether Linux keeps the services of this person running while nobody is signed in.
func lingers() bool {
	u, err := user.Current()
	return err == nil && exists("/var/lib/systemd/linger/"+u.Username)
}

// startupState looks how Gocker runs here and what the panel can do about it.
func startupState(cfg config.Config) startup.State {
	exe, _ := os.Executable()
	return startupStateFor(cfg, exe)
}

func startupStateFor(cfg config.Config, exe string) startup.State {
	st := startup.State{SignIn: ownService()}
	if runtime.GOOS == "linux" && ownService() {
		if st.SignIn = !lingers(); st.SignIn {
			st.Linger = "sudo loginctl enable-linger"
			if u, err := user.Current(); err == nil {
				st.Linger += " " + gservice.ShellQuote(u.Username)
			}
		}
	}
	there := serviceThere()
	where, err := config.ServiceDataDir()
	same := there && err == nil && sameFolder(where, cfg.DataDir)
	if same {
		on, err := bootOf().On()
		if err != nil {
			slog.Warn("cannot tell whether Gocker starts with this machine", "err", err)
		}
		st.On, st.Service = on, byService()
	}
	if st.Service {
		st.Possible, st.Start = true, startCommand()
		return st
	}
	switch {
	case there && !same:
		st.Why = core.Tf("Another Gocker is already set up to run in the background of this computer, with its data in %s.", "Bu bilgisayarın arka planında çalışmak üzere başka bir Gocker zaten kurulu; verileri %s klasöründe.", where)
		return st
	case !there && ownService() && serviceForAll():
		st.Why = core.T("Another Gocker is already set up for the whole computer.", "Bilgisayarın tamamı için başka bir Gocker zaten kurulu.")
		return st
	case byAnother():
		st.Why = core.T("Somebody set this Gocker up as a service in a way of their own. That decides when it starts.", "Bu Gocker'ı biri kendi yöntemiyle servis olarak kurmuş. Ne zaman açılacağına o karar verir.")
		return st
	}
	platform := service.Platform()
	switch {
	case platform == "unix-systemv" && inContainer():
		st.Why = core.T("Gocker runs in a container here. Start the container with --restart unless-stopped, and it comes back with the computer.", "Gocker burada bir konteynerde çalışıyor. Konteyneri --restart unless-stopped ile başlatırsanız bilgisayarla birlikte geri gelir.")
		return st
	case cfg.Secret != "":
		st.Why = core.T("GOCKER_SECRET is set, and the system would not know that password when it starts Gocker. Only you can start it then.", "GOCKER_SECRET ayarlı ve sistem Gocker'ı başlatırken bu parolayı bilemez. Bu durumda onu yalnızca siz başlatabilirsiniz.")
		return st
	case runtime.GOOS == "windows" && !elevated():
		st.Why = core.T("Windows lets only an administrator set this up. Close this Gocker, open PowerShell as administrator and run this there. Your apps and settings stay.", "Windows bunu yalnızca bir yöneticinin ayarlamasına izin verir. Bu Gocker'ı kapatın, PowerShell'i yönetici olarak açın ve orada bunu çalıştırın. Uygulamalarınız ve ayarlarınız kalır.")
		st.Command = installCommand(cfg)
		return st
	case runtime.GOOS != "windows" && runtime.GOOS != "darwin" && ownService() && !personalServices(platform):
		st.Why = core.T("This system runs services only for the whole computer, and that takes administrator rights. Close this Gocker and run this in its place. Your apps and settings stay.", "Bu sistem servisleri yalnızca bilgisayarın tamamı için çalıştırır, bunun için yönetici hakları gerekir. Bu Gocker'ı kapatıp yerine bunu çalıştırın. Uygulamalarınız ve ayarlarınız kalır.")
		st.Command = installCommand(cfg)
		return st
	}
	if exe != "" {
		st.Program = lasting(exe)
	}
	if gservice.Passing(cfg.DataDir) {
		to, err := config.HomeDataDir()
		if err != nil || runtime.GOOS == "windows" {
			st.Why = core.Tf("The data of this panel lies in a folder that the system empties by itself: %s. Stop Gocker, move the folder to another place, set GOCKER_DATA to that and start Gocker again.",
				"Bu panelin verileri, sistemin kendiliğinden boşalttığı bir klasörde: %s. Gocker'ı durdurun, klasörü başka bir yere taşıyın, GOCKER_DATA'yı oraya ayarlayıp Gocker'ı yeniden başlatın.", cfg.DataDir)
			return st
		}
		if exists(filepath.Join(to, config.DatabaseFile)) || exists(filepath.Join(to, "secret.key")) {
			st.Why = core.Tf("The data of this panel lies in a folder that the system empties by itself, and in its lasting place there is already another panel: %s.",
				"Bu panelin verileri, sistemin kendiliğinden boşalttığı bir klasörde; kalıcı yerinde ise zaten başka bir panel var: %s.", to)
			return st
		}
		st.Data = to
	}
	st.Possible = true
	return st
}

// lasting is where the program of a service has to go, "" when it can stay where it is.
func lasting(exe string) string {
	home, _ := os.UserHomeDir()
	whole := !ownService()
	to := gservice.ProgramPlace(home, whole)
	// A system service must not keep a path just because it currently aliases the destination.
	alreadyThere := filepath.Clean(exe) == to || (!whole && sameFolder(exe, to))
	if !alreadyThere && gservice.Untidy(exe, home, whole) {
		return to
	}
	return ""
}

// personalServices reports whether somebody without administrator rights can have services here.
func personalServices(platform string) bool {
	return platform == "linux-systemd" && exec.Command("systemctl", "--user", "show-environment").Run() == nil
}

// startCommand starts the service from a new terminal, where the program may not be found by its name.
func startCommand() string {
	exe, err := os.Executable()
	if err != nil {
		return "gocker service start"
	}
	if runtime.GOOS == "windows" {
		return "& '" + strings.ReplaceAll(exe, "'", "''") + "' service start"
	}
	if exe = gservice.ShellQuote(exe) + " service start"; !ownService() {
		return "sudo " + exe
	}
	return exe
}

// installCommand does by hand what the panel may not: with the folder and the addresses of today.
func installCommand(cfg config.Config) string {
	exe, _ := os.Executable()
	set := [][2]string{{"GOCKER_DATA", cfg.DataDir}, {"GOCKER_ADDR", cfg.PanelAddr}, {"GOCKER_HTTP", cfg.HTTPAddr}, {"GOCKER_HTTPS", cfg.HTTPSAddr}}
	var b strings.Builder
	if runtime.GOOS == "windows" {
		quote := func(s string) string { return "'" + strings.ReplaceAll(s, "'", "''") + "'" }
		for _, v := range set {
			b.WriteString("$env:" + v[0] + "=" + quote(v[1]) + "; ")
		}
		return b.String() + "& " + quote(exe) + " service install"
	}
	b.WriteString("sudo env")
	for _, v := range set {
		b.WriteString(" " + v[0] + "=" + gservice.ShellQuote(v[1]))
	}
	return b.String() + " " + gservice.ShellQuote(exe) + " service install"
}

const (
	settleLimit = 60 * time.Second // how long the service may take to answer
	stopLimit   = 30 * time.Second
)

// settle makes a panel that has just ended a service of this machine and waits until it answers there. The lock of the
// data folder must be free. When settle fails everything is as before, and the answer is why.
func settle(ctx context.Context, cfg config.Config) (problem error) {
	exe, err := os.Executable()
	if err != nil {
		return err
	}
	st := startupStateFor(cfg, exe)
	if !st.Possible {
		return core.Conflict("startup_impossible", st.Why)
	}
	var program []byte
	if st.Program != "" {
		program, err = readProgram(exe)
		if err != nil {
			return err
		}
	}
	var undo []func() error
	defer func() {
		if problem == nil {
			if st.Program != "" {
				_ = os.Remove(st.Program + ".before")
			}
			return
		}
		for _, back := range slices.Backward(undo) {
			if err := back(); err != nil {
				slog.Error("something of the move into the background stays", "err", err)
			}
		}
	}()

	setenv := func(k, v string) error {
		before, was := os.LookupEnv(k)
		undo = append(undo, func() error {
			if was {
				return os.Setenv(k, before)
			}
			return os.Unsetenv(k)
		})
		return os.Setenv(k, v)
	}
	pin := [][2]string{{"GOCKER_DATA", cfg.DataDir}}
	if runtime.GOOS == "windows" { // a service has other addresses there, and the panel must not change its own
		pin = append(pin, [][2]string{{"GOCKER_SERVICE", "1"}, {"GOCKER_ADDR", cfg.PanelAddr}, {"GOCKER_HTTP", cfg.HTTPAddr}, {"GOCKER_HTTPS", cfg.HTTPSAddr}}...)
	}
	for _, v := range pin {
		if err := setenv(v[0], v[1]); err != nil {
			return err
		}
	}
	if serviceThere() { // it was stopped, and may know another program or other addresses
		on, err := bootOf().On()
		if err != nil {
			return err
		}
		before, err := newService(cfg, "")
		if err != nil {
			return err
		}
		undo = append(undo, func() error {
			if err := errors.Join(cfg.SaveServiceFile(), before.Install()); err != nil {
				return err
			}
			return bootOf().Set(on)
		})
		if err := removeService(before); err != nil {
			return err
		}
	}
	if st.Program != "" {
		back, err := placeProgram(program, st.Program)
		if err != nil {
			return err
		}
		undo, exe = append(undo, back), st.Program
	}
	if st.Data != "" {
		back, err := moveData(cfg.DataDir, st.Data)
		if err != nil {
			return err
		}
		undo = append(undo, back)
		if err := setenv("GOCKER_DATA", st.Data); err != nil {
			return err
		}
	}
	next, err := config.Load()
	if err != nil {
		return err
	}
	s, err := newService(next, exe)
	if err != nil {
		return err
	}
	undo = append(undo, func() error {
		if !serviceThere() {
			return config.RemoveServiceFile()
		}
		if err := removeService(s); err != nil {
			return err
		}
		release, err := lockWithin(next.DataDir, stopLimit) // its files are still in use until it is gone
		if err == nil {
			release()
		}
		return err
	})
	if err := installService(next, s, true); err != nil {
		return err
	}
	if runtime.GOOS == "linux" && ownService() && !lingers() {
		_ = exec.CommandContext(ctx, "loginctl", "enable-linger").Run() // otherwise the panel shows the command
	}
	ctx, cancel := context.WithTimeout(ctx, settleLimit)
	defer cancel()
	for {
		if _, err := findRunning(ctx, next); err == nil {
			return nil
		}
		select {
		case <-ctx.Done():
			home, _ := os.UserHomeDir()
			return &core.Error{Code: "startup_silent", Message: core.Tf("Gocker did not answer after it had moved into the background, so it runs as before. The log may say why: %s", "Gocker arka plana geçtikten sonra yanıt vermedi, bu yüzden eskisi gibi çalışıyor. Nedeni günlükte yazıyor olabilir: %s",
				gservice.WhereLog(service.Platform(), ownService(), home, next.DataDir))}
		case <-time.After(300 * time.Millisecond):
		}
	}
}

// whyStayed tells people why settle failed.
func whyStayed(err error) core.Text {
	var e *core.Error
	if errors.As(err, &e) {
		return e.Message
	}
	return core.Tf("Gocker could not move into the background, so it runs as before. The system says: %s", "Gocker arka plana geçemedi, bu yüzden eskisi gibi çalışıyor. Sistemin söylediği: %s", err.Error())
}

// readProgram gets the bytes to install. For a system service the source must be the running image.
func readProgram(exe string) ([]byte, error) {
	switch {
	case runtime.GOOS == "linux":
		// Open the procfs magic link itself; reading its target pathname would lose the binding.
		raw, err := os.ReadFile("/proc/self/exe")
		if err != nil {
			return nil, fmt.Errorf("cannot read the running executable: %w", err)
		}
		return raw, nil
	case ownService():
		return os.ReadFile(exe)
	default:
		return nil, fmt.Errorf("cannot verify the running executable on %s; install Gocker from its standard installation directory", runtime.GOOS)
	}
}

// placeProgram copies this program to where it can stay. A Gocker that lies there already comes back when all fails.
func placeProgram(raw []byte, to string) (back func() error, err error) {
	if err := os.MkdirAll(filepath.Dir(to), 0o755); err != nil {
		return nil, err
	}
	tmp, old := to+".new", to+".before"
	if err := os.WriteFile(tmp, raw, 0o755); err != nil {
		return nil, err
	}
	kept := gservice.Rename(to, old)
	if kept != nil && !errors.Is(kept, fs.ErrNotExist) {
		return nil, errors.Join(kept, os.Remove(tmp))
	}
	if err := gservice.Rename(tmp, to); err != nil {
		if kept == nil {
			err = errors.Join(err, gservice.Rename(old, to))
		}
		return nil, err
	}
	return func() error {
		if kept == nil {
			return gservice.Rename(old, to)
		}
		return os.Remove(to)
	}, nil
}

// moveData brings the data folder to where it can stay.
func moveData(from, to string) (back func() error, err error) {
	if err := config.RemoveServiceFile(); err != nil { // of a service that is gone; it would be the only file there
		return nil, err
	}
	_ = os.Remove(to) // only when it is empty
	home, err := gservice.Move(from, to)
	if err != nil {
		return nil, fmt.Errorf("the data folder cannot be moved to %s: %w", to, err)
	}
	old, now := filepath.Join(from, "process"), filepath.Join(to, "process")
	if err := gruntime.Relocated(old, now); err != nil {
		slog.Warn("an app may have to be published again after the move", "err", err)
	}
	return func() error {
		if err := home(); err != nil {
			return err
		}
		return gruntime.Relocated(now, old)
	}, nil
}

func lockWithin(dir string, limit time.Duration) (release func(), err error) {
	for end := time.Now().Add(limit); ; time.Sleep(200 * time.Millisecond) {
		if release, err = backup.Lock(dir); err == nil || time.Now().After(end) {
			return release, err
		}
	}
}

// installService writes the service down and starts it: now, and when always is true with every start of the machine.
func installService(cfg config.Config, s service.Service, always bool) error {
	if err := cfg.MakeDataDir(); err != nil { // better refused here than later, where nobody looks
		return err
	}
	if err := cfg.SaveServiceFile(); err != nil {
		return err
	}
	if err := s.Install(); err != nil {
		return err
	}
	if err := bootOf().Set(true); err != nil { // an earlier service may have left another answer behind
		return err
	}
	if err := controlInstalled(s, "start"); err != nil {
		return fmt.Errorf("installed, but it did not start: %w", err)
	}
	if !always {
		return bootOf().Set(false)
	}
	return nil
}

// endsWithService tells from /proc/self/cgroup whether systemd ends this command together with the service. That is so in
// the terminal of the panel: Gocker would be stopped, and nobody would be left to start it again.
func endsWithService(groups string) bool {
	return slices.ContainsFunc(strings.FieldsFunc(groups, func(r rune) bool { return r == '/' || r == '\n' }), func(part string) bool { return part == "gocker.service" })
}

// changeService gives the installed service the settings of this moment and starts it again. Those that were not named
// stay: config.Load has read them from the file of the service. Whether it starts with the machine stays too.
func changeService(cfg config.Config) error {
	if groups, _ := os.ReadFile("/proc/self/cgroup"); endsWithService(string(groups)) { // only Linux has it
		return errors.New(say("This terminal belongs to Gocker and closes together with it, so the change would stop halfway. Run the command on the machine itself or through SSH. Nothing was changed", "Bu terminal Gocker'a ait ve onunla birlikte kapanır; değişiklik yarıda kalırdı. Komutu makinenin kendisinde ya da SSH ile çalıştırın. Hiçbir şey değiştirilmedi"))
	}
	if where, err := config.ServiceDataDir(); err != nil {
		return err
	} else if !sameFolder(where, cfg.DataDir) {
		return fmt.Errorf(say("Gocker is already installed here with its data in %s, and it would not find it in another folder. To install it anew: gocker service uninstall", "Gocker burada zaten kurulu, verileri %s klasöründe; başka bir klasörde onları bulamaz. Yeniden kurmak için: gocker service uninstall"), where)
	}
	on, err := bootOf().On()
	if err != nil {
		return err
	}
	exe, err := os.Executable()
	if err != nil {
		return err
	}
	if to := lasting(exe); to != "" && exists(to) {
		exe = to // not the copy somebody has just downloaded
	}
	s, err := newService(cfg, exe)
	if err != nil {
		return err
	}
	if err := swapService(cfg, func() error {
		if err := dropService(s); err != nil {
			return err
		}
		if release, err := lockWithin(cfg.DataDir, stopLimit); err == nil { // its files are in use until it is gone
			release()
		}
		return nil
	}, func() error { return installService(cfg, s, on) }); err != nil {
		return err
	}
	fmt.Println(say("The settings are saved, and Gocker starts again with them. Those you did not name stay as they were.", "Ayarlar kaydedildi, Gocker onlarla yeniden başlıyor. Yazmadığınız ayarlar olduğu gibi kaldı."))
	if backup.StandsBy(cfg.DataDir) { // it has no panel that could answer
		return nil
	}
	return waitAndPrintSetup(cfg)
}

// swapService writes the settings down before the old service goes. When something goes wrong in between, the same
// command finds all of them again; without GOCKER_DB, for example, the next start would show an empty panel.
func swapService(cfg config.Config, drop, install func() error) error {
	if err := cfg.SaveServiceFile(); err != nil {
		return err
	}
	if err := drop(); err != nil {
		return err
	}
	return install()
}

// dropService removes the service but keeps its settings.
func dropService(s service.Service) error {
	_ = controlInstalled(s, "stop") // it may not be running
	bootOf().Forget()
	return s.Uninstall()
}

func removeService(s service.Service) error {
	if err := dropService(s); err != nil {
		return err
	}
	return config.RemoveServiceFile()
}

// controlInstalled starts, stops or restarts the service, also when it does not start with the machine.
func controlInstalled(s service.Service, action string) error {
	b := bootOf()
	if done, err := b.ByHand(action); done {
		return err
	}
	if action == "stop" {
		return s.Stop()
	}
	return b.Awake(func() error { return service.Control(s, action) })
}
