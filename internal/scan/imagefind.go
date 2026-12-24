package scan

import (
	"slices"
	"strings"

	"github.com/boracomet/gocker/internal/core"
)

// how an app came to its images, which decides what helps against a hole in one.
type origin int

const (
	readyMade origin = iota // somebody else made the image
	builtHere               // Gocker built it on an image of somebody else
	composed                // part of a project of several containers
)

// of narrows it down to one image: some parts of a project are built here, and those have no name.
func (o origin) of(im Image) origin {
	if o == composed && im.Name == "" {
		return builtHere
	}
	return o
}

func (o origin) fix() core.Text {
	switch o {
	case builtHere:
		return core.T(
			"Publish the app again: Gocker then builds it on the newest copy of its base image. If the hole is still there afterwards, the makers of that image have not taken the fix in yet; another version in the FROM line of a Dockerfile may have it.",
			"Uygulamayı yeniden yayınlayın: Gocker onu temel imajın en yeni kopyasıyla kurar. Açık sonra da duruyorsa, o imajı yapanlar düzeltmeyi henüz almamıştır; Dockerfile'ın FROM satırındaki başka bir sürümde düzeltme olabilir.")
	case composed:
		return core.T(
			"Publish the app again: Gocker then downloads the newest copies of its images. If the hole is still there afterwards, choose a newer version of this image in the compose file.",
			"Uygulamayı yeniden yayınlayın: Gocker imajlarının en yeni kopyalarını indirir. Açık sonra da duruyorsa, compose dosyasında bu imajın daha yeni bir sürümünü seçin.")
	}
	return core.T(
		"Publish the app again: Gocker then downloads the newest copy of this image. If the hole is still there afterwards, choose a newer version of the image in the settings of the app.",
		"Uygulamayı yeniden yayınlayın: Gocker bu imajın en yeni kopyasını indirir. Açık sonra da duruyorsa, uygulamanın ayarlarında imajın daha yeni bir sürümünü seçin.")
}

// oldSystem is the finding for an image whose system nobody repairs any more.
func oldSystem(im Image, o origin) Finding {
	f := Finding{
		Key: findingKey(KindImage, "over", im.Service, im.System), Kind: KindImage, Severity: High, File: im.File,
		Title: core.Tf("%s gets no security fixes any more", "%s artık güvenlik düzeltmesi almıyor", im.System),
		Detail: core.T(
			"Its makers have stopped looking after this version of the system. New holes in it stay open, and most of them are not even written down, so this list cannot be complete.",
			"Sistemin bu sürümüne yapımcıları artık bakmıyor. İçindeki yeni açıklar açık kalır; çoğu kayda bile geçmez, bu yüzden bu liste tam olamaz."),
		Fix: core.T(
			"Choose a newer version of the image, one that is built on a newer system.",
			"İmajın daha yeni, daha yeni bir sistem üzerine kurulmuş bir sürümünü seçin."),
	}
	if o == builtHere {
		f.Fix = core.T(
			"Write a newer base image in the FROM line of the Dockerfile and publish the app again.",
			"Dockerfile'ın FROM satırına daha yeni bir temel imaj yazın ve uygulamayı yeniden yayınlayın.")
	}
	return f
}

// imageFindings turns the answers about the packages of images into findings. Only holes with a fix are among them.
// The others are counted in Image.Unfixed, because a list of hundreds of things nobody can do anything about helps no one.
func (a answers) imageFindings(images []Image, pkgs []pkg, o origin) []Finding {
	var out []Finding
	byFile := map[string]*Image{}
	for i := range images {
		images[i].Unfixed = Counts{}
		byFile[images[i].File] = &images[i]
		if images[i].Over {
			out = append(out, oldSystem(images[i], o.of(images[i])))
		}
	}
	seen := map[string]bool{}
	for _, p := range pkgs {
		im := byFile[p.File]
		if im == nil {
			continue
		}
		family, _, _ := strings.Cut(p.Eco, ":")
		for _, g := range groups(withoutBulletins(a.vulns[p.id()])) {
			f, problem := packageFinding(p, g)
			f.Kind, f.Key = KindImage, findingKey(KindImage, family, im.Service, p.Name+"\x00"+problem)
			if seen[f.Key] || len(out) >= maxHeld { // Red Hat has the same hole in two lists
				continue
			}
			seen[f.Key] = true
			if f.FixedIn == "" {
				im.Unfixed.add(f.Severity, 1)
				continue
			}
			f.Fix = o.of(*im).fix()
			out = append(out, f)
		}
	}
	return out
}

// withoutBulletins leaves out entries that only sum up others in the list, as Debian and Ubuntu publish them.
func withoutBulletins(list []*advisory) []*advisory {
	alone := map[string]bool{}
	for _, a := range list {
		if len(a.about) == 1 {
			alone[a.about[0]] = true
		}
	}
	var out []*advisory
	for _, a := range list {
		if len(a.about) > 1 && !slices.ContainsFunc(a.about, func(n string) bool { return !alone[n] }) {
			continue
		}
		out = append(out, a)
	}
	return out
}
