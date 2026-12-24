package engine

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/boracomet/gocker/internal/core"
)

const (
	maxDownload = 3 << 30
	workPrefix  = "engine-" // folders in our data folder
)

var (
	errNotFetched = core.Unavailable("engine_not_fetched", core.T("The download did not work. Check the internet connection of this machine and try again.",
		"İndirme olmadı. Bu makinenin internet bağlantısını kontrol edip yeniden deneyin."))
	errNotGenuine = core.Unavailable("engine_not_genuine", core.T("The file that arrived is not signed by its maker, so it was thrown away. Nothing was installed.",
		"Gelen dosyada üreticisinin imzası yok, bu yüzden atıldı. Hiçbir şey kurulmadı."))
	errNoRight = core.Unavailable("engine_no_right", core.T("The account that runs Gocker may not put programs into the Applications folder. An administrator of this Mac has to install it.",
		"Gocker'ı çalıştıran hesap Uygulamalar klasörüne program koyamıyor. Bu Mac'in bir yöneticisi kurmalı."))
	errNotStored = core.Unavailable("engine_not_stored", core.T("The program could not be stored on this machine. Is the disk full?",
		"Program bu makineye kaydedilemedi. Disk dolu olabilir mi?"))
	errNotFinished = core.Conflict("engine_not_finished", core.T("The installer ended before Docker Desktop was there. Start again when you are ready.",
		"Kurucu, Docker Desktop yerine konmadan kapandı. Hazır olduğunuzda yeniden başlatın."))
)

func onlyHTTPS(req *http.Request, via []*http.Request) error {
	if req.URL.Scheme != "https" || len(via) > 5 {
		return errors.New("redirected to " + req.URL.Scheme + "://" + req.URL.Host)
	}
	return nil
}

// fetch downloads a file of a maker. Its signature is looked at later: these files change with every version.
func (s *Service) fetch(ctx context.Context, j *job, name, url, file string) error {
	j.say(core.Tf("%s is being downloaded…", "%s indiriliyor…", name))
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return err
	}
	req.Header.Set("User-Agent", "gocker")
	res, err := s.client.Do(req)
	if err != nil {
		return errNotFetched.With(err)
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK || res.ContentLength > maxDownload {
		return errNotFetched.With(fmt.Errorf("%s: %s, %d bytes", url, res.Status, res.ContentLength))
	}
	f, err := os.OpenFile(file, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		return errNotStored.With(err)
	}
	defer f.Close()
	n, err := io.Copy(io.MultiWriter(f, meter{j, res.ContentLength}), io.LimitReader(res.Body, maxDownload+1))
	if disk := (*fs.PathError)(nil); errors.As(err, &disk) {
		return errNotStored.With(err)
	}
	if err != nil || n > maxDownload || res.ContentLength >= 0 && n != res.ContentLength {
		return errNotFetched.With(fmt.Errorf("%s: %d of %d bytes: %w", url, n, res.ContentLength, err))
	}
	if err := f.Close(); err != nil {
		return errNotStored.With(err)
	}
	return nil
}

// meter counts what arrived.
type meter struct {
	j     *job
	total int64
}

func (m meter) Write(p []byte) (int, error) {
	m.j.mu.Lock()
	defer m.j.mu.Unlock()
	m.j.done, m.j.total = m.j.done+int64(len(p)), max(m.total, 0)
	return len(p), nil
}

// installOnMac does what a person does with such a file: open it and drag the program into the Applications folder.
// It never replaces a program that is there.
func (s *Service) installOnMac(ctx context.Context, j *job, m macApp) error {
	work, err := os.MkdirTemp(s.o.DataDir, workPrefix)
	if err != nil {
		return errNotStored.With(err)
	}
	defer os.RemoveAll(work)
	stage := s.stage(work)
	if err := os.Mkdir(stage, 0o700); errors.Is(err, fs.ErrPermission) {
		return errNoRight.With(err) // before anything is downloaded
	} else if err != nil {
		return errNotStored.With(err)
	}
	defer os.RemoveAll(stage)
	image := filepath.Join(work, "image.dmg")
	if err := s.fetch(ctx, j, m.name, strings.ReplaceAll(m.source, "ARCH", s.arch()), image); err != nil {
		return err
	}
	j.say(core.Tf("%s is being checked and installed…", "%s kontrol edilip kuruluyor…", m.name))
	mount := filepath.Join(work, "mount")
	if err := os.Mkdir(mount, 0o700); err != nil {
		return errNotStored.With(err)
	}
	if err := s.exec(ctx, j, nil, "/usr/bin/hdiutil", "attach", "-readonly", "-nobrowse", "-noautoopen", "-mountpoint", mount, image); err != nil {
		return err
	}
	defer s.detach(ctx, j, mount) // runs before the folder is deleted
	copied := filepath.Join(stage, m.app)
	if err := s.exec(ctx, j, nil, "/usr/bin/ditto", filepath.Join(mount, m.app), copied); err != nil {
		return errNotStored.With(err)
	}
	if err := s.genuine(ctx, j, m, copied); err != nil {
		return err
	}
	target := filepath.Join(s.apps, m.app)
	if exists(target) {
		return errChanged
	}
	if err := os.Rename(copied, target); err != nil {
		return errNotStored.With(err)
	}
	return s.exec(ctx, j, nil, "/usr/bin/open", target)
}

// genuine tells whether a program is whole, comes from its maker and was looked at by Apple.
func (s *Service) genuine(ctx context.Context, j *job, m macApp, path string) error {
	rule := `=anchor apple generic and certificate leaf[subject.OU] = "` + m.team + `"`
	if err := s.exec(ctx, j, nil, "/usr/bin/codesign", "--verify", "--deep", "--strict", "-R", rule, path); err != nil {
		return errNotGenuine.With(err)
	}
	if err := s.exec(ctx, j, nil, "/usr/sbin/spctl", "--assess", "--type", "execute", path); err != nil {
		return errNotGenuine.With(err)
	}
	return nil
}

func (s *Service) detach(ctx context.Context, j *job, mount string) {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 30*time.Second)
	defer cancel()
	if s.exec(ctx, j, nil, "/usr/bin/hdiutil", "detach", mount) != nil {
		_ = s.exec(ctx, j, nil, "/usr/bin/hdiutil", "detach", "-force", mount)
	}
}

// sweep removes what an earlier run left behind when the power went out in the middle of it.
func (s *Service) sweep(ctx context.Context) {
	left, _ := filepath.Glob(filepath.Join(s.o.DataDir, workPrefix+"*"))
	for _, dir := range left {
		if mount := filepath.Join(dir, "mount"); s.goos == "darwin" && exists(mount) {
			s.detach(ctx, &job{}, mount)
		}
		if s.goos == "darwin" {
			_ = os.RemoveAll(s.stage(dir))
		}
		_ = os.RemoveAll(dir)
	}
}

// stage is the folder beside the programs of the Mac where one becomes complete, on the same disk as its last place.
func (s *Service) stage(work string) string {
	return filepath.Join(s.apps, ".gocker-"+filepath.Base(work))
}

func (s *Service) arch() string {
	if s.goarch == arm {
		return arm
	}
	return "amd64"
}

// The name of the file reaches PowerShell as a variable, so nothing in it can be read as a command.
const (
	fileVar     = "GOCKER_FILE="
	checkSigned = `$s = Get-AuthenticodeSignature -LiteralPath $env:GOCKER_FILE; "$($s.Status): $($s.SignerCertificate.Subject)"; if ($s.Status -ne 'Valid' -or $s.SignerCertificate.Subject -notmatch '(^|, )O="?Docker,? Inc') { exit 1 }`
	// Start-Process -Wait would also wait for the program that the installer opens at its end.
	runSetup   = `$ErrorActionPreference = 'Stop'; $p = Start-Process -FilePath $env:GOCKER_FILE -PassThru; $null = $p.Handle; $p.WaitForExit()`
	runProgram = `$ErrorActionPreference = 'Stop'; Start-Process -FilePath $env:GOCKER_FILE`
)

func (s *Service) powershell(ctx context.Context, j *job, script, file string) error {
	return s.exec(ctx, j, []string{fileVar + file}, "powershell.exe", "-NoProfile", "-NonInteractive", "-Command", script)
}

func (s *Service) startOnWindows(ctx context.Context, j *job, path string) error {
	return s.powershell(ctx, j, runProgram, path)
}

func (s *Service) installOnWindows(ctx context.Context, j *job) error {
	work, err := os.MkdirTemp(s.o.DataDir, workPrefix)
	if err != nil {
		return errNotStored.With(err)
	}
	defer os.RemoveAll(work)
	setup := filepath.Join(work, "Docker Desktop Installer.exe")
	if err := s.fetch(ctx, j, "Docker Desktop", "https://"+windowsHost+"/win/main/"+s.arch()+"/Docker%20Desktop%20Installer.exe", setup); err != nil {
		return err
	}
	if err := s.powershell(ctx, j, checkSigned, setup); err != nil {
		return errNotGenuine.With(err)
	}
	j.say(core.T("The installer of Docker Desktop is open on the computer that Gocker runs on. Go on in its window.",
		"Docker Desktop kurucusu, Gocker'ın çalıştığı bilgisayarda açık. Oradaki penceresinde devam edin."))
	if err := s.powershell(ctx, j, runSetup, setup); err != nil {
		return err
	}
	path := windowsPath()
	if path == "" {
		return errNotFinished
	}
	return s.startOnWindows(ctx, j, path)
}
