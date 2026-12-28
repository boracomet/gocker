<p align="center"><img src="web/static/assets/img/gocker.svg" width="360" alt="Balinasının üstünde duran Gocker gopher'ı"></p>

# Gocker

Uygulamalarınızı herkesin anlayabileceği bir web panelinden yayına alın. Linux, macOS, Windows ve FreeBSD için tek ve küçük bir Go programı. [English](README.md)

- **Kodunuz kendiliğinden yayında.** GitHub'da onaylayın, bir depo seçin ya da hepsini birden alın, bu kadar; kopyalanacak anahtar yok. GitLab, Gitea, Forgejo, GitHub Enterprise ve diğer Git sunucuları da bir anahtarla bağlanır. Alt modüller ve büyük dosyalar (Git LFS) da gelir. Yeni kod kesintisiz yayına çıkar; açılmayan bir sürüm çalışanın yerini asla almaz. Tek tıkla geri dönersiniz.
- **Ya da GitHub olmadan.** Bir klasörü ya da zip dosyasını tarayıcıya bırakın veya projenizin içinde `gocker create blog .` yazın.
- **Docker bilmeniz gerekmez.** Gocker; Go, Node, Python, PHP, Ruby, Rust, Java, .NET, Deno ve düz HTML projelerini tanır. Dockerfile da olur; isterseniz ayarlar da kodla birlikte [gocker.yaml](docs/APP-FILE.md) dosyasında durur. FreeBSD gibi Docker olmayan sistemlerde uygulamalar doğrudan makinede çalışabilir.
- **38 hazır uygulama ve veritabanı**: PostgreSQL, MySQL, Redis, WordPress, n8n ve diğerleri. Kendi uygulamanızı da hazır uygulama olarak kaydedebilirsiniz; bir imajın yeni sürümü çıkınca Gocker haber verir. Kendi Docker Compose dosyalarınız, yapıştırdığınız bir `docker run` komutu ve özel imaj depolarındaki imajlar da çalışır.
- **Coolify'den ya da Dokploy'dan taşınma.** Eski panelin adresini ve bir anahtarını verirsiniz; Gocker oradaki uygulamaları, veritabanlarını, değişkenleri ve adresleri okur, neleri getirebileceğini gösterir. Eski panelde hiçbir şey değişmez. Eski makineyi sunucu olarak eklerseniz Gocker verileri de kopyalar. Eski panel aynı makinedeyse Gocker bütün sunucuyu dönüştürür: uygulamalar, veritabanları, veriler, adresler ve sertifikalar tek seferde gelir, eski hiçbir şey silinmez ve tek tık her şeyi geri getirir.
- **Kamal'dan taşınma.** Gocker'ı Kamal 2 ile yayın yaptığınız sunucuya kurun ve **Bu sunucuyu dönüştür** düğmesine basın. Roller, yardımcı servisler, veriler, adresler ve sertifikalar birlikte gelir; tek tıkla her şey geri döner. Gocker konteynerleri okur, bu yüzden `deploy.yml` dosyanız da gizli değerleriniz de gerekmez. [Nasıl çalışır](docs/guide/kamal.md)
- **Birden çok makine, tek panel.** Sunucuyu adresi ve parolasıyla ekleyin; orada yalnızca SSH ve Docker gerekir. Uygulamalar verileriyle birlikte makineler arasında taşınır, panelin kendisi de başka bir bilgisayara taşınabilir. İsterseniz ikinci bir sunucudaki Gocker yedekte bekler ve panelin makinesi çökerse onun yerini alır. Dilerseniz yeni sürümleri güçlü makine hazırlar, küçük sunucu yalnızca çalıştırır.
- **Panelden sunucu kiralayın.** Hetzner, DigitalOcean, Amazon, Google, Azure ya da diğer dokuz firmadan birinde sunucu seçin, fiyatı görün; Gocker onu kendi hesabınızla sipariş eder ve kurar. Faturayı firma size keser.
- **Bir uygulamanın birkaç kopyası**, tek makinede ya da birkaç makinede, ziyaretçileri paylaşır ve birbirinin yerine yanıt verir. Yeni bir sürümü önce ziyaretçilerin bir kısmına açabilirsiniz. İsterseniz Gocker yoğunken bir kopya ekler, sakinleşince kaldırır. Arka plan işçileri de birkaç kopya çalışabilir.
- **Uyuyan uygulamalar.** Kimsenin açmadığı bir uygulama durup belleğini boşaltabilir; sonraki ziyaretçi onu birkaç saniyede uyandırır.
- **Birbirine ait uygulamalar için projeler.** Projenin Canlı ve Test gibi ortamları olur; uygulamaları değişkenleri paylaşır, bir rolü tek bir ortama verebilirsiniz. Bir uygulamanın kopyasında, yayındakine dokunmadan deneme yaparsınız. Birkaç uygulama için bunların hiçbiri gerekmez. Bir projenin kendine ait bir ağı da olabilir, böylece başka uygulamalar ona ulaşamaz; bellek, işlemci ve uygulama sayısı için sınır da koyabilirsiniz.
- **Bir değeri bir kez yazın**, birden çok uygulamada kullanın; örneğin posta sunucunuzun adresini. Şirketler onu HashiCorp Vault, OpenBao, AWS Secrets Manager, Azure Key Vault, Google Secret Manager, Doppler, Infisical, 1Password ya da Bitwarden Secrets Manager'da bırakabilir; Gocker her yeni sürümde yeniden okur.
- **İsterseniz önce biri baksın.** Bir sürüm onay bekleyebilir, isterseniz ikinci bir kişiden; seçtiğiniz akşamlarda ve tatillerde hiçbir şey yayına girmez. Geri dönmek her zaman mümkündür.
- **Her pull request için bir önizleme.** Bir değişikliğe yayına girmeden önce kendi adresinde bakın; istek kapanınca önizleme verileriyle birlikte gider. Gizli değerler ve canlı veritabanınıza giden yol, siz izin vermedikçe dışarıda kalır. GitHub, GitLab ve Gitea için.
- **Alan adları ve ücretsiz sertifikalar**, kendiliğinden yenilenir. Her yeni uygulama tek bir ad altında kendi adresini alabilir; bir uygulama `*.example.com` gibi yıldızlı bir adla da yanıt verir. Gocker DNS kayıtlarını Cloudflare'de ve 21 başka firmada sizin için açabilir, Cloudflare'de kalıcı tünel de kurabilir. Kendi sertifikanız ya da başka bir sertifika kurumu da olur.
- **Tek ad, birkaç uygulama.** `shop.example.com` ile `shop.example.com/api` iki ayrı uygulamaya gidebilir; bir oyun sunucusu ya da veritabanı kendine ait bir TCP ya da UDP portu alabilir.
- **Tek depoda birkaç uygulama.** Yalnızca kodu değişenler yayınlanır. Bir uygulama dal yerine `v*` gibi etiketleri izleyebilir; bir uygulamada denediğiniz sürüm, yeniden derlenmeden başka birinde yayına girebilir.
- **Alan adı olmadan geçici adres.** Tek tıkla Cloudflare uygulamaya rastgele bir `trycloudflare.com` adresi verir; ev yönlendiricisinin arkasında da çalışır. Adresi bilen herkes yalnızca o uygulamayı açabilir, paneli değil. Siz kapatınca ya da Gocker yeniden başlayınca biter. Denemek içindir: Cloudflare kesintisiz çalışma sözü vermez ve yoğun zamanlarda yeni adresi açması 20 dakikadan uzun sürebilir; Gocker bir saate kadar bekler.
- **Herkese açık olmasın mı?** Uygulamaya parola koyun, yalnızca belirli adresleri içeri alın, bazılarını engelleyin ya da bir ziyaretçinin istek sayısını sınırlayın. Uygulamada hiçbir şey değişmez.
- **Kendi sözlerinizle bakım sayfası.** Çalışırken açın; uygulama arkada çalışmaya devam eder, siz içeri girmeyi sürdürürsünüz.
- **Kişiler ve roller.** Bir role yalnızca görmesi gereken depoları ve uygulamaları verin; görebilir mi, kullanabilir mi, değiştirebilir mi, siz seçin.
- **Baştan özel.** Panel yalnızca makinenin kendisinde açılır. Adım adım kurulan split tunnel (WireGuard) kendi cihazlarınızı içeri alır, başka kimseyi almaz. Aynı tünel bütün sunucularınıza da ulaşabilir.
- **Geçiş anahtarıyla (passkey) girin**, parola yazmadan: parmak iziniz, yüzünüz, PIN ya da güvenlik anahtarıyla. İsterseniz parolanın yanında doğrulama uygulaması kullanın; şirketinizin kendi girişi (OpenID Connect) de bağlanabilir. Parola kontrolü, hareket kaydı ve yalnızca seçtiğiniz uygulamalara açılabilen API anahtarları.
- **Kaynak takibi, ziyaretler, uyarılar ve güvenlik kontrolü**: sade bir dille, her düzeltme için kopyalanacak komutla. Gocker istediğiniz bir adresi izler ve yanıt vermeyince size haber verir.
- **Uzmanlık istemeyen güvenlik duvarı.** Saldırganlar ve parola deneyenler kendiliğinden dışarıda kalır, siteler istediğiniz ülkelere kapanır, Gocker gerçek ziyaretçi kalabalığını saldırıdan ayırır. Linux'ta gereksiz portları da kapatır; yeni kurallar önce bir dakika denenir, kendinizi dışarıda bırakamazsınız.
- **İsterseniz Claude yönetir.** Claude'a ya da başka bir asistana uygulama parolası gibi ona özel bir anahtar verin: yalnızca baksın, çalışsın ya da tam yetkili olsun. Sonra ne istediğinizi söyleyin.
- **Herkese açık durum sayfası**, isterseniz ziyaretçilerinize neyin çalıştığını ve son 90 günü gösterir.
- **Testler bitince yayınlayın.** Her uygulamanın, çağrılınca onu yayınlayan gizli bir adresi olabilir. GitHub Actions'ta tek satır yeter; Docker Hub ve başka imaj depoları da çağırabilir.
- **Her şey tek dosyada.** `gocker export` projelerinizi ve uygulamalarınızı gizli değerler olmadan yazar, `gocker apply` neyin değişeceğini gösterir ve onayınızdan sonra değiştirir.
- **Tarayıcıda terminal**: her uygulama, bu makine ve sunucularınız için. Dört makineye kadar yan yana durur, istediğiniz tam ekran olur, her biri açılırken durumunu gösterir.
- **Her makinedeki dosyalarınız.** İki klasör yan yana durur; bir sunucudan diğerine ya da masaüstünüzden sürükleyip bırakırsınız. Sildiğiniz önce çöpe gider. Bu makinenin dosyaları siz açana kadar kapalıdır. Bir uygulamanın içine dosya yükleyebilir, ona makinenin bir klasörünü de verebilirsiniz; örneğin NAS'taki fotoğrafları.
- **Uygulamanın içini de görürsünüz**: dosyaları, belirli saatlerde çalışan komutlar ve günlükleri, isterseniz hareket kaydını da Loki, syslog ya da başka bir hizmete gönderme. Gocker'ın ölçtüklerini Prometheus ve Grafana okuyabilir.
- **Her yeni sürümde güvenlik taraması**: kodda unutulmuş parolaları ve riskli Dockerfile satırlarını bulur. Tek düğmeyle kodunuzdaki ve uygulamalarınızın çalıştığı imajlardaki paketleri herkese açık bilinen açıklar listesiyle (osv.dev) de karşılaştırır, bugün kapatabileceklerinizi gösterir.
- **E-posta**: kendi SMTP hesabınız, tekrar deneyen bir kuyruk ve e-posta için gereken DNS kayıtlarının kontrolü.
- **Depolarınızın kopyası**, isterseniz: Gocker, GitHub'daki kodunuzu tüm geçmişiyle kendi makinenizde de tutar, orada silineni saklar. Bir eklentidir, siz açana kadar kapalıdır.
- **Yedekler**: panelin, uygulama verilerinin ve çalışan veritabanlarının yedeği, isterseniz her gün. Şifreli kopyaları herhangi bir S3 depolamasına ya da SFTP ile NAS gibi başka bir bilgisayara gider. Gocker en yenisini haftada bir açıp dener, çalışmayan bir yedek olursa size haber verir. Katalogdaki PostgreSQL ayrıca son günlerin (en çok 30) istediğiniz saniyesine dönebilir.
- **SQLite ya da PostgreSQL.** Her şey tek bir SQLite dosyasında durur; tek bir ayarla PostgreSQL'e geçer.
- **Gocker'ın yeni sürümleri** GitHub'dan gelir ve kendiliğinden kurulur. Yeni sürüm açılmazsa önceki geri gelir.
- Dokuz dil (Türkçe, İngilizce, Almanca, İspanyolca, Fransızca, Portekizce, Çince, Japonca, Korece), açık ve koyu görünüm.

![Genel bakış sayfası: her uygulama durumu, adresi ve sürümüyle](docs/img/overview-tr.webp)

## Ne kadar bellek ister

![Boştaki bellek: Gocker 45 MB, Dokploy 354 MB, Coolify 649 MB](docs/img/memory.svg)

Boş Linux makinelerde ölçüldü (Ubuntu 24.04, Docker 28): Dokploy ve Coolify 22 Aralık 2026'da, Gocker 0.5 26 Aralık'ta. Her ürün kendi resmî komutuyla kuruldu; on dakika dinlenme, sonra beş dakika ölçüm:

| Docker'lı Linux, boşta | Gocker | Dokploy 0.31.13 | Coolify 4.7.13 |
|---|---:|---:|---:|
| Tüm süreçlerinin belleği (PSS) | **45 MB** | 354 MB | 649 MB |
| `docker stats` ölçüsüyle bellek | **13,2 MB** | 195 MB | 475 MB |
| İşlemci, bir çekirdeğin yüzdesi | **%0,05** | %0,2 | %6 |
| Kurulumdan sonra disk | **50 MB** | 2,1 GB | 1,8 GB |

Üçüne de WordPress, n8n ve Uptime Kuma'nın aynı sürümleri kurulduğunda hepsi birlikte (PSS):

| Docker'lı Linux, üç uygulamayla, boşta | Gocker 0.3.1 | Dokploy 0.31.13 | Coolify 4.7.13 |
|---|---:|---:|---:|
| Panelin kendisi | **45 MB** | 404 MB | 661 MB |
| Üç uygulama | 828 MB | 821 MB | 824 MB |
| Docker motoru | 160 MB | 185 MB | 209 MB |
| Toplam | **1.034 MB** | 1.410 MB | 1.697 MB |

Mac'te Gocker boşta **18 MB** bellek kullanır (Etkinlik Monitörü'nün gösterdiği sayı); Dokploy ve Coolify Linux sunucuları içindir, macOS'te doğrudan çalışmaz. Bunların hepsi dinlenme hâlidir: ziyaretçiler ve derlemeler her üründe daha fazlasını ister. Gocker'ın ilk sürümü 33 MB kullanıyordu; aradaki fark o günden beri öğrendikleridir. Ayrıntılar: [docs/BENCHMARK.md](docs/BENCHMARK.md) (İngilizce). Resimli kullanım örnekleri [İngilizce README](README.md#what-you-can-do-with-it) dosyasında.

## Kurulum

Konteyner uygulamaları için Docker (ya da Podman) gerekir. Kapalıysa ya da kurulu değilse panelde bunun için bir düğme çıkar: Mac'te ve Windows'ta Docker Desktop'ı, Mac'te isterseniz OrbStack'i açar ya da kurar; Linux sunucuda Docker'ın kendi paketlerini kurar. Siz basmadan hiçbir şey kurulmaz.

Her sistem için tek betik. Güncellemek için yeniden çalıştırın.

**Linux, macOS, FreeBSD.** `sudo sh` ile 80 ve 443 portlarında sistem servisi olur. Kendi bilgisayarınızda `sudo` yazmayın, o zaman yalnızca sizin için çalışır.

```sh
curl -fsSL https://github.com/boracomet/gocker/releases/latest/download/install.sh | sudo sh
```

Zaten root musunuz? `sudo` yazmayın. curl yok mu? `wget -qO- <adres> | sudo sh`, FreeBSD'de `fetch -qo - <adres> | sh`. Başka bir sürüm için: `… | sudo VERSION=v0.1.0 sh`. Yeni sürüm açılmazsa önceki sürüm kendiliğinden geri gelir.

**Windows**, aynı betik, yönetici olarak açılmış PowerShell'de. Yine yönetici olarak açılmış Git Bash'te ilk komutu sonunda `| sh` ile kullanın:

```powershell
irm https://github.com/boracomet/gocker/releases/latest/download/install.sh | iex
```

**Kaynaktan** (Go 1.27):

```sh
go run ./cmd/gocker
```

Gocker, içinde tek kullanımlık kurulum kodu olan bir adres yazar. Açın ve hesabınızı oluşturun. Uzak bir sunucudaysanız önce kendi bilgisayarınızda `ssh -o ExitOnForwardFailure=yes -L 7878:127.0.0.1:7878 siz@sunucu` çalıştırın; sonrasında panel, telefonunuz ve bilgisayarınız için tünel kurmanıza yardım eder.

## Terminalde

Her gün yaptığınız işler terminalden de yapılır; sunucuda ya da kendi bilgisayarınızda. Panelde Ayarlar → Oturumlar ve anahtarlar bölümünden bir anahtar oluşturun (bununla yayınlamak isterseniz "Yalnızca bakabilir" işaretini kaldırın), sonra:

```sh
gocker login https://panel.example.com
gocker apps
gocker create shop .    # bulunduğunuz klasörden uygulama oluşturur; Git deposu gerekmez
gocker deploy shop .    # ona yeni kodu gönderir
gocker deploy blog      # günlüğü izler; yayına çıkamazsa çıkış kodu 1 olur
gocker logs blog
gocker connect shop-db   # veritabanı DBeaver, psql ve benzerleri için 127.0.0.1'de; internete port açılmaz
gocker rollback blog
gocker approve blog     # onay bekleyen sürümü yayına alır
gocker share blog       # internette geçici bir adres; --stop kapatır
gocker env blog set API_KEY --secret
gocker access blog --password  # yalnızca parolayı bilenler açar; --from, --block, --limit de var
gocker maintenance blog --on   # uygulama yerine kendi sayfanız; --off bitirir
gocker tui              # hepsi tek ekranda, klavyeyle ya da fareyle
gocker scan . --online  # klasördeki parolaları, açığı bilinen paketleri ve riskli Dockerfile satırlarını bulur; panel gerekmez
```

Terminal, panel hesabınızın dilini konuşur. Girişten önce İngilizcedir; `GOCKER_LANG=tr` yazarsanız Türkçe olur (kurulum betiği dahil).

`--json` betikler için ham yanıtı yazar; CI'da `GOCKER_URL` ve `GOCKER_TOKEN` girişin yerini tutar. Tüm komutlar: `gocker help`.

Makinenin kendisinde (Gocker makine geneline kurulduysa `sudo` ile, Windows'ta yönetici PowerShell'inde):

| | |
|---|---|
| `gocker` | bu terminalde çalıştırır |
| `gocker service install` / `status` / `restart` / `uninstall` | arka planda çalıştırır, makineyle birlikte başlatır |
| `gocker service enable` / `disable` | makineyle birlikte açılsın ya da açılmasın; panelde de Ayarlar, Panel bölümünde |
| `gocker setup-token` | ilk giriş adresini yeniden gösterir |
| `gocker reset-password <e-posta>`, `gocker disable-2fa <e-posta>` | birisi içeri giremediğinde |
| `gocker backup <dosya>`, `gocker restore <dosya>` | panelin kendi verisi, şifreleme anahtarı ve klasör olarak gönderdiğiniz kod |
| `gocker firewall off` | kendi kurallarınız sizi dışarıda bırakırsa bütün portları yeniden açar |
| `gocker wake` | başka bir bilgisayara taşındığı ya da yedeği devraldığı için dinlenen paneli geri getirir |
| `gocker takeover` | yedek panelde: hemen asıl panel olur |

| Değişken | Varsayılan | |
|---|---|---|
| `GOCKER_ADDR` | `127.0.0.1:7878` | panelin dinlediği adres |
| `GOCKER_DATA` | makine geneline kurulduysa `/var/lib/gocker`, FreeBSD'de `/var/db/gocker`, Windows'ta `C:\ProgramData\Gocker`; yoksa ayar klasörünüz | Gocker'ın sakladığı her şey |
| `GOCKER_DB` | veri klasöründe bir dosya | veriler PostgreSQL'de dursun: `postgres://ad:parola@sunucu/veritabanı`. Dosyadakiler sonraki başlatmada oraya taşınır |
| `GOCKER_HTTP`, `GOCKER_HTTPS` | makine geneline kurulduysa `:80`, `:443`; yoksa `127.0.0.1:8080`, `off` | uygulamaların yanıt verdiği yer; kendi alan adınız için ikisi de internete açık olmalı |
| `GOCKER_HTTPS_PORT` | `443` | 443 değilse ziyaretçilerin https için kullandığı port |
| `GOCKER_FRONT` | | ziyaretçileri Gocker'a aktaran web sunucularının adresleri, örneğin `127.0.0.1, 10.0.0.0/8`; ziyaretçinin kim olduğu konusunda yalnızca onlara güvenilir |
| `GOCKER_SECRET` | veri klasöründe bir anahtar dosyası | saklanan sırları koruyan parola; Gocker'ı `service install` kullanmadan başlatanlar için |
| `GOCKER_ALLOW_PRIVATE_GIT` | | `1` yazarsanız Gocker kendi ağınızdaki bir Git sunucusundan kod alabilir |
| `GOCKER_BACKUP_PASSPHRASE` | | şifreli bir yedeği `gocker restore` ile açmak için |

## Bilmeniz iyi olur

- Desteklenmeyen: posta kutusu barındırma (Gocker posta gönderir, almaz).
- Bir uygulama, kendi klasörlerinde veri saklıyorsa tek kopya ve tek makinede çalışır. Birkaç makinede çalışan uygulamanın ziyaretçileri de panelin makinesinden geçer, bu yüzden, devralacak bir yedek panel yoksa o makine açık kalmalıdır. Compose projeleri bir kez çalışır.
- Yedek panelde kişiler, ayarlar ve anahtarlar bulunur, uygulamaların verileri bulunmaz: yalnızca çöken makinede çalışan uygulamalar onun geri gelmesini bekler. Yedeğin durduğu sunucuda root olan biri panelin sırlarını okuyabilir. DNS kaydını kendiniz yönettiğiniz adları yeni makineye siz yönlendirirsiniz.
- Verisi olan bir uygulama başka bir makineye taşınırken durur; panel taşınırken de o bilgisayardaki uygulamalar durur.
- Aynı paneldeki uygulamalar ortak bir özel ağı paylaşır; bir uygulama veritabanına adıyla ulaşabilir. Birbirine ulaşmaması gereken kişilerin uygulamalarını aynı panelde çalıştırmayın.
- Uygulamaları konteynersiz, doğrudan makinede çalıştırabilen kişi orada Gocker kadar yetkilidir. Bir role özellikle izin vermezseniz bunu yalnızca sahipler ve yöneticiler yapabilir.
- Saldırılara karşı koruma Gocker'ın kendi içinde çalışır. Sunucunun hattını dolduracak büyüklükte bir saldırının Cloudflare ya da sağlayıcınız tarafından daha önde durdurulması gerekir. Ziyaretçilerini kendisi alan sunucularda da engellenen adresler, saldırgan yasakları, ülke kuralları ve istek/parola sınırları geçerlidir; ziyaretçi yoğunluğu algılaması ve tarayıcı kontrolleri yalnızca panelin makinesinde çalışır (bkz. [Apps on other servers](docs/guide/security.md#apps-on-other-servers), İngilizce).
- Uygulama yedekleri, uygulamanın depolama klasörlerini içerir. Bir imajın kendi belirlediği başka bir yerde tuttuğu veriler, ancak oraya depolama eklerseniz yedeğe girer.
- İstenen ana dönüş, katalogdaki PostgreSQL 13 ve üstüyle çalışır. Bu geçmiş panelin makinesinde durur, S3 depolamasına gitmez; en son bir dakika kadarı eksik kalabilir.
- Panelin günlük yedeği, klasör ya da zip olarak gönderdiğiniz kodun 200 MB'a kadarını alır ve kodu sığmayan uygulamaların adını yazar. O klasörleri saklayın ya da hepsini alan `gocker backup` komutunu kullanın.
- İç yapısı: [docs/ARCHITECTURE.md](docs/ARCHITECTURE.md). Koddaki ayarlar: [docs/APP-FILE.md](docs/APP-FILE.md) (İngilizce).

## Gocker'ı kaldırmak

1. Uygulamalarınızı panelden silin ya da konteynerlerini kaldırın: `docker rm -f $(docker ps -aq --filter label=dev.gocker.managed=true)`
2. `sudo gocker service uninstall`
3. Programı silin (`/usr/local/bin/gocker`, Windows'ta `C:\Program Files\Gocker`). İçindekilere artık ihtiyacınız yoksa yukarıdaki tabloda yazan veri klasörünü de silin; ayarlarınız, yedekleriniz ve şifreleme anahtarınız oradadır.

## Lisans

Gocker açık kaynaktır, lisansı [Apache License 2.0](LICENSE): ücretsiz kullanabilir, değiştirebilir ve dağıtabilirsiniz, şirketinizde de. Gocker adı buna dahil değildir; kendi ürününüze kendi adını verin. İçindeki kütüphanelerin lisansları geçerliliğini korur, her sürüm bunları `THIRD_PARTY_LICENSES.txt` dosyasında listeler. Güvenlik açığı mı buldunuz? [SECURITY.md](SECURITY.md) dosyasına bakın.

Kodla ya da sözle yardım etmek ister misiniz? Nasıl olacağı [CONTRIBUTING.md](CONTRIBUTING.md) dosyasında yazar; Türkçe de yazabilirsiniz.

## Teşekkür

Maskot, Renée French'in tasarladığı Go gopher'ından esinlenen özgün bir çizimdir ([CC BY 4.0](https://creativecommons.org/licenses/by/4.0/)). Gocker bağımsız bir projedir; Docker, Inc. ya da Go projesiyle bir bağı yoktur.
