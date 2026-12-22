package config

import "github.com/boracomet/gocker/internal/core"

// MakeDataDir creates the data folder so that only Gocker's own account can look into it. Every command that may
// be the first to write there calls it.
func (c Config) MakeDataDir() error { return makeDataDir(c.DataDir) }

func foreignFolder(dir string) *core.Error {
	return &core.Error{Status: 500, Code: "foreign_data_folder", Message: core.Tf(
		"The folder %s was made by another account, so what is in it cannot be trusted. Delete it or move it away, then start Gocker again.",
		"%s klasörünü başka bir hesap oluşturmuş, bu yüzden içindekilere güvenilemez. Klasörü silin ya da başka bir yere taşıyın, sonra Gocker'ı yeniden başlatın.", dir)}
}
