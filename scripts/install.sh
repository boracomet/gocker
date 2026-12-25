#!/bin/sh
echo --% >/dev/null;: ' | out-null
<#'
# One installer for every system: this file is a valid sh script and a valid PowerShell script.
#
#   Linux, FreeBSD, server:  curl -fsSL https://github.com/boracomet/gocker/releases/latest/download/install.sh | sudo sh
#   without curl:            wget -qO- <address> | sudo sh   or, on FreeBSD:   fetch -qo - <address> | sh
#   your own Mac or PC:      the same without sudo, then it runs only for you
#   Windows PowerShell:      irm https://github.com/boracomet/gocker/releases/latest/download/install.sh | iex
#   Windows Git Bash:        the first line with "| sh", there is no sudo
#
# Run it again to update; an update that does not work is undone. Options are environment variables, and sudo only
# passes on what stands behind it:
#
#   curl ... | sudo VERSION=v0.1.0 sh                    another version; also NO_SERVICE=1 (only copy the program),
#                                                        GOCKER_BASE_URL (a mirror), GOCKER_ADDR and the like
#   curl ... | AUTOSTART=yes sh                          whether Gocker starts with the machine: yes or no. Without it
#                                                        servers get yes, and on your own Mac or PC the panel asks you
#   sudo --preserve-env=GITHUB_TOKEN sh install.sh       while the repository is private
set -eu

repo=boracomet/gocker
tr=; case "${GOCKER_LANG:-}" in tr*) tr=1 ;; esac # English, or Turkish with GOCKER_LANG=tr
say() { if [ -n "$tr" ]; then printf '%s\n' "$2"; else printf '%s\n' "$1"; fi; }
fail() { say "gocker: $1" "gocker: $2" >&2; exit 1; }

quiet() { "$dir/gocker" "$@" >/dev/null 2>&1; }

# up starts the service and waits until the panel answers. Starting again is harmless, and it helps when the
# service manager would pause for minutes after a first failure.
up() {
  n=0
  while [ "$n" -lt 30 ]; do
    [ $((n % 10)) -ne 0 ] || quiet service start || true
    sleep 1
    ! quiet healthcheck || return 0
    n=$((n + 1))
  done
  return 1
}

# down also waits, because some service managers return before the program has ended.
down() {
  quiet service stop || true
  n=0
  while [ "$n" -lt 15 ] && quiet healthcheck; do sleep 1; n=$((n + 1)); done
}

# update replaces the program behind a service. When the panel answered before and does not afterwards, the old
# program comes back, together with its data: it cannot read a database that a newer version has changed.
update() {
  answered=; ! quiet healthcheck || answered=1
  old="$dir/.gocker.old"
  [ ! -e "$dir/gocker" ] || cp -p "$dir/gocker" "$old"
  trap : INT TERM HUP # stopping halfway would leave every site offline
  down
  copy="$tmp/before-update.tar.gz"
  quiet backup "$copy" || true
  mv -f "$new" "$dir/gocker"
  if up; then say "Updated and restarted: $v" "Güncellendi ve yeniden başlatıldı: $v"; return; fi
  [ -n "$answered" ] || fail "the new version is installed, but the panel does not answer. If you gave it an address of your own, run this again with the same GOCKER_ADDR; otherwise see: $dir/gocker service status" "yeni sürüm kuruldu ama panel yanıt vermiyor. Panele kendiniz bir adres verdiyseniz bunu aynı GOCKER_ADDR ile yeniden çalıştırın; vermediyseniz bakınız: $dir/gocker service status"
  mv -f "$old" "$dir/gocker"
  down
  [ ! -e "$copy" ] || quiet restore "$copy" || true
  ! up || fail "the new version did not start here, so the update was undone. The version from before runs again" "yeni sürüm burada açılmadı, bu yüzden güncelleme geri alındı. Önceki sürüm yeniden çalışıyor"
  [ ! -e "$copy" ] || { keep=1; say "A copy of your data from before the update: $copy" "Verilerinizin güncellemeden önceki kopyası: $copy" >&2; }
  fail "the new version did not start here. The version from before is back in $dir, but it does not answer either; see: $dir/gocker service status" "yeni sürüm burada açılmadı. Önceki sürüm yeniden $dir klasöründe ama o da yanıt vermiyor; bakınız: $dir/gocker service status"
}

# other_kind refuses to put a second, empty Gocker beside the first: one for the whole computer next to one for a
# single person. Both would want the same port.
other_kind() {
  if [ "$(id -u)" != 0 ]; then
    for f in /etc/systemd/system/gocker.service /etc/init.d/gocker /usr/local/etc/rc.d/gocker /Library/LaunchDaemons/gocker.plist; do
      [ ! -e "$f" ] || fail "Gocker is installed here for the whole computer. To update it, run the same command with sudo. Nothing was changed" "Gocker burada bilgisayarın tamamı için kurulu. Güncellemek için aynı komutu sudo ile çalıştırın. Hiçbir şey değiştirilmedi"
    done
    return 0
  fi
  case "${SUDO_USER:-root}" in root | *[!A-Za-z0-9._-]* | -*) return 0 ;; esac
  home=$(eval "printf '%s' ~$SUDO_USER") # the folder of whoever typed sudo; only letters, digits and . _ - get here
  for f in "$home/.config/systemd/user/gocker.service" "$home/Library/LaunchAgents/gocker.plist"; do
    [ ! -e "$f" ] || fail "Gocker is installed here only for you. To update it, run the same command without sudo. Nothing was changed" "Gocker burada yalnızca sizin için kurulu. Güncellemek için aynı komutu sudo olmadan çalıştırın. Hiçbir şey değiştirilmedi"
  done
}

# Everything is in one function, so a download that stops halfway runs nothing.
main() {
  windows=
  case "$(uname -s)" in
    Linux) os=linux ;; Darwin) os=darwin ;; FreeBSD) os=freebsd ;;
    MINGW*|MSYS*|CYGWIN*) os=windows; windows=1 ;;
    *) fail "this system is not supported: $(uname -s)" "bu sistem desteklenmiyor: $(uname -s)" ;;
  esac
  case "$(uname -m)" in
    x86_64|amd64) arch=amd64 ;; aarch64|arm64) arch=arm64 ;;
    *) fail "this processor is not supported: $(uname -m)" "bu işlemci desteklenmiyor: $(uname -m)" ;;
  esac
  # A shell translated by Rosetta says x86_64 on an Apple chip.
  if [ "$os" = darwin ] && [ "$(sysctl -n sysctl.proc_translated 2>/dev/null || true)" = 1 ]; then arch=arm64; fi

  proto='=https'
  case "${GOCKER_BASE_URL:-https:}" in
    https:*) ;;
    http://127.0.0.1:*|http://localhost:*) proto='=http' ;;
    *) fail "GOCKER_BASE_URL must start with https://" "GOCKER_BASE_URL https:// ile başlamalı" ;;
  esac
  # get <address> <file>
  if command -v curl >/dev/null 2>&1; then get() { curl -fsSL --proto "$proto" --retry 3 -o "$2" "$1"; }
  elif [ -n "${GITHUB_TOKEN:-}" ]; then fail "please install curl first" "önce curl kurun"
  elif command -v fetch >/dev/null 2>&1; then get() { fetch -qo "$2" "$1"; }
  elif command -v wget >/dev/null 2>&1; then get() { wget -qO "$2" "$1"; }
  else fail "please install curl first" "önce curl kurun"; fi

  tmp=$(mktemp -d); keep=; new=; old=
  trap '[ -n "$keep" ] || rm -rf "$tmp"; [ -z "$new" ] || rm -f "$new"; [ -z "$old" ] || rm -f "$old"' EXIT
  trap 'exit 1' INT TERM
  file="gocker-$os-$arch"
  [ -z "$windows" ] || file=install.sh
  version=${VERSION:-latest}

  if [ -n "${GITHUB_TOKEN:-}" ] && [ -z "${GOCKER_BASE_URL:-}" ]; then
    # The token goes through a file, so it does not show up in the list of running programs.
    ( umask 077; printf 'header = "Authorization: Bearer %s"\n' "$GITHUB_TOKEN" > "$tmp/auth" )
    api="https://api.github.com/repos/$repo/releases"
    if [ "$version" = latest ]; then api="$api/latest"; else api="$api/tags/$version"; fi
    curl -fsSL --proto '=https' -K "$tmp/auth" -o "$tmp/release.json" "$api" || fail "cannot read the release; does the token have access to $repo?" "sürüm okunamadı; anahtarın $repo deposuna erişimi var mı?"
    for f in "$file" checksums.txt; do
      # In the answer the address of a file stands before its name. No awk: some small systems have none.
      tr ',' '\n' < "$tmp/release.json" > "$tmp/release.txt"
      u=; address=
      while read -r line; do
        case "$line" in
          *'"url":'*/releases/assets/*) address=${line#*\"url\":}; address=${address#*\"}; address=${address%%\"*} ;;
          *"\"name\": \"$f\""* | *"\"name\":\"$f\""*) u=$address; break ;;
        esac
      done < "$tmp/release.txt"
      [ -n "$u" ] || fail "$f is not part of this release" "$f bu sürümde yok"
      curl -fsSL --proto '=https' --retry 3 -K "$tmp/auth" -H 'Accept: application/octet-stream' -o "$tmp/$f" "$u"
    done
  else
    if [ -n "${GOCKER_BASE_URL:-}" ]; then base=${GOCKER_BASE_URL%/}
    elif [ "$version" = latest ]; then base="https://github.com/$repo/releases/latest/download"
    else base="https://github.com/$repo/releases/download/$version"; fi
    for f in "$file" checksums.txt; do
      get "$base/$f" "$tmp/$f" && continue
      [ -n "${GOCKER_BASE_URL:-}" ] || say "While the repository is private this needs a GITHUB_TOKEN, and sudo only passes it on like this: sudo --preserve-env=GITHUB_TOKEN sh install.sh" "Depo özelken GITHUB_TOKEN gerekir; sudo onu yalnızca şöyle iletir: sudo --preserve-env=GITHUB_TOKEN sh install.sh" >&2
      fail "download failed: $base/$f" "indirilemedi: $base/$f"
    done
  fi

  want=; while read -r sum name; do case "$name" in "$file" | "*$file") want=$sum ;; esac; done < "$tmp/checksums.txt"
  if command -v sha256sum >/dev/null 2>&1; then have=$(sha256sum "$tmp/$file" | cut -d' ' -f1)
  elif command -v shasum >/dev/null 2>&1; then have=$(shasum -a 256 "$tmp/$file" | cut -d' ' -f1)
  else have=$(sha256 -q "$tmp/$file"); fi
  if [ -z "$want" ] || [ "$want" != "$have" ]; then fail "the download is damaged (checksum does not match), nothing was installed" "indirilen dosya bozuk (sağlama toplamı tutmuyor), hiçbir şey kurulmadı"; fi

  if [ -n "$windows" ]; then
    # Git Bash and friends: the PowerShell half of this file does the work.
    cp "$tmp/install.sh" "$tmp/install.ps1"
    powershell.exe -NoProfile -ExecutionPolicy Bypass -File "$(cygpath -w "$tmp/install.ps1")"
    return
  fi

  # The service's own file says whether there is one. "gocker service status" cannot: some service managers give
  # the same answer for a broken service and for none.
  if [ "$(id -u)" = 0 ]; then
    dir=/usr/local/bin
    set -- /etc/systemd/system/gocker.service /etc/init.d/gocker /usr/local/etc/rc.d/gocker /Library/LaunchDaemons/gocker.plist
  else
    dir="$HOME/.local/bin"
    set -- "$HOME/.config/systemd/user/gocker.service" "$HOME/Library/LaunchAgents/gocker.plist"
  fi
  service=; for f in "$@"; do [ ! -e "$f" ] || service=1; done
  [ -n "$service" ] || [ -n "${NO_SERVICE:-}" ] || other_kind

  mkdir -p "$dir"
  new="$dir/.gocker.new"
  cp "$tmp/$file" "$new"
  chmod 755 "$new"
  v=$("$new" version) || fail "the program does not start on this system, nothing was changed" "program bu sistemde açılmıyor, hiçbir şey değiştirilmedi"
  if [ -n "$service" ] && [ -z "${NO_SERVICE:-}" ]; then update; return; fi

  mv -f "$new" "$dir/gocker" # replaced in one step, also while the old one runs
  say "Installed in $dir: $v" "$dir klasörüne kuruldu: $v"
  # sudo often searches fewer folders than the person's own terminal.
  case ":$PATH:" in *":$dir:"*) ;; *) say "The gocker command is not found by its name here. Type the full path: ${SUDO_USER:+sudo }$dir/gocker" "gocker komutu burada adıyla bulunmuyor. Tam yolunu yazın: ${SUDO_USER:+sudo }$dir/gocker" ;; esac

  [ -z "${NO_SERVICE:-}" ] || return 0
  if [ "$(id -u)" != 0 ] && [ "$os" != darwin ] && ! systemctl --user show-environment >/dev/null 2>&1; then
    say "This system has no background services for a single user. Start Gocker yourself with $dir/gocker, or install it for the whole machine with sudo." "Bu sistemde tek bir kullanıcı için arka plan servisi yok. Gocker'ı $dir/gocker ile kendiniz başlatın ya da sudo ile tüm makineye kurun."
    return
  fi
  start=yes; [ "$os" != darwin ] || [ "$(id -u)" = 0 ] || start=no # somebody's own computer
  AUTOSTART="${AUTOSTART:-$start}" "$dir/gocker" service install || fail "Gocker is in $dir, but it does not run in the background yet; the line above says why. To run it in this terminal: $dir/gocker" "Gocker $dir klasöründe ama henüz arka planda çalışmıyor; nedeni üstteki satırda. Bu terminalde çalıştırmak için: $dir/gocker"
}
[ $# -eq 0 ] || fail "this script has no options, nothing was installed. Its settings are environment variables; its first lines explain them" "bu betiğin seçeneği yok, hiçbir şey kurulmadı. Ayarları ortam değişkenleridir; ilk satırlarında açıklanır"
main
exit 0
#>
# PowerShell from here on.
$ErrorActionPreference = 'Stop'
$ProgressPreference = 'SilentlyContinue'
[Net.ServicePointManager]::SecurityProtocol = [Net.ServicePointManager]::SecurityProtocol -bor [Net.SecurityProtocolType]::Tls12
function Install-Gocker {
    $repo = 'boracomet/gocker'
    $tr = "$env:GOCKER_LANG" -like 'tr*'
    function Pick($en, $turkish) { if ($tr) { $turkish } else { $en } }
    function Quiet { $ErrorActionPreference = 'SilentlyContinue'; $global:LASTEXITCODE = 1; & $exe @args 2>$null | Out-Null; $LASTEXITCODE -eq 0 }
    # A virus scanner may hold a program for a moment that has just ended or arrived. Windows does not move it then.
    function Move-Patiently($from, $to) { foreach ($i in 1..40) { try { Move-Item $from $to -ErrorAction Stop; return } catch { if ($i -eq 40 -or -not (Test-Path $from)) { throw } }; Start-Sleep -Milliseconds 250 } }
    function Wait-Panel { foreach ($i in 1..30) { if (Quiet healthcheck) { return $true }; Start-Sleep 1 }; $false }
    if ($env:OS -ne 'Windows_NT') { throw 'On this system run the script with sh.' }
    $admin = ([Security.Principal.WindowsPrincipal][Security.Principal.WindowsIdentity]::GetCurrent()).IsInRole([Security.Principal.WindowsBuiltInRole]::Administrator)
    if (-not $admin -and -not $env:NO_SERVICE) { throw (Pick 'Please open PowerShell with "Run as administrator" and try again.' 'PowerShell''i "Yonetici olarak calistir" ile acip yeniden deneyin.') }

    $arch = if ($env:PROCESSOR_ARCHITECTURE -eq 'ARM64' -or $env:PROCESSOR_ARCHITEW6432 -eq 'ARM64') { 'arm64' } else { 'amd64' }
    $file = "gocker-windows-$arch.exe"
    $version = if ($env:VERSION) { $env:VERSION } else { 'latest' }
    $base = if ($env:GOCKER_BASE_URL) { $env:GOCKER_BASE_URL.TrimEnd('/') } elseif ($version -eq 'latest') { "https://github.com/$repo/releases/latest/download" } else { "https://github.com/$repo/releases/download/$version" }
    if ($base -notmatch '^(https://|http://(127\.0\.0\.1|localhost):)') { throw 'GOCKER_BASE_URL must start with https://' }
    $tmp = Join-Path ([IO.Path]::GetTempPath()) ([IO.Path]::GetRandomFileName())
    New-Item -ItemType Directory $tmp | Out-Null
    $keep = $false
    try {
        if ($env:GITHUB_TOKEN -and -not $env:GOCKER_BASE_URL) {
            $h = @{ Authorization = "Bearer $env:GITHUB_TOKEN" }
            $path = if ($version -eq 'latest') { 'latest' } else { "tags/$version" }
            $release = Invoke-RestMethod "https://api.github.com/repos/$repo/releases/$path" -Headers $h
            foreach ($f in $file, 'checksums.txt') {
                $asset = $release.assets | Where-Object { $_.name -eq $f }
                if (-not $asset) { throw "$f is not part of this release" }
                Invoke-WebRequest $asset.url -Headers ($h + @{ Accept = 'application/octet-stream' }) -OutFile (Join-Path $tmp $f) -UseBasicParsing
            }
        } else {
            foreach ($f in $file, 'checksums.txt') { Invoke-WebRequest "$base/$f" -OutFile (Join-Path $tmp $f) -UseBasicParsing }
        }
        $want = ''
        foreach ($line in Get-Content (Join-Path $tmp 'checksums.txt')) { $p = $line -split '\s+\*?'; if ($p[1] -eq $file) { $want = $p[0] } }
        $have = (Get-FileHash (Join-Path $tmp $file) -Algorithm SHA256).Hash
        if (-not $want -or $want -ne $have) { throw (Pick 'The download is damaged (checksum does not match). Nothing was installed.' 'Indirilen dosya bozuk. Hicbir sey kurulmadi.') }

        $dir = if ($admin) { Join-Path $env:ProgramFiles 'Gocker' } else { Join-Path $env:LOCALAPPDATA 'Gocker' }
        $scope = if ($admin) { 'Machine' } else { 'User' }
        New-Item -ItemType Directory $dir -Force | Out-Null
        $exe = Join-Path $dir 'gocker.exe'
        $new = Join-Path $dir 'gocker.new.exe'
        $old = Join-Path $dir "gocker.old-$(Get-Random).exe"
        Get-ChildItem $dir -Filter 'gocker.old-*.exe' | Remove-Item -Force -ErrorAction SilentlyContinue
        Copy-Item (Join-Path $tmp $file) $new -Force
        $v = try { & $new version } catch { }
        if (-not $v -or $LASTEXITCODE) { Remove-Item $new -Force; throw (Pick 'The program does not start on this system. Nothing was changed.' 'Program bu sistemde acilmiyor. Hicbir sey degistirilmedi.') }

        # Windows does not overwrite a program that runs somewhere, but it renames it. So nothing is copied while the
        # service is stopped, and going back is only another rename. The old program also needs its data back: it
        # cannot read a database that a newer version has changed.
        $service = $admin -and -not $env:NO_SERVICE -and (Get-Service gocker -ErrorAction SilentlyContinue)
        $answered = $service -and (Quiet healthcheck)
        $copy = Join-Path $tmp 'before-update.tar.gz'
        try {
            if ($service) { Stop-Service gocker; Quiet backup $copy | Out-Null }
            if (Test-Path $exe) { Move-Patiently $exe $old }
            Move-Patiently $new $exe
            if ($service) { Start-Service gocker }
            if ($answered -and -not (Wait-Panel)) { throw 'no answer' }
        } catch {
            $undo = Test-Path $old
            if ($undo) {
                if (Test-Path $exe) { Move-Patiently $exe $new }
                Move-Patiently $old $exe
            }
            if ($service) {
                Stop-Service gocker -ErrorAction SilentlyContinue
                if ($undo -and (Test-Path $copy)) { Quiet restore $copy | Out-Null }
                Start-Service gocker -ErrorAction SilentlyContinue
            }
            Remove-Item $new -Force -ErrorAction SilentlyContinue
            if (-not $undo) { throw }
            if ($answered -and -not (Wait-Panel)) {
                $keep = Test-Path $copy
                throw (Pick "$v did not start here. The version from before is back, but it does not answer either. A copy of your data: $copy" "$v burada acilmadi. Onceki surum geri geldi ama o da yanit vermiyor. Verilerinizin kopyasi: $copy")
            }
            throw (Pick "$v did not start here, so the update was undone. The version from before is back." "$v burada acilmadi, bu yuzden guncelleme geri alindi. Onceki surum yerinde.")
        }
        Remove-Item $old -Force -ErrorAction SilentlyContinue # still in use: the next update removes it

        # Read and written as it is: .NET would replace every %NAME% in the PATH by its value of today.
        $root, $path = if ($admin) { [Microsoft.Win32.Registry]::LocalMachine, 'SYSTEM\CurrentControlSet\Control\Session Manager\Environment' } else { [Microsoft.Win32.Registry]::CurrentUser, 'Environment' }
        $key = $root.OpenSubKey($path, $true)
        $p = $key.GetValue('Path', '', 'DoNotExpandEnvironmentNames')
        if (($p -split ';') -notcontains $dir) {
            $key.SetValue('Path', "$p;$dir".TrimStart(';'), 'ExpandString')
            # Removing a variable that does not exist tells the open programs that the PATH is new.
            [Environment]::SetEnvironmentVariable('GOCKER_INSTALL', [NullString]::Value, $scope)
        }
        $key.Close()
        $env:Path = "$env:Path;$dir"

        if ($service) {
            if (-not $answered -and -not (Wait-Panel)) { throw (Pick "$v is installed, but the panel does not answer. If you gave it an address of your own, set the same GOCKER_ADDR and run this again; otherwise see: gocker service status" "$v kuruldu ama panel yanit vermiyor. Panele kendiniz bir adres verdiyseniz ayni GOCKER_ADDR ile yeniden calistirin; vermediyseniz bakiniz: gocker service status") }
            Write-Host (Pick 'Updated and restarted:' 'Guncellendi ve yeniden baslatildi:') $v
            return
        }
        Write-Host (Pick "Installed in ${dir}:" "$dir klasorune kuruldu:") $v
        if ($env:NO_SERVICE) { return }
        $asked = $env:AUTOSTART
        if (-not $asked) { $env:AUTOSTART = if ((Get-CimInstance Win32_OperatingSystem).ProductType -eq 1) { 'no' } else { 'yes' } } # 1 is no server
        & $exe service install
        $env:AUTOSTART = $asked
        if ($LASTEXITCODE) { throw (Pick 'Gocker was copied but the service did not start.' 'Gocker kopyalandi ama servis baslamadi.') }
    } finally {
        if (-not $keep) { Remove-Item $tmp -Recurse -Force }
    }
}
Install-Gocker
