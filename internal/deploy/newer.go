package deploy

import (
	"context"
	"log/slog"
	"math/rand/v2"
	"path"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/boracomet/gocker/internal/core"
	"github.com/boracomet/gocker/internal/lazyre"
	"github.com/boracomet/gocker/internal/runtime"
	"github.com/boracomet/gocker/internal/store"
)

// An app from a registry is pinned to the content its image had when it was published. Once a night Gocker asks what
// stands behind the name now. People hear once that something newer is there, or it goes live by itself when they
// want that. A registry that does not answer is asked again the next night; that is nobody's problem.

const (
	imageRound = 10 * time.Minute // how often we look whether an app is due
	imageHour  = 4                // of the local time, after the backups
	imageSoon  = time.Hour        // before the next try when something was in the way
)

// digester is a Driver that knows under which digests its machine got an image.
type digester interface {
	Digests(ctx context.Context, artifact string) ([]string, error)
}

// nextNight is when an app is asked about next. The minutes are left to chance, so that not everybody asks at once.
func nextNight(now time.Time) time.Time {
	y, m, d := now.Date()
	minute := rand.IntN(50)
	at := now
	for ; at.Before(now.Add(6 * time.Hour)); d++ {
		at = time.Date(y, m, d, imageHour, minute, 0, 0, now.Location())
	}
	return at
}

// lookAtImages asks about every app whose time has come. Only one round runs at a time.
func (s *Service) lookAtImages() {
	if s.o.Newest == nil || !s.asking.CompareAndSwap(false, true) {
		return
	}
	defer s.asking.Store(false)
	now := s.now()
	apps, err := s.st.ImagesDue(s.base, now.UnixMilli(), now.Add(48*time.Hour).UnixMilli())
	if err != nil {
		slog.Warn("apps to look for newer images not read", "err", err)
		return
	}
	answers := map[string]string{} // several apps may use one image
	var news []core.App
	for _, app := range apps {
		if s.base.Err() != nil {
			break
		}
		told, err := s.lookAtImage(s.base, app, answers)
		if err != nil {
			slog.Warn("newer image not looked for", "app", app.ID, "err", err)
		}
		if told {
			news = append(news, app)
		}
	}
	s.notifyNewer(news)
}

// lookAtImage asks about one app and tells whether people should hear of the answer.
func (s *Service) lookAtImage(ctx context.Context, app core.App, answers map[string]string) (tell bool, err error) {
	// The backup of the app before it may have taken hours, and people went on working.
	if app, err = s.st.App(ctx, app.ID); err != nil || app.Desired != core.StateRunning {
		return false, err
	}
	all, err := s.st.ImageNews(ctx, app.ID)
	if err != nil {
		return false, err
	}
	n := all[app.ID]
	if n.Image != app.Image {
		n = store.ImageNews{AppID: app.ID, Image: app.Image}
	}
	n.NextAt = nextNight(s.now()).UnixMilli()
	tell, err = s.compareImage(ctx, app, &n, answers)
	if ctx.Err() != nil {
		return false, nil // the next start looks again
	}
	if err != nil {
		slog.Debug("no answer about newer images", "app", app.ID, "err", err)
	}
	return tell, s.st.SetImageNews(ctx, n)
}

func (s *Service) compareImage(ctx context.Context, app core.App, n *store.ImageNews, answers map[string]string) (tell bool, err error) {
	if app.ServerID != "" && runtime.OnlyHere(app.Image) {
		return false, nil // that registry is on the server, and only the server reaches it
	}
	cur, err := s.st.Deployment(ctx, app.CurrentID)
	if err != nil {
		return false, err
	}
	drv, err := s.driver(ctx, app.Place())
	if err != nil {
		n.NextAt = s.now().Add(imageSoon).UnixMilli()
		return false, err
	}
	d, ok := drv.(digester)
	if !ok {
		return false, nil
	}
	have, err := d.Digests(ctx, cur.Artifact)
	if err != nil || len(have) == 0 { // built on this machine: no registry knows it
		return false, err
	}
	digest, asked := answers[app.Image]
	if !asked {
		digest, err = s.o.Newest(ctx, app.Image)
		answers[app.Image] = digest
	}
	if err != nil || digest == "" {
		return false, err
	}
	n.AnsweredAt = s.now().UnixMilli()
	if slices.Contains(have, digest) {
		n.NewerThan, n.Done, n.Told = "", digest, false
		return false, nil
	}
	n.NewerThan = app.CurrentID
	if n.Done == digest {
		return false, nil
	}
	had, err := s.st.HadImage(ctx, app.ID, digest)
	switch {
	case err != nil:
		return false, err
	case had: // it did not work, or somebody went back from it
		n.Done = digest
		return false, nil
	case app.AutoDeploy && checkSelfUpdate(app, s.isDatabase(app)) == nil:
		return false, s.updateItself(ctx, app, n, digest)
	}
	tell, n.Done, n.Told = !n.Told, digest, true
	return tell, nil
}

// updateItself asks for a version with the newer image, after a backup when the app keeps data. From there on it is a
// version like every other: it may wait for an approval, and when it does not work the old one stays.
func (s *Service) updateItself(ctx context.Context, app core.App, n *store.ImageNews, digest string) error {
	releases, err := s.st.Releases(ctx, app.ID)
	if err != nil {
		return err
	}
	if until := releases[app.ID].FrozenUntil(s.now()); !until.IsZero() {
		n.NextAt = min(n.NextAt, until.UnixMilli()) // only then, so that the backup is fresh
		return nil
	}
	cur, err := s.st.Deployment(ctx, app.CurrentID)
	if err != nil {
		return err
	}
	vols, err := s.st.Volumes(ctx, app.ID)
	if err != nil {
		return err
	}
	if s.o.Backup != nil && s.keepsData(ctx, s.o.Drivers.Get(app.Place()), app.ID, cur.Artifact, vols) {
		if err := s.o.Backup(ctx, app.ID); err != nil { // people hear of it from there
			return err
		}
		now, err := s.st.App(ctx, app.ID) // that may have taken long
		if err != nil || now.CurrentID != app.CurrentID || now.Image != app.Image || !now.AutoDeploy {
			n.NextAt = s.now().Add(imageSoon).UnixMilli()
			return err
		}
	}
	if _, err := s.Deploy(ctx, core.DeployRequest{AppID: app.ID, Trigger: core.TriggerImage}); err != nil {
		return err // the next night: every try makes a backup, and that pushes an older one out
	}
	n.Done = digest
	return nil
}

// renewed ends a version that would only start the content again that is live. An engine goes on with the copy it has
// when a download fails, for example because the registry allows no more of them today.
func (r *rollout) renewed(ctx context.Context) error {
	cur, err := r.s.st.Deployment(ctx, r.app.CurrentID)
	if err != nil || cur.Artifact != r.d.Artifact {
		return err
	}
	r.d.Artifact = ""
	if d, ok := r.drv.(digester); ok && r.s.o.Newest != nil {
		digest, err := r.s.o.Newest(ctx, r.app.Image)
		have, err2 := d.Digests(ctx, cur.Artifact)
		if err == nil && err2 == nil && slices.Contains(have, digest) {
			r.say(core.T("The newer image has the same content as the one that is live, so nothing has to be changed.",
				"Yeni imajın içeriği yayındakiyle aynı, bu yüzden hiçbir şeyin değişmesi gerekmiyor."))
			return errNotNeeded
		}
	}
	return errNotHandedOut
}

var errNotHandedOut = core.Unavailable("newer_image_missing", core.T(
	"The registry has a newer image, but it could not be downloaded now, so nothing was changed. Press “Publish the newer image” later to try again.",
	"Depoda daha yeni bir imaj var ama şu anda indirilemedi, bu yüzden hiçbir şey değiştirilmedi. Yeniden denemek için daha sonra “Yeni imajı yayınla” düğmesine basın."))

func (s *Service) notifyNewer(apps []core.App) {
	switch len(apps) {
	case 0:
		return
	case 1:
		s.o.Notify.Notify(s.base, core.Event{Kind: core.EventNewerImage, Severity: core.SeverityInfo, AppID: apps[0].ID, Link: "/apps/" + apps[0].ID,
			Title: core.Tf("%s: a newer image is there", "%s: daha yeni bir imaj var", apps[0].Name),
			Body: core.Tf("%s has new content in its registry. Open the app and press “Publish the newer image” when it suits you.",
				"%s için deposunda yeni bir içerik var. Uygulamayı açın ve uygun olduğunuzda “Yeni imajı yayınla” düğmesine basın.", apps[0].Image)})
		return
	}
	names := make([]string, 0, len(apps))
	for _, a := range apps {
		names = append(names, a.Name)
	}
	s.o.Notify.Notify(s.base, core.Event{Kind: core.EventNewerImage, Severity: core.SeverityInfo, Link: "/apps",
		Title: core.Tf("Newer images are there for %d apps", "%d uygulama için daha yeni imaj var", len(apps)),
		Body: core.Tf("%s. Open each app and press “Publish the newer image” when it suits you.",
			"%s. Her uygulamayı açın ve uygun olduğunuzda “Yeni imajı yayınla” düğmesine basın.", strings.Join(names, ", "))})
}

// databases are programs that cannot open the files of another main version, by the last part of their image's name.
var databases = []string{"postgres", "postgresql", "postgis", "pgvector", "timescaledb", "timescaledb-ha", "mysql", "mysql-server", "percona", "mariadb", "mongo", "mongodb",
	"redis", "valkey", "keydb", "clickhouse", "clickhouse-server", "elasticsearch", "opensearch", "influxdb", "cassandra", "couchdb", "neo4j", "cockroach", "rabbitmq", "meilisearch", "typesense", "surrealdb", "arangodb", "scylla", "questdb"}

func (s *Service) isDatabase(app core.App) bool {
	if s.o.Template != nil && app.TemplateID != "" {
		if t, ok := s.o.Template(app.TemplateID); ok && t.Category == "database" {
			return true
		}
	}
	name, _ := cutTag(app.Image)
	return slices.Contains(databases, path.Base(name))
}

// mainInTag finds a main version in a tag such as 18-alpine, v8.4 or latest-pg17.
var mainInTag = lazyre.New(`^v?\d|(?:^|-)pg\d`)

// checkSelfUpdate tells why an image cannot be renewed by itself.
func checkSelfUpdate(app core.App, database bool) error {
	_, tag := cutTag(app.Image)
	switch {
	case strings.Contains(app.Image, "@"):
		return core.Bad("autoDeploy", "pinned_image", core.T(
			"The name of this image ends in a checksum, so it always means the same content. Take that part away to get newer ones.",
			"Bu imajın adı bir sağlama toplamıyla bitiyor, yani hep aynı içeriği gösterir. Yenilerini almak için o bölümü silin."))
	case database && !mainInTag.MatchString(tag):
		return core.Bad("autoDeploy", "no_main_version", core.T(
			"A newer main version of a database cannot open the old data. So name the main version in the image first, for example postgres:18; then it can be renewed by itself.",
			"Bir veritabanının yeni ana sürümü eski verileri açamaz. Bu yüzden önce imajda ana sürümü yazın, örneğin postgres:18; o zaman kendiliğinden yenilenebilir."))
	}
	return nil
}

// cutTag splits the name of an image, without a digest, from its tag.
func cutTag(image string) (name, tag string) {
	image, _, _ = strings.Cut(image, "@")
	if i := strings.LastIndexByte(image, ':'); i > strings.LastIndexByte(image, '/') {
		return image[:i], image[i+1:]
	}
	return image, ""
}

// newsView is what the panel shows about the image of an app.
type newsView struct {
	Newer     bool   `json:"newer"`     // the registry has something newer under the same name
	CheckedAt int64  `json:"checkedAt"` // when it last answered, 0 = never
	Offer     string `json:"offer"`     // the image that this ready-made app comes with today, when that is a newer version
}

func (s *Service) newsView(app core.App, n store.ImageNews) *newsView {
	if app.Driver != core.DriverDocker || app.HasCode() || strings.Contains(app.Image, "@") { // a checksum always means the same content
		return nil
	}
	v := newsView{}
	if n.Image == app.Image {
		v.CheckedAt, v.Newer = n.AnsweredAt, n.NewerThan != "" && n.NewerThan == app.CurrentID
	}
	if s.o.Template != nil && app.TemplateID != "" {
		if t, ok := s.o.Template(app.TemplateID); ok && isNewerTag(app.Image, t.Image, t.Category == "database") {
			v.Offer = t.Image
		}
	}
	return &v
}

var (
	tagNumber = lazyre.New(`^v?(\d+(?:\.\d+)*)`)
	digits    = lazyre.New(`[\d.]+`)
)

// isNewerTag tells whether offer is a later version of the same image that people can go to directly: at most one main
// version ahead, and none at all for a database.
func isNewerTag(have, offer string, database bool) bool {
	name, tag := cutTag(have)
	name2, tag2 := cutTag(offer)
	a, b := tagNumber.FindStringSubmatch(tag), tagNumber.FindStringSubmatch(tag2)
	if name != name2 || a == nil || b == nil || digits.ReplaceAllString(tag, "") != digits.ReplaceAllString(tag2, "") {
		return false // another kind of the image, chosen by a person
	}
	was, now := versionParts(a[1]), versionParts(b[1])
	if step := now[0] - was[0]; step < 0 || step > 1 || step == 1 && database {
		return false
	}
	n := min(len(was), len(now)) // 6 already means the newest 6.1
	return slices.Compare(now[:n], was[:n]) > 0
}

func versionParts(version string) (out []int) {
	for part := range strings.SplitSeq(version, ".") {
		n, _ := strconv.Atoi(part)
		out = append(out, n)
	}
	return out
}
