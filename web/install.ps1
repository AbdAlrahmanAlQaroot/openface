# OpenFace one-line Windows PowerShell installer (Multi-Forge Failover + Mandatory Ed25519 & SHA-256 Verified):
#   irm https://openface.co/install.ps1 | iex
# Optional environment variables:
#   $env:OPENFACE_VERSION       = "v0.5.0"                   # Pin a specific release tag (default: latest)
#   $env:OPENFACE_RELEASE_URL   = "https://mirror.example/releases" # Explicit mirror override (tried first)
#   $env:OPENFACE_GITHUB_REPO   = "openface-ai/openface"     # Override GitHub repo slug
#   $env:OPENFACE_CODEBERG_REPO = "openface-ai/openface"     # Override Codeberg repo slug
#   $env:OPENFACE_INSTALL_ALL   = "1"                        # Install openface, openface-seeder, and openface-api
#   $env:OPENFACE_BINS          = "openface openface-seeder"
#   $env:OPENFACE_INSTALL_DIR   = "$env:LOCALAPPDATA\OpenFace\bin"

$ErrorActionPreference = "Stop"
$ProgressPreference = "SilentlyContinue"

# Pinned official OpenFace Ed25519 release signing public key (matches pkg/updater/updater.go).
$PinnedPubKey = if ($env:OPENFACE_RELEASE_SIGNING_KEY) {
    $env:OPENFACE_RELEASE_SIGNING_KEY.Trim()
} else {
    "73f6fd275077ee1cf20340422cc6493d6ab2ffa04a0e1bf6d6c880a91f6cc53a"
}
if ($PinnedPubKey -notmatch '^[0-9a-fA-F]{64}$') {
    throw "Invalid OPENFACE_RELEASE_SIGNING_KEY (expected 64-char hex Ed25519 public key)"
}

$AllowInsecureHttp = ($env:OPENFACE_ALLOW_INSECURE_HTTP -eq "1" -or $env:OPENFACE_ALLOW_INSECURE_HTTP -eq "true")

# Enable TLS 1.2 without forcing Tls13 (which throws on Windows PowerShell 5.1 / .NET 4.7)
try {
    [Net.ServicePointManager]::SecurityProtocol = [Net.ServicePointManager]::SecurityProtocol -bor [Net.SecurityProtocolType]::Tls12
} catch {
    # Older hosts that already default to TLS 1.2+ via OS Schannel
}

function Test-OpenFaceAllowedUri {
    param(
        [Parameter(Mandatory = $true)][System.Uri]$Uri,
        [bool]$AllowLocalHttp = $false
    )
    if ($Uri.AbsoluteUri.Contains("..")) {
        throw "Refusing URL with path traversal: $($Uri.AbsoluteUri)"
    }
    if ($Uri.Scheme -eq "https") {
        return
    }
    if ($Uri.Scheme -eq "http" -and $AllowLocalHttp) {
        $hostLower = $Uri.DnsSafeHost.Trim('[', ']').ToLowerInvariant()
        if ($hostLower -eq "127.0.0.1" -or $hostLower -eq "localhost" -or $hostLower -eq "::1" -or $AllowInsecureHttp) {
            return
        }
    }
    throw "Refusing non-HTTPS URL: $($Uri.AbsoluteUri)"
}

function Resolve-OpenFaceHttpsRedirect {
    param(
        [Parameter(Mandatory = $true)][string]$Uri,
        [int]$MaxHops = 10,
        [bool]$AllowLocalHttp = $false
    )
    $current = [System.Uri]$Uri
    Test-OpenFaceAllowedUri -Uri $current -AllowLocalHttp $AllowLocalHttp
    $wasHttps = ($current.Scheme -eq "https")
    for ($hop = 0; $hop -lt $MaxHops; $hop++) {
        $req = [System.Net.HttpWebRequest]::Create($current)
        $req.Method = "HEAD"
        $req.Timeout = 15000
        $req.ReadWriteTimeout = 15000
        $req.AllowAutoRedirect = $false
        $req.UserAgent = "openface-installer"
        $resp = $null
        try {
            $resp = $req.GetResponse()
            $code = [int]$resp.StatusCode
            if ($code -in 301, 302, 303, 307, 308) {
                $loc = $resp.Headers["Location"]
                if (-not $loc) {
                    throw "Redirect HTTP $code missing Location header from $($current.AbsoluteUri)"
                }
                $next = New-Object System.Uri($current, $loc)
                if ($wasHttps -and $next.Scheme -ne "https") {
                    throw "Blocked non-HTTPS redirect downgrade to $($next.AbsoluteUri)"
                }
                Test-OpenFaceAllowedUri -Uri $next -AllowLocalHttp $AllowLocalHttp
                if ($next.Scheme -eq "https") { $wasHttps = $true }
                $current = $next
                continue
            }
            return $current.AbsoluteUri
        } catch [System.Net.WebException] {
            $resp = $_.Exception.Response
            if ($resp) {
                $code = [int]$resp.StatusCode
                if ($code -in 301, 302, 303, 307, 308) {
                    $loc = $resp.Headers["Location"]
                    if (-not $loc) {
                        throw "Redirect HTTP $code missing Location header from $($current.AbsoluteUri)"
                    }
                    $next = New-Object System.Uri($current, $loc)
                    if ($wasHttps -and $next.Scheme -ne "https") {
                        throw "Blocked non-HTTPS redirect downgrade to $($next.AbsoluteUri)"
                    }
                    Test-OpenFaceAllowedUri -Uri $next -AllowLocalHttp $AllowLocalHttp
                    if ($next.Scheme -eq "https") { $wasHttps = $true }
                    $current = $next
                    continue
                }
            }
            throw
        } finally {
            if ($resp) { $resp.Close() }
        }
    }
    throw "Too many HTTPS redirects for $Uri"
}

function Invoke-OpenFaceHttpsString {
    param(
        [Parameter(Mandatory = $true)][string]$Uri,
        [int]$MaxHops = 10,
        [bool]$AllowLocalHttp = $false
    )
    $current = [System.Uri]$Uri
    Test-OpenFaceAllowedUri -Uri $current -AllowLocalHttp $AllowLocalHttp
    $wasHttps = ($current.Scheme -eq "https")
    for ($hop = 0; $hop -lt $MaxHops; $hop++) {
        $req = [System.Net.HttpWebRequest]::Create($current)
        $req.Method = "GET"
        $req.Timeout = 15000
        $req.ReadWriteTimeout = 15000
        $req.AllowAutoRedirect = $false
        $req.UserAgent = "openface-installer"
        $req.Accept = "application/json"
        $resp = $null
        try {
            $resp = $req.GetResponse()
            $code = [int]$resp.StatusCode
            if ($code -in 301, 302, 303, 307, 308) {
                $loc = $resp.Headers["Location"]
                if (-not $loc) {
                    throw "Redirect HTTP $code missing Location header from $($current.AbsoluteUri)"
                }
                $next = New-Object System.Uri($current, $loc)
                if ($wasHttps -and $next.Scheme -ne "https") {
                    throw "Blocked non-HTTPS redirect downgrade to $($next.AbsoluteUri)"
                }
                Test-OpenFaceAllowedUri -Uri $next -AllowLocalHttp $AllowLocalHttp
                if ($next.Scheme -eq "https") { $wasHttps = $true }
                $current = $next
                continue
            }
            $reader = New-Object System.IO.StreamReader($resp.GetResponseStream(), [System.Text.Encoding]::UTF8)
            try {
                return $reader.ReadToEnd()
            } finally {
                $reader.Dispose()
            }
        } catch [System.Net.WebException] {
            $resp = $_.Exception.Response
            if ($resp) {
                $code = [int]$resp.StatusCode
                if ($code -in 301, 302, 303, 307, 308) {
                    $loc = $resp.Headers["Location"]
                    if (-not $loc) {
                        throw "Redirect HTTP $code missing Location header from $($current.AbsoluteUri)"
                    }
                    $next = New-Object System.Uri($current, $loc)
                    if ($wasHttps -and $next.Scheme -ne "https") {
                        throw "Blocked non-HTTPS redirect downgrade to $($next.AbsoluteUri)"
                    }
                    Test-OpenFaceAllowedUri -Uri $next -AllowLocalHttp $AllowLocalHttp
                    if ($next.Scheme -eq "https") { $wasHttps = $true }
                    $current = $next
                    continue
                }
            }
            throw
        } finally {
            if ($resp) { $resp.Close() }
        }
    }
    throw "Too many HTTPS redirects while reading $Uri"
}

function Invoke-OpenFaceHttpsDownload {
    param(
        [Parameter(Mandatory = $true)][string]$Uri,
        [Parameter(Mandatory = $true)][string]$OutFile,
        [int]$MaxHops = 10,
        [bool]$AllowLocalHttp = $false
    )
    $current = [System.Uri]$Uri
    Test-OpenFaceAllowedUri -Uri $current -AllowLocalHttp $AllowLocalHttp
    $wasHttps = ($current.Scheme -eq "https")
    for ($hop = 0; $hop -lt $MaxHops; $hop++) {
        $req = [System.Net.HttpWebRequest]::Create($current)
        $req.Method = "GET"
        $req.Timeout = 30000
        $req.ReadWriteTimeout = 120000
        $req.AllowAutoRedirect = $false
        $req.UserAgent = "openface-installer"
        $resp = $null
        try {
            $resp = $req.GetResponse()
            $code = [int]$resp.StatusCode
            if ($code -in 301, 302, 303, 307, 308) {
                $loc = $resp.Headers["Location"]
                if (-not $loc) {
                    throw "Redirect HTTP $code missing Location header from $($current.AbsoluteUri)"
                }
                $next = New-Object System.Uri($current, $loc)
                if ($wasHttps -and $next.Scheme -ne "https") {
                    throw "Blocked non-HTTPS redirect downgrade to $($next.AbsoluteUri)"
                }
                Test-OpenFaceAllowedUri -Uri $next -AllowLocalHttp $AllowLocalHttp
                if ($next.Scheme -eq "https") { $wasHttps = $true }
                $current = $next
                continue
            }
            $inStream = $resp.GetResponseStream()
            $outStream = [System.IO.File]::Create($OutFile)
            try {
                $inStream.CopyTo($outStream)
            } finally {
                if ($outStream) { $outStream.Dispose() }
                if ($inStream) { $inStream.Dispose() }
            }
            return
        } catch [System.Net.WebException] {
            $resp = $_.Exception.Response
            if ($resp) {
                $code = [int]$resp.StatusCode
                if ($code -in 301, 302, 303, 307, 308) {
                    $loc = $resp.Headers["Location"]
                    if (-not $loc) {
                        throw "Redirect HTTP $code missing Location header from $($current.AbsoluteUri)"
                    }
                    $next = New-Object System.Uri($current, $loc)
                    if ($wasHttps -and $next.Scheme -ne "https") {
                        throw "Blocked non-HTTPS redirect downgrade to $($next.AbsoluteUri)"
                    }
                    Test-OpenFaceAllowedUri -Uri $next -AllowLocalHttp $AllowLocalHttp
                    if ($next.Scheme -eq "https") { $wasHttps = $true }
                    $current = $next
                    continue
                }
            }
            throw
        } finally {
            if ($resp) { $resp.Close() }
        }
    }
    throw "Too many HTTPS redirects while downloading $Uri"
}

function Find-OpenFacePython3 {
    foreach ($candidate in @("python3", "python")) {
        $cmd = Get-Command $candidate -ErrorAction SilentlyContinue
        if (-not $cmd) { continue }
        try {
            $verOut = & $cmd.Source -c "import sys; print(sys.version_info[0])" 2>$null
            if ($LASTEXITCODE -eq 0 -and ("$verOut".Trim() -eq "3")) {
                return $cmd.Source
            }
        } catch {}
    }
    return $null
}

function Find-OpenFaceOpenSSL {
    $candidates = New-Object System.Collections.ArrayList
    $cmd = Get-Command "openssl" -ErrorAction SilentlyContinue
    if ($cmd -and $cmd.Source) {
        [void]$candidates.Add($cmd.Source)
    }
    $pf = $env:ProgramFiles
    $pf86 = ${env:ProgramFiles(x86)}
    if ($pf) {
        [void]$candidates.Add((Join-Path $pf "Git\usr\bin\openssl.exe"))
        [void]$candidates.Add((Join-Path $pf "Git\mingw64\bin\openssl.exe"))
        [void]$candidates.Add((Join-Path $pf "OpenSSL-Win64\bin\openssl.exe"))
        [void]$candidates.Add((Join-Path $pf "OpenSSL\bin\openssl.exe"))
    }
    if ($pf86) {
        [void]$candidates.Add((Join-Path $pf86 "Git\usr\bin\openssl.exe"))
    }
    $seen = @{}
    foreach ($exe in $candidates) {
        if (-not $exe) { continue }
        $key = $exe.ToLowerInvariant()
        if ($seen.ContainsKey($key)) { continue }
        $seen[$key] = $true
        if (-not (Test-Path -LiteralPath $exe -PathType Leaf)) { continue }
        $prevEAP = $ErrorActionPreference
        try {
            $ErrorActionPreference = "Continue"
            $helpOut = (& $exe pkeyutl -help 2>&1) -join "`n"
            if ($helpOut -match '-rawin') {
                return $exe
            }
        } catch {} finally {
            $ErrorActionPreference = $prevEAP
        }
    }
    return $null
}

function ConvertFrom-OpenFaceHex {
    param([Parameter(Mandatory = $true)][string]$Hex)
    $clean = $Hex.Trim()
    if (($clean.Length % 2) -ne 0) {
        throw "Invalid hex length"
    }
    $bytes = New-Object byte[] ($clean.Length / 2)
    for ($i = 0; $i -lt $bytes.Length; $i++) {
        $bytes[$i] = [System.Convert]::ToByte($clean.Substring($i * 2, 2), 16)
    }
    return ,$bytes
}

function Test-OpenFaceEd25519OpenSSL {
    param(
        [Parameter(Mandatory = $true)][string]$OpenSSLExe,
        [Parameter(Mandatory = $true)][string]$PubKeyHex,
        [Parameter(Mandatory = $true)][string]$TagVersion,
        [Parameter(Mandatory = $true)][string]$SumsPath,
        [Parameter(Mandatory = $true)][string]$SigPath,
        [Parameter(Mandatory = $true)][string]$WorkDir
    )
    $normTag = $TagVersion.Trim()
    if ($normTag.StartsWith("v")) { $normTag = $normTag.Substring(1) }
    $prefixBytes = [System.Text.Encoding]::UTF8.GetBytes("openface-release-sums-v1`n$normTag`n")
    $sumsBytes = [System.IO.File]::ReadAllBytes($SumsPath)
    $msgBytes = New-Object byte[] ($prefixBytes.Length + $sumsBytes.Length)
    [System.Buffer]::BlockCopy($prefixBytes, 0, $msgBytes, 0, $prefixBytes.Length)
    [System.Buffer]::BlockCopy($sumsBytes, 0, $msgBytes, $prefixBytes.Length, $sumsBytes.Length)
    $msgPath = Join-Path $WorkDir "sums.msg"
    [System.IO.File]::WriteAllBytes($msgPath, $msgBytes)

    $derBytes = ConvertFrom-OpenFaceHex -Hex ("302a300506032b6570032100" + $PubKeyHex.Trim())
    $pubDerPath = Join-Path $WorkDir "pub.der"
    [System.IO.File]::WriteAllBytes($pubDerPath, $derBytes)

    $sigLines = Get-Content -Path $SigPath -ErrorAction Stop
    foreach ($line in $sigLines) {
        $s = $line.Trim()
        if (-not $s -or $s.StartsWith("#")) { continue }
        $colonIdx = $s.LastIndexOf(":")
        if ($colonIdx -ge 0) { $s = $s.Substring($colonIdx + 1).Trim() }
        $rawSig = $null
        if ($s.Length -eq 128 -and $s -match '^[0-9a-fA-F]{128}$') {
            $rawSig = ConvertFrom-OpenFaceHex -Hex $s
        } else {
            foreach ($pad in @("", "=", "==")) {
                try {
                    $cand = [System.Convert]::FromBase64String($s + $pad)
                    if ($cand.Length -eq 64) {
                        $rawSig = $cand
                        break
                    }
                } catch {}
            }
        }
        if (-not $rawSig -or $rawSig.Length -ne 64) { continue }
        $sigBinPath = Join-Path $WorkDir "sig.bin"
        [System.IO.File]::WriteAllBytes($sigBinPath, $rawSig)
        $prevEAP = $ErrorActionPreference
        $verifyExit = 1
        try {
            $ErrorActionPreference = "Continue"
            & $OpenSSLExe pkeyutl -verify -pubin -inkey $pubDerPath -keyform DER -rawin -in $msgPath -sigfile $sigBinPath *> $null
            $verifyExit = $LASTEXITCODE
        } finally {
            $ErrorActionPreference = $prevEAP
        }
        if ($verifyExit -eq 0) {
            return $true
        }
    }
    return $false
}

function Extract-OpenFaceTagFromJson {
    param([string]$JsonText)
    if (-not $JsonText) { return "" }
    try {
        $obj = $JsonText | ConvertFrom-Json
        if ($obj.tag_name) { return "$($obj.tag_name)".Trim() }
        if ($obj.version) { return "$($obj.version)".Trim() }
    } catch {}
    return ""
}

$Repo = if ($env:OPENFACE_GITHUB_REPO) { $env:OPENFACE_GITHUB_REPO.Trim() } else { "openface-ai/openface" }
if ($Repo -notmatch '^[A-Za-z0-9._-]+/[A-Za-z0-9._-]+$' -or $Repo.Contains('..')) {
    throw "Invalid OPENFACE_GITHUB_REPO: $Repo"
}

$CodebergRepo = if ($env:OPENFACE_CODEBERG_REPO) { $env:OPENFACE_CODEBERG_REPO.Trim() } else { $Repo }
if ($CodebergRepo -notmatch '^[A-Za-z0-9._-]+/[A-Za-z0-9._-]+$' -or $CodebergRepo.Contains('..')) {
    throw "Invalid OPENFACE_CODEBERG_REPO: $CodebergRepo"
}

$CustomReleaseUrl = if ($env:OPENFACE_RELEASE_URL) { $env:OPENFACE_RELEASE_URL.Trim().TrimEnd('/') } else { "" }
if ($CustomReleaseUrl) {
    Test-OpenFaceAllowedUri -Uri ([System.Uri]$CustomReleaseUrl) -AllowLocalHttp $true
}

$MirrorReleasesUrl = if ($env:OPENFACE_MIRROR_URL) { $env:OPENFACE_MIRROR_URL.Trim().TrimEnd('/') } else { "https://openface.co/releases" }
Test-OpenFaceAllowedUri -Uri ([System.Uri]$MirrorReleasesUrl) -AllowLocalHttp $false

# Require an Ed25519 verifier up front (100% fail-closed regardless of which mirror serves bytes).
$PyExe = Find-OpenFacePython3
$OpenSSLExe = if ($PyExe) { $null } else { Find-OpenFaceOpenSSL }
if (-not $PyExe -and -not $OpenSSLExe) {
    throw "Mandatory Ed25519 signature verification requires Python 3 or OpenSSL 1.1.1+ (-rawin); refusing to install unverified binary. Install Python 3 or use Scoop: scoop bucket add openface https://github.com/openface-ai/scoop-bucket && scoop install openface"
}

# Resolve exact release tag across explicit mirror -> GitHub -> Codeberg -> OpenFace mirror.
$Version = if ($env:OPENFACE_VERSION) { $env:OPENFACE_VERSION.Trim() } else { "" }

if (-not $Version -and $CustomReleaseUrl) {
    if ($CustomReleaseUrl -match '/(v[0-9]+\.[0-9]+\.[0-9]+(?:[.-][0-9A-Za-z.-]+)?)$') {
        $Version = $Matches[1]
    } else {
        try {
            $customJson = Invoke-OpenFaceHttpsString -Uri "$CustomReleaseUrl/latest.json" -AllowLocalHttp $true
            $Version = Extract-OpenFaceTagFromJson -JsonText $customJson
        } catch {}
    }
}

if (-not $Version) {
    try {
        $LatestUri = Resolve-OpenFaceHttpsRedirect -Uri "https://github.com/$Repo/releases/latest"
        if ($LatestUri -match '/releases/tag/([^/?#]+)') {
            $Version = $Matches[1]
        }
    } catch {}
}

if (-not $Version) {
    try {
        $ghJson = Invoke-OpenFaceHttpsString -Uri "https://api.github.com/repos/$Repo/releases/latest"
        $Version = Extract-OpenFaceTagFromJson -JsonText $ghJson
    } catch {}
}

if (-not $Version) {
    Write-Host "[openface] GitHub release lookup unavailable; failing over to Codeberg..."
    try {
        $cbJson = Invoke-OpenFaceHttpsString -Uri "https://codeberg.org/api/v1/repos/$CodebergRepo/releases/latest"
        $Version = Extract-OpenFaceTagFromJson -JsonText $cbJson
    } catch {}
}

if (-not $Version) {
    try {
        $CbUri = Resolve-OpenFaceHttpsRedirect -Uri "https://codeberg.org/$CodebergRepo/releases/latest"
        if ($CbUri -match '/releases/tag/([^/?#]+)') {
            $Version = $Matches[1]
        }
    } catch {}
}

if (-not $Version) {
    Write-Host "[openface] Codeberg release lookup unavailable; failing over to OpenFace mirrors..."
    foreach ($mUrl in @($MirrorReleasesUrl, "https://openface.fi/releases", "https://openface.cx/releases")) {
        try {
            $mirrorJson = Invoke-OpenFaceHttpsString -Uri "$mUrl/latest.json"
            $Version = Extract-OpenFaceTagFromJson -JsonText $mirrorJson
            if ($Version) { break }
        } catch {}
    }
}

if (-not $Version) {
    throw "Could not resolve latest release tag from GitHub, Codeberg, or OpenFace mirror (set `$env:OPENFACE_VERSION = 'v0.5.0')"
}
if (-not $Version.StartsWith('v')) {
    $Version = "v$Version"
}
if ($Version -notmatch '^v[0-9]+\.[0-9]+\.[0-9]+([.-][0-9A-Za-z.-]+)?$' -or $Version.Contains('..')) {
    throw "Invalid OPENFACE_VERSION: $Version"
}

$LocalAppData = if ($env:LOCALAPPDATA) { $env:LOCALAPPDATA } else { [Environment]::GetFolderPath('LocalApplicationData') }
$InstallDir = if ($env:OPENFACE_INSTALL_DIR) { $env:OPENFACE_INSTALL_DIR.Trim() } else { Join-Path $LocalAppData "OpenFace\bin" }
if (-not $InstallDir) {
    throw "Could not determine installation directory (set OPENFACE_INSTALL_DIR)"
}

# Detect native Windows OS architecture accurately even under x86/x64 emulation on Windows ARM64
$DetectedArch = ""
try {
    $regArch = (Get-ItemProperty -Path 'HKLM:\SYSTEM\CurrentControlSet\Control\Session Manager\Environment' -Name 'PROCESSOR_ARCHITECTURE' -ErrorAction Stop).PROCESSOR_ARCHITECTURE
    if ($regArch) { $DetectedArch = "$regArch".ToUpperInvariant() }
} catch {}
if (-not $DetectedArch) {
    if ($env:PROCESSOR_ARCHITEW6432) {
        $DetectedArch = "$env:PROCESSOR_ARCHITEW6432".ToUpperInvariant()
    } elseif ($env:PROCESSOR_ARCHITECTURE) {
        $DetectedArch = "$env:PROCESSOR_ARCHITECTURE".ToUpperInvariant()
    }
}
if (-not $DetectedArch) {
    try {
        $DetectedArch = [System.Runtime.InteropServices.RuntimeInformation]::OSArchitecture.ToString().ToUpperInvariant()
    } catch {}
}

$Arch = switch ($DetectedArch) {
    "ARM64" { "arm64" }
    "AMD64" { "amd64" }
    "X64"   { "amd64" }
    default { throw "Unsupported Windows architecture: '$DetectedArch' (OpenFace provides windows/amd64 and windows/arm64 binaries)" }
}

if ($env:OPENFACE_BINS) {
    $Bins = $env:OPENFACE_BINS.Trim() -split '\s+'
} elseif ($env:OPENFACE_INSTALL_ALL -eq "1" -or $env:OPENFACE_INSTALL_ALL -eq "true") {
    $Bins = @("openface", "openface-seeder", "openface-api")
} else {
    $Bins = @("openface")
}

# Ordered multi-forge release candidate base URLs.
$Candidates = New-Object System.Collections.ArrayList
if ($CustomReleaseUrl) {
    if ($CustomReleaseUrl.EndsWith("/$Version")) {
        [void]$Candidates.Add(@{ BaseUrl = $CustomReleaseUrl; AllowLocalHttp = $true })
    } else {
        [void]$Candidates.Add(@{ BaseUrl = "$CustomReleaseUrl/$Version"; AllowLocalHttp = $true })
        [void]$Candidates.Add(@{ BaseUrl = $CustomReleaseUrl; AllowLocalHttp = $true })
    }
}
[void]$Candidates.Add(@{ BaseUrl = "https://github.com/$Repo/releases/download/$Version"; AllowLocalHttp = $false })
[void]$Candidates.Add(@{ BaseUrl = "https://codeberg.org/$CodebergRepo/releases/download/$Version"; AllowLocalHttp = $false })
[void]$Candidates.Add(@{ BaseUrl = "$MirrorReleasesUrl/$Version"; AllowLocalHttp = $false })
if ($MirrorReleasesUrl -ne "https://openface.fi/releases") {
    [void]$Candidates.Add(@{ BaseUrl = "https://openface.fi/releases/$Version"; AllowLocalHttp = $false })
}
if ($MirrorReleasesUrl -ne "https://openface.cx/releases") {
    [void]$Candidates.Add(@{ BaseUrl = "https://openface.cx/releases/$Version"; AllowLocalHttp = $false })
}

$WorkDir = Join-Path ([System.IO.Path]::GetTempPath()) ("openface-install-" + [System.Guid]::NewGuid().ToString("N"))
New-Item -ItemType Directory -Path $WorkDir -Force | Out-Null

$VerifierCode = @'
import base64, hashlib, sys

pub_hex, raw_tag, sums_path, sig_path = sys.argv[1:5]
norm_tag = raw_tag.strip()
if norm_tag.startswith("v"):
    norm_tag = norm_tag[1:]
if not norm_tag or "." not in norm_tag:
    sys.exit("invalid release tag")

with open(sums_path, "rb") as f:
    sums_bytes = f.read()
with open(sig_path, "r", encoding="utf-8", errors="replace") as f:
    sig_text = f.read()

msg = b"openface-release-sums-v1\n" + norm_tag.encode("utf-8") + b"\n" + sums_bytes
pub = bytes.fromhex(pub_hex.strip())
if len(pub) != 32:
    sys.exit("invalid pinned public key length")

sigs = []
for line in sig_text.splitlines():
    s = line.strip()
    if not s or s.startswith("#"):
        continue
    if ":" in s:
        s = s.rsplit(":", 1)[1].strip()
    if len(s) == 128:
        try:
            raw = bytes.fromhex(s)
            if len(raw) == 64:
                sigs.append(raw)
                continue
        except ValueError:
            pass
    for pad in ("", "=", "=="):
        try:
            raw = base64.b64decode(s + pad, validate=True)
            if len(raw) == 64:
                sigs.append(raw)
                break
        except Exception:
            pass

if not sigs:
    sys.exit("SHA256SUMS.txt.sig contains no valid 64-byte Ed25519 signature")

P = (1 << 255) - 19
L = (1 << 252) + 27742317777372353535851937790883648493
D = (-121665 * pow(121666, P - 2, P)) % P
I = pow(2, (P - 1) // 4, P)
ID = (0, 1, 1, 0)

def pt_add(p1, p2):
    x1, y1, z1, t1 = p1
    x2, y2, z2, t2 = p2
    a = ((y1 - x1) * (y2 - x2)) % P
    b = ((y1 + x1) * (y2 + x2)) % P
    c = (2 * D * t1 * t2) % P
    d = (2 * z1 * z2) % P
    e, f, g, h = (b - a) % P, (d - c) % P, (d + c) % P, (b + a) % P
    return ((e * f) % P, (g * h) % P, (f * g) % P, (e * h) % P)

def pt_mul(pt, e):
    acc = ID
    cur = pt
    while e > 0:
        if e & 1:
            acc = pt_add(acc, cur)
        cur = pt_add(cur, cur)
        e >>= 1
    return acc

def pt_eq(p1, p2):
    return (p1[0] * p2[2] - p2[0] * p1[2]) % P == 0 and (p1[1] * p2[2] - p2[1] * p1[2]) % P == 0

def pt_dec(b):
    if len(b) != 32:
        return None
    y = int.from_bytes(b, "little")
    sign = (y >> 255) & 1
    y &= (1 << 255) - 1
    if y >= P:
        return None
    u = (y * y - 1) % P
    v = (D * y * y + 1) % P
    v3 = pow(v, 3, P)
    v7 = (v3 * v3 % P * v) % P
    x = (u * v3 % P * pow((u * v7) % P, (P - 5) // 8, P)) % P
    vx2 = (v * x * x) % P
    if vx2 == (-u) % P:
        x = (x * I) % P
    elif vx2 != u:
        return None
    if x == 0 and sign == 1:
        return None
    if (x & 1) != sign:
        x = P - x
    return (x, y, 1, (x * y) % P)

by = (4 * pow(5, P - 2, P)) % P
B = pt_dec(by.to_bytes(32, "little"))
A = pt_dec(pub)
if A is None or B is None or pt_eq(pt_mul(A, 8), ID):
    sys.exit("invalid or small-order Ed25519 public key")

for sig in sigs:
    r_bytes, s_bytes = sig[:32], sig[32:]
    R = pt_dec(r_bytes)
    if R is None or pt_eq(pt_mul(R, 8), ID):
        continue
    S = int.from_bytes(s_bytes, "little")
    if S >= L:
        continue
    h = int.from_bytes(hashlib.sha512(r_bytes + pub + msg).digest(), "little") % L
    if pt_eq(pt_mul(B, S), pt_add(R, pt_mul(A, h))):
        sys.exit(0)

sys.exit("SHA256SUMS.txt.sig failed Ed25519 signature verification")
'@

try {
    $SumsPath = Join-Path $WorkDir "SHA256SUMS.txt"
    $SigPath  = Join-Path $WorkDir "SHA256SUMS.txt.sig"
    $VerifierPath = Join-Path $WorkDir "verify_ed25519.py"
    if ($PyExe) {
        [System.IO.File]::WriteAllText($VerifierPath, $VerifierCode, (New-Object System.Text.UTF8Encoding($false)))
    }

    $VerifiedCandidate = $null
    $SigFailures = 0
    foreach ($cand in $Candidates) {
        $candBase = $cand.BaseUrl
        $allowLocal = [bool]$cand.AllowLocalHttp
        if (Test-Path $SumsPath) { Remove-Item -Path $SumsPath -Force -ErrorAction SilentlyContinue }
        if (Test-Path $SigPath)  { Remove-Item -Path $SigPath  -Force -ErrorAction SilentlyContinue }

        Write-Host "[openface] fetching signed SHA-256 manifest from $candBase..."
        try {
            Invoke-OpenFaceHttpsDownload -Uri "$candBase/SHA256SUMS.txt" -OutFile $SumsPath -AllowLocalHttp $allowLocal
            Invoke-OpenFaceHttpsDownload -Uri "$candBase/SHA256SUMS.txt.sig" -OutFile $SigPath -AllowLocalHttp $allowLocal
        } catch {
            Write-Warning "[openface] source $candBase unavailable ($($_.Exception.Message)); trying next release mirror..."
            continue
        }

        if ($PyExe) {
            $prevEAP = $ErrorActionPreference
            $pyExit = 1
            try {
                $ErrorActionPreference = "Continue"
                & $PyExe $VerifierPath $PinnedPubKey $Version $SumsPath $SigPath 2>&1 | Out-Null
                $pyExit = $LASTEXITCODE
            } catch {
                $pyExit = 1
            } finally {
                $ErrorActionPreference = $prevEAP
            }
            if ($pyExit -ne 0) {
                $SigFailures++
                if (Test-Path $SumsPath) { Remove-Item -Path $SumsPath -Force -ErrorAction SilentlyContinue }
                if (Test-Path $SigPath)  { Remove-Item -Path $SigPath  -Force -ErrorAction SilentlyContinue }
                Write-Warning "[openface] Ed25519 signature verification FAILED for $Version from $candBase (possible captive portal or tampered mirror); trying next release mirror..."
                continue
            }
            Write-Host "[openface] Ed25519 release signature verified for $Version via $candBase"
        } else {
            $ok = $false
            try {
                $ok = Test-OpenFaceEd25519OpenSSL -OpenSSLExe $OpenSSLExe -PubKeyHex $PinnedPubKey -TagVersion $Version -SumsPath $SumsPath -SigPath $SigPath -WorkDir $WorkDir
            } catch {
                $ok = $false
            }
            if (-not $ok) {
                $SigFailures++
                if (Test-Path $SumsPath) { Remove-Item -Path $SumsPath -Force -ErrorAction SilentlyContinue }
                if (Test-Path $SigPath)  { Remove-Item -Path $SigPath  -Force -ErrorAction SilentlyContinue }
                Write-Warning "[openface] Ed25519 signature verification FAILED via OpenSSL for $Version from $candBase (possible captive portal or tampered mirror); trying next release mirror..."
                continue
            }
            Write-Host "[openface] Ed25519 release signature verified via OpenSSL for $Version via $candBase"
        }

        $VerifiedCandidate = $cand
        break
    }

    if (-not $VerifiedCandidate) {
        if ($SigFailures -gt 0) {
            throw "Ed25519 signature verification FAILED for $Version across all reachable release mirrors; refusing unverified installation"
        }
        throw "Failed to fetch Ed25519-signed release manifest for $Version from all release mirrors (GitHub, Codeberg, OpenFace mirror)"
    }

    $ExpectedMap = @{}
    foreach ($line in Get-Content -Path $SumsPath) {
        $trimmed = $line.Trim()
        if ($trimmed -match '^([0-9a-fA-F]{64})\s+\*?(.+)$') {
            $ExpectedMap[$Matches[2].Trim()] = $Matches[1].ToLowerInvariant()
        }
    }
    if ($ExpectedMap.Count -eq 0) {
        throw "SHA256SUMS.txt contained no valid checksum entries"
    }

    New-Item -ItemType Directory -Path $InstallDir -Force | Out-Null

    foreach ($Bin in $Bins) {
        if ($Bin -notin @("openface", "openface-seeder", "openface-api")) {
            throw "Unsupported OpenFace binary name: $Bin"
        }
        $Asset = "$Bin-windows-$Arch.exe"
        $ExpectedSha = $ExpectedMap[$Asset]
        if (-not $ExpectedSha) {
            throw "Checksum entry for $Asset not found in SHA256SUMS.txt"
        }

        $TmpBin = Join-Path $WorkDir $Asset
        $DownloadedFrom = ""
        # Prefer the verified manifest source first, then fail over across remaining mirrors.
        $OrderedSources = New-Object System.Collections.ArrayList
        [void]$OrderedSources.Add($VerifiedCandidate)
        foreach ($cand in $Candidates) {
            if ($cand.BaseUrl -ne $VerifiedCandidate.BaseUrl) {
                [void]$OrderedSources.Add($cand)
            }
        }
        foreach ($src in $OrderedSources) {
            $BinUrl = "$($src.BaseUrl)/$Asset"
            try {
                Write-Host "[openface] downloading $BinUrl..."
                Invoke-OpenFaceHttpsDownload -Uri $BinUrl -OutFile $TmpBin -AllowLocalHttp ([bool]$src.AllowLocalHttp)
                $DownloadedFrom = $BinUrl
                break
            } catch {
                Write-Warning "[openface] $BinUrl unavailable ($($_.Exception.Message)); trying next mirror..."
            }
        }
        if (-not $DownloadedFrom) {
            throw "Failed to download $Asset from all release mirrors"
        }

        $ActualSha = (Get-FileHash -Path $TmpBin -Algorithm SHA256).Hash.ToLowerInvariant()
        if ($ActualSha -ne $ExpectedSha) {
            throw "SHA-256 mismatch for $Asset! expected=$ExpectedSha actual=$ActualSha"
        }
        Write-Host "[openface] SHA-256 verified for $Bin.exe ($ActualSha)"

        $DestPath = Join-Path $InstallDir "$Bin.exe"
        # Best-effort cleanup of stale .old.* files from earlier running upgrades
        Get-ChildItem -Path $InstallDir -Filter "$Bin.exe.old.*" -ErrorAction SilentlyContinue | ForEach-Object {
            Remove-Item -Path $_.FullName -Force -ErrorAction SilentlyContinue
        }

        # Stage verified binary onto the target volume first for atomic same-volume replacement
        $StagedPath = Join-Path $InstallDir ("$Bin.exe.new." + [System.Guid]::NewGuid().ToString("N"))
        Move-Item -Path $TmpBin -Destination $StagedPath -Force

        $OldPath = "$DestPath.old." + [System.Guid]::NewGuid().ToString("N")
        $MovedExisting = $false
        try {
            if (Test-Path $DestPath) {
                Move-Item -Path $DestPath -Destination $OldPath -Force
                $MovedExisting = $true
            }
            Move-Item -Path $StagedPath -Destination $DestPath -Force
        } catch {
            if ($MovedExisting -and (Test-Path $OldPath) -and -not (Test-Path $DestPath)) {
                Move-Item -Path $OldPath -Destination $DestPath -Force -ErrorAction SilentlyContinue
            }
            if (Test-Path $StagedPath) {
                Remove-Item -Path $StagedPath -Force -ErrorAction SilentlyContinue
            }
            throw
        }
        if ($MovedExisting -and (Test-Path $OldPath)) {
            Remove-Item -Path $OldPath -Force -ErrorAction SilentlyContinue
        }
    }

    # Update User PATH via Registry preserving REG_EXPAND_SZ entries (e.g. %USERPROFILE%)
    $NormInstall = [System.IO.Path]::GetFullPath($InstallDir).TrimEnd('\').ToLowerInvariant()
    $EnvKey = [Microsoft.Win32.Registry]::CurrentUser.CreateSubKey('Environment')
    try {
        $RawUserPath = $EnvKey.GetValue('Path', '', [Microsoft.Win32.RegistryValueOptions]::DoNotExpandEnvironmentNames)
        $Parts = if ($RawUserPath) { @($RawUserPath -split ';' | Where-Object { $_ -ne '' }) } else { @() }
        $HasEntry = $false
        foreach ($p in $Parts) {
            try {
                $expanded = [Environment]::ExpandEnvironmentVariables($p)
                if ([System.IO.Path]::GetFullPath($expanded).TrimEnd('\').ToLowerInvariant() -eq $NormInstall) {
                    $HasEntry = $true
                    break
                }
            } catch {
                if ($p.TrimEnd('\').ToLowerInvariant() -eq $NormInstall) {
                    $HasEntry = $true
                    break
                }
            }
        }
        if (-not $HasEntry) {
            $NewUserPath = (@($Parts) + $InstallDir) -join ';'
            $EnvKey.SetValue('Path', $NewUserPath, [Microsoft.Win32.RegistryValueKind]::ExpandString)
            Write-Host "[openface] added $InstallDir to your user PATH (open a new terminal if needed)"
        }
    } finally {
        if ($EnvKey) { $EnvKey.Close() }
    }

    # Always make openface immediately runnable in the current PowerShell session
    $SessParts = if ($env:Path) { @($env:Path -split ';' | Where-Object { $_ -ne '' }) } else { @() }
    $InSession = $false
    foreach ($p in $SessParts) {
        if ($p.TrimEnd('\').ToLowerInvariant() -eq $NormInstall) {
            $InSession = $true
            break
        }
    }
    if (-not $InSession) {
        $env:Path = "$InstallDir;$env:Path"
    }

    Write-Host "[openface] installed ($($Bins -join ', ')) $Version into $InstallDir!"
    Write-Host "  Launch local browser app (127.0.0.1)  : openface ui"
    Write-Host "  Cross-seed existing disk (0 extra GB) : openface cross-seed --auto --daemon"
    Write-Host "  Pull directly to HF cache             : openface pull --hf-cache Qwen/Qwen3-0.6B-FP8 --seed"
    Write-Host "  Local stats & impact                  : openface status"
} finally {
    if (Test-Path $WorkDir) {
        Remove-Item -Path $WorkDir -Recurse -Force -ErrorAction SilentlyContinue
    }
}
