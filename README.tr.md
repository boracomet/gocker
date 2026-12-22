<p align="center"><img src="web/static/assets/img/gocker.svg" width="360" alt="Balinasının üstünde duran Gocker gopher'ı"></p>

# Gocker

Uygulamalarınızı herkesin anlayabileceği bir web panelinden yayına alın. Linux, macOS, Windows ve FreeBSD için tek ve küçük bir Go programı. [English](README.md)

- **Kodunuz kendiliğinden yayında.** GitHub'ı bağlayın, bir depo seçin, bu kadar. Yeni kod kesintisiz yayına çıkar; açılmayan bir sürüm çalışanın yerini asla almaz. Tek tıkla geri dönersiniz.
- **Docker bilmeniz gerekmez.** Gocker; Go, Node, Python, PHP, Ruby, Rust, Java, .NET, Deno ve düz HTML projelerini tanır. Dockerfile da olur. FreeBSD gibi Docker olmayan sistemlerde uygulamalar doğrudan makinede çalışabilir.
- **Hazır uygulamalar ve veritabanları**: PostgreSQL, MySQL, Redis, WordPress, n8n ve diğerleri.
- **Alan adları ve ücretsiz sertifikalar**, kendiliğinden yenilenir.
- **Kişiler ve roller.** Bir role yalnızca görmesi gereken depoları ve uygulamaları verin; görebilir mi, kullanabilir mi, değiştirebilir mi, siz seçin.
- **Baştan özel.** Panel yalnızca makinenin kendisinde açılır. Adım adım kurulan split tunnel (WireGuard) kendi cihazlarınızı içeri alır, başka kimseyi almaz.
- **İki adımlı giriş, parola kontrolü, hareket listesi, API anahtarları.**
- **Kaynak takibi, uyarılar ve güvenlik kontrolü**: sade bir dille, her düzeltme için kopyalanacak komutla.
- **Kod taraması**: her yeni sürümde kodda unutulmuş parolaları, açığı bilinen paketleri ve riskli Dockerfile satırlarını bulur.
- **E-posta**: kendi SMTP hesabınız, tekrar deneyen bir kuyruk ve e-posta için gereken DNS kayıtlarının kontrolü.
- **Yedekler**: panelin ve uygulama verilerinin yedeği, isterseniz her gün.
- Türkçe ve İngilizce, açık ve koyu görünüm.

## Kurulum

Konteyner uygulamaları için Docker (ya da Podman) gerekir. Yoksa Gocker nasıl kurulacağını söyler.

Her sistem için tek betik. Güncellemek için yeniden çalıştırın.

**Linux, macOS, FreeBSD.** `sudo sh` ile 80 ve 443 portlarında sistem servisi olur. Kendi bilgisayarınızda `sudo` yazmayın, o zaman yalnızca sizin için çalışır.

```sh
curl -fsSL https://github.com/boracomet/gocker/releases/latest/download/install.sh | sudo sh
```

**Windows**, aynı betik, yönetici olarak açılmış PowerShell'de (Git Bash'te yukarıdaki komut da olur):

```powershell
irm https://github.com/boracomet/gocker/releases/latest/download/install.sh | iex
```

Bu depo özelken betiği sürüm sayfasından indirin ve `GITHUB_TOKEN` değişkenine depoyu okuyabilen bir anahtar yazın.

**Kaynaktan** (Go 1.27):

```sh
go run ./cmd/gocker
```

Gocker, içinde tek kullanımlık kurulum kodu olan bir adres yazar. Açın ve hesabınızı oluşturun. Uzak bir sunucudaysanız önce kendi bilgisayarınızda `ssh -L 7878:127.0.0.1:7878 siz@sunucu` çalıştırın; sonrasında panel, telefonunuz ve bilgisayarınız için tünel kurmanıza yardım eder.

## Terminalde

Her gün yaptığınız işler terminalden de yapılır; sunucuda ya da kendi bilgisayarınızda. Panelde Ayarlar → Oturumlar ve anahtarlar bölümünden bir anahtar oluşturun, sonra:

```sh
gocker login https://panel.example.com
gocker apps
gocker deploy blog      # günlüğü izler; yayına çıkamazsa çıkış kodu 1 olur
gocker logs blog
gocker rollback blog
gocker env blog set API_KEY --secret
gocker scan .           # klasördeki parolaları, açığı bilinen paketleri ve riskli Dockerfile satırlarını bulur; panel gerekmez
```

`--json` betikler için ham yanıtı yazar; CI'da `GOCKER_URL` ve `GOCKER_TOKEN` girişin yerini tutar. Tüm komutlar: `gocker help`.

## Bilmeniz iyi olur

- Bir panel bir makineyi yönetir. Docker Compose projeleri, birden çok sunucu, posta kutusu barındırma ve Git alt modülleri desteklenmez.
- Aynı paneldeki uygulamalar ortak bir özel ağı paylaşır; bir uygulama veritabanına adıyla ulaşabilir. Birbirine ulaşmaması gereken kişilerin uygulamalarını aynı panelde çalıştırmayın.
- Uygulamaları konteynersiz, doğrudan makinede çalıştırabilen kişi orada Gocker kadar yetkilidir. Bir role özellikle izin vermezseniz bunu yalnızca sahipler ve yöneticiler yapabilir.
- Komutlar ve ortam değişkenleri: [README.md](README.md#in-the-terminal). İç yapısı: [docs/ARCHITECTURE.md](docs/ARCHITECTURE.md).

## Teşekkür

Maskot, Renée French'in tasarladığı Go gopher'ından esinlenen özgün bir çizimdir ([CC BY 4.0](https://creativecommons.org/licenses/by/4.0/)). Gocker bağımsız bir projedir; Docker, Inc. ya da Go projesiyle bir bağı yoktur.
