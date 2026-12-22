# Installs Gocker on Windows as a service. Run in PowerShell as administrator:
#
#   irm https://github.com/boracomet/gocker/releases/latest/download/install.ps1 | iex
#
# While the repository is private, first: $env:GITHUB_TOKEN = '<token that can read it>'
# Options: $env:VERSION = 'v0.1.0'
$ErrorActionPreference = 'Stop'
$ProgressPreference = 'SilentlyContinue'
[Net.ServicePointManager]::SecurityProtocol = [Net.ServicePointManager]::SecurityProtocol -bor [Net.SecurityProtocolType]::Tls12

$repo = 'boracomet/gocker'
$admin = ([Security.Principal.WindowsPrincipal][Security.Principal.WindowsIdentity]::GetCurrent()).IsInRole([Security.Principal.WindowsBuiltInRole]::Administrator)
if (-not $admin) { throw 'Please open PowerShell with "Run as administrator" and try again.' }

$arch = if ($env:PROCESSOR_ARCHITECTURE -eq 'ARM64' -or $env:PROCESSOR_ARCHITEW6432 -eq 'ARM64') { 'arm64' } else { 'amd64' }
$file = "gocker-windows-$arch.exe"
$version = if ($env:VERSION) { $env:VERSION } else { 'latest' }
$tmp = Join-Path ([IO.Path]::GetTempPath()) ([IO.Path]::GetRandomFileName())
New-Item -ItemType Directory $tmp | Out-Null
try {
    if ($env:GITHUB_TOKEN) {
        $h = @{ Authorization = "Bearer $env:GITHUB_TOKEN" }
        $path = if ($version -eq 'latest') { 'latest' } else { "tags/$version" }
        $release = Invoke-RestMethod "https://api.github.com/repos/$repo/releases/$path" -Headers $h
        foreach ($f in $file, 'checksums.txt') {
            $asset = $release.assets | Where-Object name -eq $f
            if (-not $asset) { throw "$f is not part of this release" }
            Invoke-WebRequest $asset.url -Headers ($h + @{ Accept = 'application/octet-stream' }) -OutFile (Join-Path $tmp $f) -UseBasicParsing
        }
    } else {
        $base = if ($version -eq 'latest') { "https://github.com/$repo/releases/latest/download" } else { "https://github.com/$repo/releases/download/$version" }
        foreach ($f in $file, 'checksums.txt') { Invoke-WebRequest "$base/$f" -OutFile (Join-Path $tmp $f) -UseBasicParsing }
    }
    $line = Get-Content (Join-Path $tmp 'checksums.txt') | Where-Object { ($_ -split '\s+')[1] -eq $file }
    $want = if ($line) { ($line -split '\s+')[0] } else { '' }
    $have = (Get-FileHash (Join-Path $tmp $file) -Algorithm SHA256).Hash
    if (-not $want -or $want -ne $have) { throw 'The download is damaged (checksum does not match). Nothing was installed.' }

    $dir = Join-Path $env:ProgramFiles 'Gocker'
    New-Item -ItemType Directory $dir -Force | Out-Null
    $exe = Join-Path $dir 'gocker.exe'
    $installed = [bool](Get-Service gocker -ErrorAction SilentlyContinue)
    if ($installed) { Stop-Service gocker -ErrorAction SilentlyContinue }
    Copy-Item (Join-Path $tmp $file) $exe -Force
    $p = [Environment]::GetEnvironmentVariable('Path', 'Machine')
    if (($p -split ';') -notcontains $dir) { [Environment]::SetEnvironmentVariable('Path', "$p;$dir", 'Machine') }
    if ($installed) { Start-Service gocker; Write-Host 'Updated and restarted.' } else { & $exe service install }
    if ($LASTEXITCODE) { throw 'Gocker was copied but the service did not start.' }
} finally {
    Remove-Item $tmp -Recurse -Force
}
