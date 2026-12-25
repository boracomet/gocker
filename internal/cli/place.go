package cli

import (
	"context"
	"path"
	"slices"
	"strconv"
	"strings"

	"github.com/boracomet/gocker/internal/core"
)

// server is a machine an app can be put on, besides the one of the panel.
type server struct {
	ID    string `json:"id"`
	Name  string `json:"name"`
	Ready bool   `json:"ready"`
}

// serverID finds the machine that somebody named.
func (s *session) serverID(ctx context.Context, name string) (string, error) {
	var list struct {
		Items []server `json:"items"`
	}
	if _, err := s.panel.get(ctx, "/places", &list); err != nil {
		return "", err
	}
	if len(list.Items) == 0 {
		return "", problem("no_servers", "This panel knows no other machine. Add one in the panel under Servers, or leave out --on.", "Bu panel başka bir makine tanımıyor. Panelde Sunucular bölümünden ekleyin ya da --on yazmayın.")
	}
	i := slices.IndexFunc(list.Items, func(x server) bool { return x.ID == name })
	if i < 0 {
		same := slices.DeleteFunc(slices.Clone(list.Items), func(x server) bool { return fold(x.Name) != fold(name) })
		names := make([]string, len(list.Items))
		for i, x := range list.Items {
			names[i] = "  " + word(x.Name)
			if len(same) > 1 {
				names[i] += "  " + word(x.ID)
			}
		}
		all := strings.Join(names, "\n")
		switch {
		case len(same) > 1:
			return "", problem("many_servers", "Several servers are called %s. Use the ID behind the name:\n%s", "%s adında birden fazla sunucu var. Adın yanındaki kimliği kullanın:\n%s", word(name), all)
		case len(same) == 0:
			return "", problem("no_server", "There is no server called %s. There are:\n%s\nWithout --on the app goes to the machine of the panel.", "%s adında bir sunucu yok. Olanlar:\n%s\n--on yazmazsanız uygulama panelin makinesine konur.", word(name), all)
		}
		i = slices.IndexFunc(list.Items, func(x server) bool { return x.ID == same[0].ID })
	}
	if x := list.Items[i]; !x.Ready {
		return "", problem("server_not_ready", "%s is not ready for apps right now. The panel says why under Servers.", "%s şu anda uygulamalar için hazır değil. Nedenini panel Sunucular bölümünde söyler.", word(x.Name))
	}
	return list.Items[i].ID, nil
}

// room reads what an app may use and where it keeps data.
func room(in input, body map[string]any) error {
	if in.has("memory") {
		n, err := strconv.Atoi(in.options["memory"])
		if err != nil || n < 1 {
			return misused("Write the memory in megabytes after --memory, for example 512.", "--memory seçeneğinden sonra belleği megabayt olarak yazın, örneğin 512.")
		}
		body["memoryMb"] = n
	}
	if in.has("cpu") {
		n, err := strconv.ParseFloat(strings.Replace(in.options["cpu"], ",", ".", 1), 64)
		if err != nil || !(n >= 0.05 && n <= 1024) {
			return misused("Write how many processor cores the app may use after --cpu, at least 0.05, for example 0.5.", "--cpu seçeneğinden sonra uygulamanın kaç işlemci çekirdeği kullanabileceğini yazın, en az 0.05, örneğin 0.5.")
		}
		body["cpuMilli"] = int(n*1000 + 0.5)
	}
	if in.has("storage") {
		var vols []core.Volume
		for _, dir := range strings.Split(in.options["storage"], ",") {
			if dir = strings.TrimSpace(dir); !strings.HasPrefix(dir, "/") || path.Clean(dir) == "/" {
				return misused("Write full paths inside the app after --storage, for example /data.", "--storage seçeneğinden sonra uygulamanın içindeki tam yolları yazın, örneğin /data.")
			}
			vols = append(vols, core.Volume{Name: core.StorageName(dir, vols), Path: dir})
		}
		body["volumes"] = vols
	}
	return nil
}
