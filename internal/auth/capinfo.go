package auth

import "github.com/boracomet/gocker/internal/core"

type capOption struct {
	ID    core.Cap  `json:"id"`
	Name  core.Text `json:"name"`
	Help  core.Text `json:"help"`
	Risky bool      `json:"risky"`
}

// capOptions explains every capability to somebody who has never managed a server.
var capOptions = []capOption{
	{core.CapAppsCreate, core.T("Create apps", "Uygulama oluşturma"),
		core.T("Add new apps from a code repository, an image or the list of ready-made apps.", "Bir kod deposundan, bir imajdan ya da hazır uygulamalar listesinden yeni uygulama ekler."), false},
	{core.CapHostRun, core.T("Run programs directly on the server", "Programları doğrudan sunucuda çalıştırma"),
		core.T("Such programs are not kept apart from the rest: they can read and change everything Gocker can. Give this only to people you trust fully.", "Bu programlar diğerlerinden ayrılmaz: Gocker'ın erişebildiği her şeyi okuyup değiştirebilirler. Yalnızca tamamen güvendiğiniz kişilere verin."), true},
	{core.CapReposManage, core.T("Connect GitHub", "GitHub bağlama"),
		core.T("Connect GitHub accounts and choose which code repositories the panel can use.", "GitHub hesaplarını bağlar ve panelin hangi kod depolarını kullanabileceğini seçer."), false},
	{core.CapUsersManage, core.T("Manage people", "Kişileri yönetme"),
		core.T("Invite and remove people and change their roles, but never beyond what this role may do itself.", "Kişileri davet eder, çıkarır ve rollerini değiştirir; ancak kendi rolünün yetkilerini aşamaz."), true},
	{core.CapMonitoring, core.T("See resource use", "Kaynak kullanımını görme"),
		core.T("See how busy the server is: processor, memory, disk and network.", "Sunucunun ne kadar yoğun olduğunu görür: işlemci, bellek, disk ve ağ."), false},
	{core.CapAlerts, core.T("Manage alerts", "Uyarıları yönetme"),
		core.T("Decide when the panel warns and where the messages go. The messages name every app, also those this role cannot see. Checks of addresses can also ask machines inside your network whether they answer.", "Panelin ne zaman uyaracağını ve iletilerin nereye gideceğini belirler. İletilerde, bu rolün göremediği uygulamalar dahil tüm uygulamaların adı geçer. Adres denetimleri, ağınızın içindeki makinelere yanıt verip vermediklerini de sorabilir."), false},
	{core.CapSecurity, core.T("See the security check", "Güvenlik denetimini görme"),
		core.T("See what is safe on this machine and on your other servers, and what should be fixed.", "Bu makinede ve diğer sunucularınızda nelerin güvenli olduğunu, nelerin düzeltilmesi gerektiğini görür."), false},
	{core.CapMail, core.T("Manage e-mail", "E-postayı yönetme"),
		core.T("Send a test message, see which messages were sent and check the mail records of a domain. Only owners and administrators can choose the mail server.", "Deneme iletisi gönderir, hangi iletilerin gönderildiğini görür ve bir alan adının e-posta kayıtlarını denetler. E-posta sunucusunu yalnızca sahipler ve yöneticiler seçebilir."), false},
	{core.CapBackups, core.T("Manage backups", "Yedekleri yönetme"),
		core.T("Make, download, restore and delete backups of the apps this role can change. A backup holds all data of an app. Backups of the panel itself are only for owners and administrators.", "Bu rolün değiştirebildiği uygulamaların yedeğini alır, indirir, geri yükler ve siler. Bir yedek, uygulamanın tüm verilerini içerir. Panelin kendi yedekleri yalnızca sahipler ve yöneticiler içindir."), true},
	{core.CapNetwork, core.T("Manage access and ports", "Erişimi ve portları yönetme"),
		core.T("Choose the networks and devices that can reach the panel and add devices to the private tunnel. Open ports of this machine for apps this role can change. A mistake here can let strangers reach the sign-in page or lock people out. Only owners and administrators can set up the tunnel, open the panel to the internet or change its address.", "Panele hangi ağların ve cihazların ulaşabileceğini seçer ve özel tünele cihaz ekler. Bu rolün değiştirebildiği uygulamalar için bu makinenin portlarını açar. Buradaki bir hata, yabancıların giriş sayfasına ulaşmasına ya da kişilerin dışarıda kalmasına yol açabilir. Tüneli kurmayı, paneli internete açmayı ve adresini değiştirmeyi yalnızca sahipler ve yöneticiler yapabilir."), true},
	{core.CapServers, core.T("Manage servers", "Sunucuları yönetme"),
		core.T("Add and remove the machines apps run on, and install Docker there. The panel can do everything on such a machine. Only owners and administrators can open a command line there.", "Uygulamaların çalıştığı makineleri ekler, çıkarır ve oraya Docker kurar. Panel böyle bir makinede her şeyi yapabilir. Komut satırını yalnızca sahipler ve yöneticiler açabilir."), true},
	{core.CapSettings, core.T("Change panel settings", "Panel ayarlarını değiştirme"),
		core.T("Change what applies to everybody: who needs two-step sign-in, sign-ins for private images, shared variables, where logs are sent, Cloudflare and redirects.", "Herkesi etkileyen ayarları değiştirir: iki adımlı girişin kimler için zorunlu olduğu, özel imajlar için giriş bilgileri, ortak değişkenler, günlüklerin gönderildiği yerler, Cloudflare ve yönlendirmeler."), true},
	{core.CapAudit, core.T("See the activity list", "İşlem geçmişini görme"),
		core.T("See who did what and when, for the whole panel.", "Panelin tamamında kimin neyi ne zaman yaptığını görür."), false},
}

// roleLabel names a role in a sentence. People see the built-in ones in their own language.
func roleLabel(id, name string) core.Text {
	switch id {
	case core.RoleOwner:
		return core.T("Owner", "Sahip")
	case core.RoleAdmin:
		return core.T("Administrator", "Yönetici")
	case core.RoleDeveloper:
		return core.T("Developer", "Geliştirici")
	case core.RoleViewer:
		return core.T("Viewer", "İzleyici")
	}
	return core.Plain(name)
}
