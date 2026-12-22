#!/bin/sh
echo --% >/dev/null;: ' | out-null
<#'
# One installer for every system: this file is a valid sh script and a valid PowerShell script.
#
#   Linux, FreeBSD, server:  curl -fsSL https://github.com/boracomet/gocker/releases/latest/download/install.sh | sudo sh
#   your own Mac or PC:      the same without sudo, then it runs only for you
#   Windows PowerShell:      irm https://github.com/boracomet/gocker/releases/latest/download/install.sh | iex
#
# Run it again to update. Options as environment variables: VERSION=v0.1.0, NO_SERVICE=1 (only copy the program),
# GITHUB_TOKEN (while the repository is private), GOCKER_BASE_URL (a mirror).
set -eu

repo=boracomet/gocker
tr=; case "${LC_ALL:-${LANG:-}}" in tr*) tr=1 ;; esac
say() { if [ -n "$tr" ]; then printf '%s\n' "$2"; else printf '%s\n' "$1"; fi; }
fail() { say "gocker: $1" "gocker: $2" >&2; exit 1; }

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

  tmp=$(mktemp -d)
  trap 'rm -rf "$tmp"' EXIT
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
      u=$(tr ',' '\n' < "$tmp/release.json" | awk -v name="$f" '
        /"url": *"[^"]*\/releases\/assets\// { u=$0; sub(/.*"url": *"/, "", u); sub(/".*/, "", u) }
        /"name": *"/ { n=$0; sub(/.*"name": *"/, "", n); sub(/".*/, "", n); if (n == name) { print u; exit } }')
      [ -n "$u" ] || fail "$f is not part of this release" "$f bu sürümde yok"
      curl -fsSL --proto '=https' --retry 3 -K "$tmp/auth" -H 'Accept: application/octet-stream' -o "$tmp/$f" "$u"
    done
  else
    if [ -n "${GOCKER_BASE_URL:-}" ]; then base=${GOCKER_BASE_URL%/}
    elif [ "$version" = latest ]; then base="https://github.com/$repo/releases/latest/download"
    else base="https://github.com/$repo/releases/download/$version"; fi
    for f in "$file" checksums.txt; do get "$base/$f" "$tmp/$f" || fail "download failed: $base/$f" "indirilemedi: $base/$f"; done
  fi

  want=$(awk -v f="$file" '$2 == f || $2 == "*" f { print $1 }' "$tmp/checksums.txt")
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

  if [ "$(id -u)" = 0 ]; then dir=/usr/local/bin; else dir="$HOME/.local/bin"; fi
  mkdir -p "$dir"
  cp "$tmp/$file" "$dir/.gocker.new"
  chmod 755 "$dir/.gocker.new"
  mv -f "$dir/.gocker.new" "$dir/gocker" # replaced in one step, also while the old one runs
  v=$("$dir/gocker" version) || fail "the program does not start on this system" "program bu sistemde açılmıyor"
  say "Installed in $dir: $v" "$dir klasörüne kuruldu: $v"
  case ":$PATH:" in *":$dir:"*) ;; *) say "Add $dir to your PATH to use the gocker command." "gocker komutunu kullanmak için $dir klasörünü PATH'e ekleyin." ;; esac

  [ -z "${NO_SERVICE:-}" ] || return 0
  if [ "$("$dir/gocker" service status 2>/dev/null || true)" = "not installed" ]; then
    "$dir/gocker" service install
  else
    "$dir/gocker" service restart
    say "Updated and restarted." "Güncellendi ve yeniden başlatıldı."
  fi
}
main
exit 0
#>
# PowerShell from here on.
$ErrorActionPreference = 'Stop'
$ProgressPreference = 'SilentlyContinue'
[Net.ServicePointManager]::SecurityProtocol = [Net.ServicePointManager]::SecurityProtocol -bor [Net.SecurityProtocolType]::Tls12
function Install-Gocker {
    $repo = 'boracomet/gocker'
    $tr = (Get-UICulture).TwoLetterISOLanguageName -eq 'tr'
    function Pick($en, $turkish) { if ($tr) { $turkish } else { $en } }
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
        $installed = [bool](Get-Service gocker -ErrorAction SilentlyContinue)
        if ($installed -and $admin) { Stop-Service gocker }
        Copy-Item (Join-Path $tmp $file) $exe -Force
        $p = [Environment]::GetEnvironmentVariable('Path', $scope)
        if (($p -split ';') -notcontains $dir) { [Environment]::SetEnvironmentVariable('Path', "$p;$dir", $scope) }
        $env:Path = "$env:Path;$dir"
        Write-Host (Pick "Installed in ${dir}:" "$dir klasorune kuruldu:") (& $exe version)
        if ($env:NO_SERVICE) { return }
        if ($installed) { Start-Service gocker; Write-Host (Pick 'Updated and restarted.' 'Guncellendi ve yeniden baslatildi.'); return }
        & $exe service install
        if ($LASTEXITCODE) { throw (Pick 'Gocker was copied but the service did not start.' 'Gocker kopyalandi ama servis baslamadi.') }
    } finally {
        Remove-Item $tmp -Recurse -Force
    }
}
Install-Gocker
