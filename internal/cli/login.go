package cli

import (
	"context"
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"os/user"
	"path/filepath"
	"runtime"
	"strings"

	"github.com/boracomet/gocker/internal/core"
)

// saved is what stays between commands.
type saved struct {
	Address      string `json:"address"`
	Token        string `json:"token"`
	Locale       string `json:"locale,omitempty"`
	LocalFile    string `json:"localFile,omitempty"`
	ExplicitHTTP bool   `json:"explicitHTTP,omitempty"`
}

// throughSudo reports whether somebody runs this one command as root.
func throughSudo() bool { return os.Geteuid() == 0 && os.Getenv("SUDO_UID") != "" }

// configDir is where the sign-in is kept. On macOS sudo leaves HOME at the folder of the person who typed it. A file
// of root there would lock that person out of their own sign-in, so with sudo it is always root's own folder.
func configDir(sudo bool) (string, error) {
	if !sudo {
		return os.UserConfigDir()
	}
	root, err := user.LookupId("0")
	switch {
	case err != nil:
		return "", err
	case root.HomeDir == "":
		return "", errors.New("root has no home folder")
	case runtime.GOOS == "darwin":
		return filepath.Join(root.HomeDir, "Library", "Application Support"), nil
	}
	return filepath.Join(root.HomeDir, ".config"), nil
}

func loginFile() (string, error) {
	dir, err := configDir(throughSudo())
	if err != nil {
		return "", problem("no_home", "We cannot find your home folder. Set GOCKER_URL and GOCKER_TOKEN instead of signing in.", "Ev klasörünüzü bulamıyoruz. Giriş yapmak yerine GOCKER_URL ve GOCKER_TOKEN değişkenlerini ayarlayın.").With(err)
	}
	return filepath.Join(dir, "gocker", "cli.json"), nil
}

// load returns an empty value when nobody signed in.
func load() (saved, error) {
	var v saved
	path, err := loginFile()
	if err != nil {
		return v, err
	}
	b, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		return v, nil
	}
	if err == nil {
		err = json.Unmarshal(b, &v)
	}
	if err != nil {
		return saved{}, problem("bad_login_file", "Your saved sign-in cannot be read. Sign in again: gocker login", "Kayıtlı girişiniz okunamıyor. Yeniden giriş yapın: gocker login").With(err)
	}
	return v, nil
}

// save writes next to the file and renames, so there is never half a file or one that others can read.
func save(v saved) (err error) {
	path, err := loginFile()
	if err != nil {
		return err
	}
	defer func() {
		if err != nil {
			err = problem("login_not_saved", "Your sign-in could not be saved in %s. Check that you may write there and that the disk is not full.", "Girişiniz %s dosyasına kaydedilemedi. Oraya yazma izniniz olduğunu ve diskin dolu olmadığını kontrol edin.", path).With(err)
		}
	}()
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	b, err := json.Marshal(v)
	if err != nil {
		return err
	}
	f, err := os.CreateTemp(dir, "cli-*.tmp") // 0600
	if err != nil {
		return err
	}
	_, err = f.Write(b)
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err == nil {
		err = os.Rename(f.Name(), path)
	}
	if err != nil {
		_ = os.Remove(f.Name())
	}
	return err
}

// signedIn prepares the connection. GOCKER_URL and GOCKER_TOKEN win over the stored sign-in.
func (s *session) signedIn() error {
	address, token := strings.TrimSpace(os.Getenv("GOCKER_URL")), strings.TrimSpace(os.Getenv("GOCKER_TOKEN"))
	fromEnv := token != ""
	var localFile string
	if address == "" || token == "" {
		v, err := load()
		if err != nil {
			return err
		}
		switch {
		case address == "" && fromEnv && token != v.Token:
			// It may be meant for another panel than the one of the stored sign-in, which must not see it then.
			return problem("no_address", "GOCKER_TOKEN is set, but not the address of the panel. Set GOCKER_URL too, for example https://panel.example.com.", "GOCKER_TOKEN ayarlı ama panelin adresi eksik. GOCKER_URL değişkenini de ayarlayın, örneğin https://panel.example.com.")
		case address != "" && token == "" && !sameAddress(address, v.Address):
			// The stored key belongs to another panel and must not be sent to this one.
			return problem("no_token", "GOCKER_URL is set, but there is no key for that panel. Set GOCKER_TOKEN too, or sign in: gocker login <address>", "GOCKER_URL ayarlı ama o panel için bir anahtar yok. GOCKER_TOKEN değişkenini de ayarlayın ya da giriş yapın: gocker login <adres>")
		case v.Address == "" && address == "":
			return problem("not_signed_in", "You are not signed in. Run: gocker login <address>\nOn the server itself this is enough: gocker login\nIf you signed in there with sudo, write sudo in front of this command too.", "Giriş yapmadınız. Şunu çalıştırın: gocker login <adres>\nSunucunun kendisinde şu yeterli: gocker login\nOrada sudo ile giriş yaptıysanız bu komutun başına da sudo yazın.")
		}
		if v.LocalFile == "" && strings.HasPrefix(v.Address, "http://") && !v.ExplicitHTTP {
			return errLegacyLogin
		}
		localFile = v.LocalFile
		if address == "" {
			address = v.Address
		}
		if token == "" {
			token = v.Token
		}
	}
	var err error
	s.panel, err = s.loginPanel(address, token, localFile, fromEnv)
	return err
}

var errLegacyLogin = problem("legacy_login",
	"Your saved HTTP sign-in needs to be renewed. Run gocker login again.",
	"Kayıtlı HTTP girişiniz yenilenmeli. Yeniden gocker login çalıştırın.")

func sameAddress(a, b string) bool {
	x, err1 := parseAddress(a)
	y, err2 := parseAddress(b)
	return err1 == nil && err2 == nil && x == y
}

func (s *session) login(ctx context.Context, in input) error {
	address, token, localFile, err := s.askLogin(ctx, in)
	if err != nil {
		return err
	}
	if s.panel, err = s.loginPanel(address, token, localFile, false); err != nil {
		return err
	}
	var me struct {
		User struct {
			Name     string `json:"name"`
			Email    string `json:"email"`
			RoleID   string `json:"roleId"`
			RoleName string `json:"roleName"`
			Locale   string `json:"locale"`
		} `json:"user"`
	}
	if _, err := s.panel.get(ctx, "/me", &me); err != nil {
		var known *core.Error
		if errors.As(err, &known) && known.Status == 401 {
			return problem("bad_token", "The panel does not know this key. Copy it again; it may also have expired or been deleted.", "Panel bu anahtarı tanımıyor. Yeniden kopyalayın; süresi dolmuş ya da silinmiş de olabilir.")
		}
		return err
	}
	if me.User.Email == "" {
		return errNotGocker
	}
	if err := save(saved{Address: s.panel.address, Token: token, Locale: me.User.Locale, LocalFile: localFile, ExplicitHTTP: localFile == "" && strings.HasPrefix(s.panel.address, "http://")}); err != nil {
		return err
	}
	s.locale = Locale() // from now on the terminal speaks the language of the panel account
	s.good(core.Tf("Signed in to %s as %s (%s).", "%s adresine %s (%s) olarak giriş yapıldı.", s.panel.address, word(me.User.Name), word(s.roleName(me.User.RoleID, me.User.RoleName))))
	if s.sudo {
		s.say(core.T("Try: sudo gocker status\nThis sign-in belongs to the administrator of this machine: write sudo in front of the other commands too.", "Deneyin: sudo gocker status\nBu giriş bu makinenin yöneticisine aittir: diğer komutların başına da sudo yazın."))
	} else {
		s.say(core.T("Try: gocker status", "Deneyin: gocker status"))
	}
	s.envWins()
	return nil
}

// roleName translates the built-in roles with the words of the panel; other roles have the name somebody gave them.
func (s *session) roleName(id, name string) string {
	switch id {
	case core.RoleOwner:
		return s.text("Owner", "Sahip")
	case core.RoleAdmin:
		return s.text("Administrator", "Yönetici")
	case core.RoleDeveloper:
		return s.text("Developer", "Geliştirici")
	case core.RoleViewer:
		return s.text("Viewer", "İzleyici")
	}
	return name
}

// askLogin collects the address and the key.
func (s *session) askLogin(ctx context.Context, in input) (address, token, localFile string, err error) {
	if len(in.words) == 1 {
		address = in.words[0]
		if strings.HasPrefix(address, "gkr_") {
			return "", "", "", misused("Do not write your key into the command: it would stay in your terminal's history. Write only the address; we ask for the key.", "Anahtarınızı komuta yazmayın: terminalinizin geçmişinde kalır. Yalnızca adresi yazın, anahtarı biz sorarız.")
		}
	} else if s.LocalToken != nil {
		if localFile, token, err = s.LocalToken(ctx); err == nil && localFile != "" || ctx.Err() != nil {
			return "", token, localFile, err
		}
		var known *core.Error
		if errors.As(err, &known) && !known.Message.IsZero() { // there is a panel here, and we know what is in the way
			return "", "", "", &core.Error{Code: known.Code, Err: err, Message: core.Join("\n", known.Message,
				core.T("For a panel on another machine: gocker login <address>", "Başka bir makinedeki panel için: gocker login <adres>"))}
		}
		if !s.keyboard {
			return "", "", "", errNoLocalPanel.With(err)
		}
		s.note(core.T("There is no panel on this machine that you can sign in to like this, so we need its address.", "Bu makinede bu şekilde giriş yapabileceğiniz bir panel yok, bu yüzden adresi gerekiyor."))
	}
	if address == "" {
		if !s.keyboard {
			return "", "", "", misused("Write the address of the panel.", "Panelin adresini yazın.")
		}
		if address, err = s.ask(ctx, core.T("Address of the panel:", "Panelin adresi:")); err != nil {
			return "", "", "", err
		}
	}
	if address, err = parseAddress(address); err != nil {
		return "", "", "", err
	}
	if err := s.checkRoad(ctx, address); err != nil { // before anybody types a key for nothing
		return "", "", "", err
	}
	if s.keyboard {
		s.note(core.T("Create a key in the panel: Settings → Devices and keys → New key.\nTo deploy with it, turn off “May only look, not change”.", "Panelde bir anahtar oluşturun: Ayarlar → Oturumlar ve anahtarlar → Yeni anahtar.\nOnunla yayına almak için “Yalnızca bakabilir, değiştiremez” seçeneğini kapatın."))
	}
	token, err = s.secret(ctx, core.T("Key (not shown while you type):", "Anahtar (yazarken görünmez):"), func() (string, error) { return readLine(s.Stdin, 4<<10) })
	return address, strings.TrimSpace(token), "", err
}

var errNoLocalPanel = problem("no_local_panel",
	"We could not sign in to a panel on this machine. Write its address: gocker login <address>\nIf the panel is on this machine, run this as the same user as Gocker, for example with sudo.",
	"Bu makinedeki bir panele giriş yapamadık. Adresini yazın: gocker login <adres>\nPanel bu makinedeyse bunu Gocker ile aynı kullanıcı olarak çalıştırın, örneğin sudo ile.")

// checkRoad refuses http:// to a public address. A name that cannot be looked up fails later with its own words.
func (s *session) checkRoad(ctx context.Context, address string) error {
	host, plain := strings.CutPrefix(address, "http://")
	if !plain {
		return nil
	}
	_, err := s.privateAddrs(ctx, hostname(host))
	var known *core.Error
	if errors.As(err, &known) {
		return err
	}
	return ctx.Err()
}

func (s *session) logout(context.Context, input) error {
	path, err := loginFile()
	if err != nil {
		return err
	}
	switch err := os.Remove(path); {
	case errors.Is(err, fs.ErrNotExist):
		s.say(core.T("You were not signed in.", "Zaten giriş yapmamıştınız."))
	case err != nil:
		return problem("logout", "The saved key in %s could not be deleted. Delete that file yourself.", "%s dosyasındaki kayıtlı anahtar silinemedi. Bu dosyayı kendiniz silin.", path).With(err)
	default:
		s.say(core.T(
			"Signed out. The key itself still works until you delete it in the panel: Settings → Devices and keys.",
			"Çıkış yapıldı. Anahtarın kendisi, siz onu panelde silene kadar çalışmaya devam eder: Ayarlar → Oturumlar ve anahtarlar."))
	}
	s.envWins()
	return nil
}

// envWins tells that the stored sign-in is not what the next command will use.
func (s *session) envWins() {
	if os.Getenv("GOCKER_URL") != "" || os.Getenv("GOCKER_TOKEN") != "" {
		s.note(core.T("GOCKER_URL or GOCKER_TOKEN is set in this terminal and is used instead of the saved sign-in.", "Bu terminalde GOCKER_URL ya da GOCKER_TOKEN ayarlı; kayıtlı giriş yerine onlar kullanılır."))
	}
}
