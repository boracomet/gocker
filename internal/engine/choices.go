package engine

import (
	"context"
	"os"
	"path/filepath"
	"strings"

	"github.com/boracomet/gocker/internal/core"
)

const arm = "arm64"

// macApp is a program for the Mac. Its maker signs it with a key that Apple gave to the team.
type macApp struct {
	id, name, app, team string
	socket              string // a part of the address it listens on
	source              string // ARCH stands for arm64 or amd64
	host                string
	size                int // of the download, roughly, in MB
	terms               core.Text
	termsURL            string
}

var macApps = []macApp{
	{"docker", "Docker Desktop", "Docker.app", "9BNSXJN65R", "/.docker/", "https://desktop.docker.com/mac/main/ARCH/Docker.dmg", "desktop.docker.com", 600, dockerTerms, dockerTermsURL},
	{"orbstack", "OrbStack", "OrbStack.app", "HUAQ24HBR6", "/.orbstack/", "https://orbstack.dev/download/stable/latest/ARCH", "orbstack.dev", 500,
		core.T("Free for personal, non-commercial use. For work it needs a paid plan.", "Kişisel ve ticari olmayan kullanım için ücretsizdir. İş için ücretli plan gerekir."), "https://orbstack.dev/pricing"},
}

var dockerTerms = core.T("Free for personal use and for companies with fewer than 250 people and less than 10 million US dollars a year. Larger ones and public authorities need a paid plan.",
	"Kişisel kullanım için ve 250 kişiden az çalışanı, yılda 10 milyon ABD dolarından az geliri olan şirketler için ücretsizdir. Daha büyükler ve kamu kurumları için ücretli plan gerekir.")

const dockerTermsURL = "https://docs.docker.com/subscription/desktop-license/"

// choices lists what helps on this machine: opening what is there or, when nothing is, installing something.
// state is the one of core.DriverStatus; without one the trouble is another, and none of this would help.
func (s *Service) choices(state string) []choice {
	if state == "" || s.o.Fixed {
		return nil
	}
	switch s.goos {
	case "darwin":
		if s.root {
			return nil // a service of the whole Mac has no desktop to open a program on
		}
		return s.onMac()
	case "windows":
		if s.o.Hidden {
			return nil
		}
		return s.onWindows()
	case "linux":
		if !s.root {
			return nil
		}
		prepare := func(ctx context.Context, j *job) error {
			j.say(core.T("Docker is being prepared. This takes a few minutes.", "Docker hazırlanıyor. Bu birkaç dakika sürer."))
			return s.exec(ctx, j, nil, "/bin/sh", "-c", Prepare)
		}
		return []choice{{ID: "docker", Name: "Docker", Installed: state == core.EngineStopped, open: prepare, install: prepare,
			About: core.T("Gocker uses the installer of Docker itself, from get.docker.com. It adds Docker's own package source to this server.",
				"Gocker, Docker'ın kendi kurucusunu kullanır (get.docker.com). Bu sunucuya Docker'ın kendi paket kaynağını ekler.")}}
	}
	return nil
}

func (s *Service) onMac() []choice {
	var there, others []choice
	bound := s.o.Driver.Bound()
	for _, m := range macApps {
		x := choice{ID: m.id, Name: m.name, Terms: m.terms, TermsURL: m.termsURL}
		if path := s.macPath(m); path != "" {
			if !strings.Contains(bound, "/.") || strings.Contains(bound, m.socket) { // the panel stays with the engine it knows
				x.Installed = true
				x.open = func(ctx context.Context, j *job) error { return s.exec(ctx, j, nil, "/usr/bin/open", path) }
				there = append(there, x)
			}
			continue
		}
		x.About = core.Tf("Gocker downloads it from %s (about %d MB), checks the signature of its maker and puts it into the Applications folder of the computer that Gocker runs on. Then it opens, shows its terms and may ask for the password of that Mac.",
			"Gocker onu %s adresinden indirir (yaklaşık %d MB), üreticisinin imzasını kontrol eder ve Gocker'ın çalıştığı bilgisayarın Uygulamalar klasörüne koyar. Sonra açılır, şartlarını gösterir ve o Mac'in parolasını isteyebilir.", m.host, m.size)
		x.install = func(ctx context.Context, j *job) error { return s.installOnMac(ctx, j, m) }
		others = append(others, x)
	}
	if len(there) > 0 || bound != "" {
		return there
	}
	return others
}

func (s *Service) macPath(m macApp) string {
	for _, dir := range []string{s.apps, filepath.Join(s.home, "Applications")} {
		if p := filepath.Join(dir, m.app); exists(p) {
			return p
		}
	}
	return ""
}

const windowsHost = "desktop.docker.com"

func (s *Service) onWindows() []choice {
	x := choice{ID: "docker", Name: "Docker Desktop", Terms: dockerTerms, TermsURL: dockerTermsURL}
	if path := windowsPath(); path != "" {
		x.Installed = true
		x.open = func(ctx context.Context, j *job) error { return s.startOnWindows(ctx, j, path) }
		return []choice{x}
	}
	x.About = core.Tf("Gocker downloads it from %s (about %d MB), checks the signature of its maker and starts its installer on the computer that Gocker runs on. Go on in its window there.",
		"Gocker onu %s adresinden indirir (yaklaşık %d MB), üreticisinin imzasını kontrol eder ve kurucusunu Gocker'ın çalıştığı bilgisayarda başlatır. Oradaki penceresinde devam edin.", windowsHost, 600)
	x.install = s.installOnWindows
	return []choice{x}
}

// windowsPath finds Docker Desktop, installed for everybody or for one person.
func windowsPath() string {
	for _, dir := range [][2]string{{"ProgramFiles", `Docker\Docker`}, {"LOCALAPPDATA", `Programs\DockerDesktop`}} {
		if base := os.Getenv(dir[0]); base != "" {
			if p := filepath.Join(base, dir[1], "Docker Desktop.exe"); exists(p) {
				return p
			}
		}
	}
	return ""
}

func exists(path string) bool { _, err := os.Stat(path); return err == nil }

// Prepare installs Docker on a Linux machine with its own installer where it is missing, starts it and lets the
// account use it.
const Prepare = `set -e
export LC_ALL=C
exec 2>&1
if [ "$(id -u)" = 0 ]; then as=; else as="sudo -n"; fi
if [ "$(uname -s)" != Linux ]; then echo "Install Docker Desktop on this system by hand."; exit 1; fi
if ! command -v docker >/dev/null 2>&1; then
  echo "Downloading Docker's installer from https://get.docker.com"
  file=$(mktemp)
  if command -v curl >/dev/null 2>&1; then curl -fsSL https://get.docker.com -o "$file"; else wget -qO "$file" https://get.docker.com; fi
  $as sh "$file"
  rm -f "$file"
fi
if command -v systemctl >/dev/null 2>&1; then $as systemctl enable --now docker; else $as service docker start || true; fi
if [ -n "$as" ] && ! id -nG | tr ' ' '\n' | grep -qx docker; then
  $as usermod -aG docker "$(id -un)"
  echo "The account $(id -un) may use Docker now."
fi
echo "Done."
`
