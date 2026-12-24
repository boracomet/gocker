package build

import "github.com/boracomet/gocker/internal/core"

// migrationNote is for a project that brings changes of its database along. Nothing runs them unasked: they cannot be
// taken back, and the database may not be connected yet.
func migrationNote(cmd string) core.Text {
	return core.Tf(
		"This project can update its database itself. To have that done before every new version, write %s into the field “Command before a new version”.",
		"Bu proje veritabanını kendisi güncelleyebiliyor. Bunun her yeni sürümden önce yapılması için “Yeni sürümden önceki komut” alanına %s yazın.", cmd)
}
