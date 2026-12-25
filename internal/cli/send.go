package cli

import (
	"archive/tar"
	"compress/gzip"
	"context"
	"errors"
	"io"
	"io/fs"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/boracomet/gocker/internal/core"
	"github.com/boracomet/gocker/internal/gitsrc"
	"github.com/boracomet/gocker/internal/scan"
)

const (
	sendSilence = 5 * time.Minute // without any progress we give up; the panel looks at the code when all has arrived
	usualPort   = 3000            // the panel suggests the same one
)

// sent is what the panel answers to code that arrived.
type sent struct {
	Item    gitsrc.Upload    `json:"item"`
	Found   *gitsrc.Detected `json:"found"`
	Problem core.Text        `json:"problem"`
	Notes   []core.Text      `json:"notes"`
}

// create makes a new app from a folder or a packed file.
func (s *session) create(ctx context.Context, in input) error {
	name, from := strings.TrimSpace(in.words[0]), "."
	if len(in.words) == 2 {
		from = in.words[1]
	}
	port := -1
	if in.has("port") {
		n, err := strconv.Atoi(in.options["port"])
		if err != nil || n < 0 || n > 65535 {
			return misused("The port is a number from 1 to 65535, or 0 for a program without a web page.", "Port 1 ile 65535 arasında bir sayıdır; web sayfası olmayan bir program için 0 yazın.")
		}
		port = n
	}
	bare, body := in.has("no-container"), map[string]any{"name": name}
	if err := room(in, body); err != nil {
		return err
	}
	switch {
	case in.has("template") && (len(in.words) == 2 || in.has("dir") || bare || port >= 0):
		return misused("A ready-made app takes no folder, no --port and no --no-container.", "Hazır bir uygulama klasör, --port ya da --no-container almaz.")
	case in.has("template") && in.has("storage"): // ours would take the place of those it needs
		return misused("A ready-made app knows itself which folders it keeps. Leave out --storage.", "Hazır bir uygulama hangi klasörleri saklayacağını kendisi bilir. --storage yazmayın.")
	case bare && in.has("on"):
		return misused("On another server apps only run in a container. Leave out --no-container or --on.", "Başka bir sunucuda uygulamalar yalnızca konteynerde çalışır. --no-container ya da --on yazmayın.")
	}
	if err := s.signedIn(); err != nil {
		return err
	}
	var list appList
	if _, err := s.panel.get(ctx, "/apps", &list); err != nil {
		return err
	}
	for _, a := range list.Items {
		if a.Slug == fold(name) || strings.EqualFold(a.Name, name) {
			return problem("app_exists", "There is an app called %s already. To give it new code: gocker deploy %s %s", "%s adında bir uygulama zaten var. Ona yeni kod vermek için: gocker deploy %s %s", word(a.Name), word(a.Slug), word(from))
		}
	}
	if in.has("on") { // before everything is sent for nothing
		id, err := s.serverID(ctx, in.options["on"])
		if err != nil {
			return err
		}
		body["serverId"] = id
	} else if err := s.canRun(ctx, bare); err != nil {
		return err
	}
	if in.has("template") {
		body["source"], body["templateId"] = core.SourceTemplate, in.options["template"]
		app, d, err := s.make(ctx, body)
		if err != nil {
			return err
		}
		s.good(core.Tf("Created %s. Its page in the panel shows its password and how other apps reach it.", "%s oluşturuldu. Paneldeki sayfası şifresini ve diğer uygulamaların ona nasıl ulaştığını gösterir.", word(app.Name)))
		return s.follow(ctx, app, d, in.has("no-wait"))
	}
	got, err := s.sendCode(ctx, from, "")
	if err != nil {
		return err
	}
	body["source"], body["uploadId"] = core.SourceUpload, got.Item.ID
	if dir := strings.Trim(filepath.ToSlash(in.options["dir"]), "/"); dir != "" && dir != "." {
		got.Found, got.Problem = nil, core.Text{}
		if _, err := s.panel.get(ctx, "/uploads/"+url.PathEscape(got.Item.ID)+"/inspect?dir="+url.QueryEscape(dir), &got); err != nil {
			return err
		}
		body["rootDir"] = dir
	}
	switch f := got.Found; {
	case bare && f != nil && f.RunCmd == "":
		return problem("needs_container", "We do not know how to start this code without a container. Leave out --no-container, or create the app in the panel, where you can type the command.", "Bu kodun konteyner olmadan nasıl başlatılacağını bilmiyoruz. --no-container yazmayın ya da uygulamayı komutu yazabileceğiniz panelde oluşturun.")
	case !bare && f != nil && f.Compose != nil && (len(f.Compose.Services) > 1 || (f.Language == "" && !f.Dockerfile)):
		if in.has("memory") || in.has("cpu") || in.has("storage") {
			return problem("in_compose", "This project has a compose file (%s), and limits and kept folders are written in there. Leave out --memory, --cpu and --storage.", "Bu projenin bir compose dosyası var (%s); sınırlar ve saklanan klasörler onun içinde yazılır. --memory, --cpu ve --storage yazmayın.", word(f.Compose.File))
		}
		service := f.Compose.Service
		if port < 0 {
			port = f.Compose.Port
		}
		if port == 0 {
			service = ""
		}
		body["driver"], body["port"], body["web"] = core.DriverCompose, port, service != ""
		body["compose"] = map[string]any{"file": f.Compose.File, "service": service}
		s.say(core.Tf("Found a compose file: %s.", "Bir compose dosyası bulundu: %s.", word(f.Compose.File)))
	case f != nil && (f.Dockerfile || f.Language != ""):
		if port < 0 {
			if port = f.Port; port == 0 {
				port = usualPort
			}
		}
		body["driver"], body["port"], body["web"], body["buildMethod"] = core.DriverDocker, port, port > 0, "auto"
		if bare {
			body["driver"], body["buildMethod"], body["runCmd"] = core.DriverProcess, "command", f.RunCmd
			s.say(core.Tf("It will be started with: %s", "Şu komutla başlatılacak: %s", word(f.RunCmd)))
		} else if f.Dockerfile {
			body["buildMethod"], body["dockerfile"] = "dockerfile", "Dockerfile"
			s.say(core.T("Found a Dockerfile, we will use it.", "Bir Dockerfile bulundu, onu kullanacağız."))
		} else {
			s.say(core.Tf("This looks like %s.", "Bu bir %s projesine benziyor.", word(f.Label)))
		}
		if port > 0 {
			s.say(core.Tf("It should answer on port %d. Another one: --port", "%d numaralı porttan yanıt vermesi beklenir. Başkası için: --port", port))
		}
	case !got.Problem.IsZero():
		return &core.Error{Code: "not_recognised", Message: got.Problem}
	default:
		return problem("not_recognised", "We could not recognise this code, so no app was made. Add a Dockerfile, or create it in the panel, where you can type the commands.", "Bu kodu tanıyamadık, bu yüzden uygulama oluşturulmadı. Bir Dockerfile ekleyin ya da komutları yazabileceğiniz panelde oluşturun.")
	}
	app, d, err := s.make(ctx, body)
	if err != nil {
		return err
	}
	s.good(core.Tf("Created %s. To send newer code later: gocker deploy %s %s", "%s oluşturuldu. Sonra yeni kod göndermek için: gocker deploy %s %s", word(app.Name), word(app.Slug), word(from)))
	if st, err := os.Stat(filepath.Join(from, ".env")); err == nil && st.Mode().IsRegular() {
		s.note(core.Tf("Your .env file was not sent. If the app needs its values: gocker env %s set NAME --secret", ".env dosyanız gönderilmedi. Uygulama içindeki değerlere ihtiyaç duyuyorsa: gocker env %s set AD --secret", word(app.Slug)))
	}
	return s.follow(ctx, app, d, in.has("no-wait"))
}

// make asks the panel for a new app, which it publishes at once.
func (s *session) make(ctx context.Context, body map[string]any) (appView, core.Deployment, error) {
	var made struct {
		Item       appView         `json:"item"`
		Deployment core.Deployment `json:"deployment"`
	}
	_, err := s.panel.call(ctx, http.MethodPost, "/apps", body, &made)
	if err == nil && (made.Item.ID == "" || made.Deployment.ID == "") {
		err = errNotGocker
	}
	return made.Item, made.Deployment, err
}

// canRun asks the panel whether its machine has what the app needs.
func (s *session) canRun(ctx context.Context, bare bool) error {
	var list struct {
		Items []core.DriverStatus `json:"items"`
	}
	if _, err := s.panel.get(ctx, "/drivers", &list); err != nil {
		return err
	}
	for _, d := range list.Items {
		if bare || d.Name != core.DriverDocker || d.Available {
			continue
		}
		return &core.Error{Code: "no_docker", Message: core.Join(" ", d.Problem, d.Fix, core.T(
			"To run the app directly on that machine instead, without the protection of a container: --no-container",
			"Uygulamayı konteynerin koruması olmadan doğrudan o makinede çalıştırmak için: --no-container"))}
	}
	return nil
}

// deployCode sends newer code for an app and puts it online.
func (s *session) deployCode(ctx context.Context, app appView, from string, noWait bool, extra func(map[string]any) map[string]any) error {
	if app.Source != core.SourceUpload {
		return core.ErrNotSent
	}
	got, err := s.sendCode(ctx, from, app.ID)
	if err != nil {
		return err
	}
	return s.publish(ctx, app, "/deploy", extra(map[string]any{"uploadId": got.Item.ID}), noWait)
}

// isHome also knows the home folder by another spelling: Windows does not care for capitals, and a link may lead there.
func isHome(folder os.FileInfo) bool {
	dir, err := os.UserHomeDir()
	if err != nil {
		return false
	}
	home, err := os.Stat(dir)
	return err == nil && os.SameFile(home, folder)
}

// sendCode sends a folder, or a packed file just as it is.
func (s *session) sendCode(ctx context.Context, from, appID string) (sent, error) {
	at, err := os.Stat(from)
	if err != nil {
		return sent{}, problem("no_folder", "There is no folder or file called %s.", "%s adında bir klasör ya da dosya yok.", word(from)).With(err)
	}
	abs, err := filepath.Abs(from)
	if err != nil {
		return sent{}, problem("no_folder", "The folder you are in no longer exists.", "Bulunduğunuz klasör artık yok.").With(err)
	}
	q := url.Values{"name": {filepath.Base(abs)}}
	if appID != "" {
		q.Set("appId", appID)
	}
	var body io.ReadCloser
	if at.IsDir() {
		if abs == filepath.Dir(abs) || isHome(at) {
			return sent{}, problem("whole_home", "%s is not the folder of a project. Go into your project first, or name its folder.", "%s bir projenin klasörü değil. Önce projenizin içine girin ya da klasörünü yazın.", word(abs))
		}
		files, err := scan.Files(ctx, abs, func(base string) bool { return gitsrc.LeftOut(base) || gitsrc.OwnEnv(base) })
		if err != nil {
			return sent{}, err
		}
		if len(files) == 0 {
			return sent{}, problem("empty_folder", "There are no files to send in %s.", "%s içinde gönderilecek dosya yok.", word(abs))
		}
		s.say(core.Tf("Sending %s, files: %d …", "%s gönderiliyor, dosya sayısı: %d …", word(filepath.Base(abs)), len(files)))
		q.Set("asIs", "1")
		r, w := io.Pipe()
		go func() { _ = w.CloseWithError(packFolder(w, abs, files)) }()
		body = r
	} else {
		f, err := os.Open(abs)
		if err != nil {
			return sent{}, problem("no_folder", "We may not read %s.", "%s okunamıyor.", word(from)).With(err)
		}
		s.say(core.Tf("Sending %s …", "%s gönderiliyor …", word(filepath.Base(abs))))
		body = f
	}
	defer body.Close()
	var out sent
	if err := s.panel.upload(ctx, "/uploads?"+q.Encode(), body, &out); err != nil {
		return sent{}, err
	}
	if out.Item.ID == "" {
		return sent{}, errNotGocker
	}
	for _, n := range out.Notes {
		s.note(n)
	}
	return out, nil
}

// packFolder writes files as .tar.gz.
func packFolder(w io.Writer, dir string, files []string) error {
	root, err := os.OpenRoot(dir)
	if err != nil {
		return err
	}
	defer root.Close()
	zw, _ := gzip.NewWriterLevel(w, gzip.BestSpeed) // the level is valid
	tw := tar.NewWriter(zw)
	for _, name := range files {
		if err := packFile(tw, root, name); err != nil {
			var known *core.Error
			if errors.As(err, &known) || errors.Is(err, io.ErrClosedPipe) {
				return err
			}
			return problem("file_not_sent", "We could not read %s, or it changed at this moment. Nothing was published.", "%s okunamadı ya da tam bu sırada değişti. Hiçbir şey yayınlanmadı.", word(name)).With(err)
		}
	}
	return errors.Join(tw.Close(), zw.Close())
}

func packFile(tw *tar.Writer, root *os.Root, name string) error {
	path := filepath.FromSlash(name)
	st, err := root.Lstat(path)
	if err != nil {
		return err
	}
	h := &tar.Header{Name: name, Typeflag: tar.TypeReg, Mode: 0o644, Size: st.Size()}
	switch {
	case st.Mode()&fs.ModeSymlink != 0:
		to, err := root.Readlink(path)
		if err != nil {
			return err
		}
		h.Typeflag, h.Size, h.Linkname = tar.TypeSymlink, 0, filepath.ToSlash(to)
		return tw.WriteHeader(h)
	case !st.Mode().IsRegular():
		return errors.New("it is no file any more")
	case st.Mode()&0o111 != 0:
		h.Mode = 0o755
	}
	f, err := root.Open(path)
	if err != nil {
		return err
	}
	defer f.Close()
	if err := tw.WriteHeader(h); err != nil {
		return err
	}
	if n, err := io.Copy(tw, io.LimitReader(f, h.Size)); err != nil || n != h.Size {
		return errors.Join(err, io.ErrUnexpectedEOF)
	}
	return nil
}
