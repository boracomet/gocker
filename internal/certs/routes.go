package certs

import (
	"bytes"
	"context"
	"crypto/x509"
	"database/sql"
	"encoding/json"
	"net/url"
	"slices"
	"strings"
	"time"

	"github.com/gin-gonic/gin"

	"github.com/boracomet/gocker/internal/core"
	"github.com/boracomet/gocker/internal/httpx"
)

// Routes implements httpx.Module.
func (s *Service) Routes(_, api *gin.RouterGroup) {
	g := api.Group("/certificates", httpx.Need(core.CapSettings))
	g.GET("", s.get)
	g.POST("", s.o.Confirm, s.post)
	g.DELETE("/:id", s.o.Confirm, s.delete)
	g.PUT("/authority", s.o.Confirm, s.putAuthority)
}

type view struct {
	ID        string    `json:"id"`
	Names     []string  `json:"names"`
	Issuer    string    `json:"issuer"`
	StartsAt  int64     `json:"startsAt"`
	EndsAt    int64     `json:"endsAt"`
	CreatedAt int64     `json:"createdAt"`
	Problem   core.Text `json:"problem"`
	Note      core.Text `json:"note"`
}

func (s *Service) view(r *row) view {
	v := view{ID: r.id, Names: r.names, CreatedAt: r.createdAt}
	if r.cert == nil {
		v.Problem = core.T("The key of this certificate cannot be read. Add the certificate again.", "Bu sertifikanın anahtarı okunamıyor. Sertifikayı yeniden ekleyin.")
		return v
	}
	leaf := r.cert.Leaf
	v.Issuer, v.StartsAt, v.EndsAt = issuerOf(r), leaf.NotBefore.UnixMilli(), leaf.NotAfter.UnixMilli()
	switch s.stage(r) {
	case toldEnded:
		v.Problem = core.T("It has ended.", "Süresi doldu.")
	case toldSoon, toldLastWeek:
		v.Problem = core.T("It ends soon. Add the new one here.", "Süresi yakında doluyor. Yenisini buradan ekleyin.")
	}
	if len(r.cert.Certificate) == 1 && !bytes.Equal(leaf.RawIssuer, leaf.RawSubject) {
		v.Note = core.T("Only this one certificate was in the text. If the authority gave you more of them (a chain), add it again together with those. Otherwise some phones and programs refuse it.",
			"Metinde yalnızca bu sertifika vardı. Kurum size başka sertifikalar da (bir zincir) verdiyse onlarla birlikte yeniden ekleyin. Yoksa bazı telefonlar ve programlar onu reddeder.")
	}
	return v
}

func (s *Service) get(c *gin.Context) {
	items := []view{}
	for _, r := range *s.all.Load() {
		items = append(items, s.view(r))
	}
	httpx.OK(c, gin.H{"items": items, "authority": s.authorityView()})
}

func (s *Service) authorityView() gin.H {
	a := s.Authority()
	return gin.H{"url": a.URL, "keyId": a.KeyID, "root": a.Root}
}

func (s *Service) post(c *gin.Context) {
	var in struct {
		Certificate string `json:"certificate"`
		Key         string `json:"key"`
	}
	if !httpx.Bind(c, &in) {
		return
	}
	p, cert, err := read(in.Certificate, in.Key, s.now())
	if err != nil {
		httpx.Fail(c, err)
		return
	}
	ctx := c.Request.Context()
	r := &row{id: core.NewID("crt"), names: namesOf(cert.Leaf), pair: p, cert: cert, createdAt: core.Now()}
	if err := s.add(ctx, r, httpx.User(c).UserID); err != nil {
		httpx.Fail(c, err)
		return
	}
	s.o.Audit.Record(ctx, httpx.User(c), "certificate.add", "settings", "certificates", map[string]any{"names": r.names})
	s.Changed(ctx)
	s.poke()
	httpx.OK(c, gin.H{"item": s.view(r)})
}

// add keeps a certificate in the place of one for the same names.
func (s *Service) add(ctx context.Context, r *row, by string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	raw, _ := json.Marshal(r.names)
	names := string(raw)
	others := 0
	for _, o := range *s.all.Load() {
		if !slices.Equal(o.names, r.names) {
			others++
		}
	}
	if others >= most {
		return core.Conflict("too_many_certificates", core.Tf("At most %d certificates can be kept. Remove those that nobody needs any more.", "En fazla %d sertifika saklanabilir. Artık gerekmeyenleri kaldırın.", most))
	}
	err := s.st.Tx(ctx, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, `DELETE FROM certificates WHERE names=?`, names); err != nil {
			return err
		}
		_, err := tx.ExecContext(ctx, `INSERT INTO certificates (id, names, chain, key_enc, created_by, created_at) VALUES (?,?,?,?,?,?)`,
			r.id, names, r.pair.Chain, s.st.Box.Seal(scope(r.id), r.pair.Key), by, r.createdAt)
		return err
	})
	if err != nil {
		return err
	}
	return s.load(context.WithoutCancel(ctx))
}

func (s *Service) delete(c *gin.Context) {
	ctx, id := c.Request.Context(), c.Param("id")
	s.mu.Lock()
	all := *s.all.Load()
	i := slices.IndexFunc(all, func(r *row) bool { return r.id == id })
	err := error(core.ErrNotFound)
	if i >= 0 {
		if _, err = s.st.DB.ExecContext(ctx, `DELETE FROM certificates WHERE id=?`, id); err == nil {
			err = s.load(context.WithoutCancel(ctx))
		}
	}
	s.mu.Unlock()
	if err != nil {
		httpx.Fail(c, err)
		return
	}
	s.o.Audit.Record(ctx, httpx.User(c), "certificate.remove", "settings", "certificates", map[string]any{"names": all[i].names})
	s.Changed(ctx)
	httpx.OK(c, nil)
}

func (s *Service) putAuthority(c *gin.Context) {
	var in struct {
		URL   string  `json:"url"`
		KeyID string  `json:"keyId"`
		Key   *string `json:"key"` // null keeps the one from before
		Root  string  `json:"root"`
	}
	if !httpx.Bind(c, &in) {
		return
	}
	s.mu.Lock()
	old := s.Authority()
	s.mu.Unlock()
	a := core.Authority{URL: strings.TrimSpace(in.URL), KeyID: strings.TrimSpace(in.KeyID), Root: strings.TrimSpace(in.Root)}
	if in.Key != nil {
		a.Key = core.PlainMAC(*in.Key)
	} else if a.URL == old.URL && a.KeyID == old.KeyID {
		a.Key = old.Key
	}
	if a.URL == "" {
		a = core.Authority{}
	} else if err := checkAuthority(a); err != nil {
		httpx.Fail(c, err)
		return
	}
	ctx, cancel := context.WithTimeout(c.Request.Context(), 40*time.Second)
	defer cancel()
	if a.URL != "" {
		if err := s.TryAuthority(ctx, a); err != nil {
			httpx.Fail(c, err)
			return
		}
	}
	s.mu.Lock()
	err := s.keepAuthority(ctx, a)
	s.mu.Unlock()
	if err != nil {
		httpx.Fail(c, err)
		return
	}
	s.o.Audit.Record(ctx, httpx.User(c), "certificate.authority", "settings", settingAuthority, map[string]any{"url": a.URL, "keyId": a.KeyID})
	if a != old {
		s.Moved(ctx)
	}
	httpx.OK(c, gin.H{"authority": s.authorityView()})
}

func checkAuthority(a core.Authority) error {
	u, err := url.Parse(a.URL)
	switch {
	case err != nil || u.Scheme != "https" || u.Host == "" || u.User != nil || len(a.URL) > 500:
		return core.Bad("url", "bad_address", core.T("Type the address of the ACME directory. It begins with https://", "ACME dizininin adresini yazın. https:// ile başlar."))
	case len(a.KeyID) > 500:
		return core.Bad("keyId", "bad_value", core.T("The ID is too long.", "Kimlik çok uzun."))
	case a.KeyID != "" && a.Key == "":
		return core.Bad("key", "missing_key", core.T("Enter the key that belongs to this ID.", "Bu kimliğe ait anahtarı girin."))
	case a.KeyID == "" && a.Key != "":
		return core.Bad("keyId", "missing_key_id", core.T("Enter the ID that belongs to this key.", "Bu anahtara ait kimliği girin."))
	}
	if raw, err := core.MACKey(a.Key); err != nil || a.Key != "" && len(raw) < 8 {
		return core.Bad("key", "bad_account_key", core.T("This key is not complete, or it is another one. Copy the HMAC key exactly as the authority shows it.", "Bu anahtar eksik ya da başka bir anahtar. HMAC anahtarını kurumun gösterdiği gibi kopyalayın."))
	}
	if a.Root != "" && (len(a.Root) > longest || !x509.NewCertPool().AppendCertsFromPEM([]byte(a.Root))) {
		e := *errNoCert
		e.Field = "root"
		return &e
	}
	return nil
}
