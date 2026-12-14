# OpenFace one-line Windows PowerShell installer (Ed25519 + SHA-256 verified):
#   irm https://openface.co/install.ps1 | iex
# Optional environment variables:
#   $env:OPENFACE_VERSION     = "v0.4.2"                 # Pin a specific release tag (default: latest)
#   $env:OPENFACE_INSTALL_ALL = "1"                      # Install openface, openface-seeder, and openface-api
#   $env:OPENFACE_BINS        = "openface openface-seeder"
#   $env:OPENFACE_INSTALL_DIR = "$env:LOCALAPPDATA\OpenFace\bin"

$ErrorActionPreference = "Stop"
$ProgressPreference = "SilentlyContinue"

# Pinned official OpenFace Ed25519 release signing public key (matches pkg/updater/updater.go).
$PinnedPubKey = if ($env:OPENFACE_RELEASE_SIGNING_KEY) {
    $env:OPENFACE_RELEASE_SIGNING_KEY.Trim()
} else {
    "73f6fd275077ee1cf20340422cc6493d6ab2ffa04a0e1bf6d6c880a91f6cc53a"
}

# Enable TLS 1.2 without forcing Tls13 (which throws on Windows PowerShell 5.1 / .NET 4.7)
try {
    [Net.ServicePointManager]::SecurityProtocol = [Net.ServicePointManager]::SecurityProtocol -bor [Net.SecurityProtocolType]::Tls12
} catch {
    # Older hosts that already default to TLS 1.2+ via OS Schannel
}

function Resolve-OpenFaceHttpsRedirect {
    param(
        [Parameter(Mandatory = $true)][string]$Uri,
        [int]$MaxHops = 10
    )
    $current = [System.Uri]$Uri
    if ($current.Scheme -ne "https") {
        throw "Refusing non-HTTPS URL: $($current.AbsoluteUri)"
    }
    for ($hop = 0; $hop -lt $MaxHops; $hop++) {
        $req = [System.Net.HttpWebRequest]::Create($current)
        $req.Method = "HEAD"
        $req.AllowAutoRedirect = $false
        $req.UserAgent = "openface-installer"
        $resp = $null
        try {
            $resp = $req.GetResponse()
            $code = [int]$resp.StatusCode
            if ($code -in 301, 302, 303, 307, 308) {
                $loc = $resp.Headers["Location"]
                if (-not $loc) {
                    throw "HTTPS redirect HTTP $code missing Location header from $($current.AbsoluteUri)"
                }
                $next = New-Object System.Uri($current, $loc)
                if ($next.Scheme -ne "https") {
                    throw "Blocked non-HTTPS redirect downgrade to $($next.AbsoluteUri)"
                }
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
                        throw "HTTPS redirect HTTP $code missing Location header from $($current.AbsoluteUri)"
                    }
                    $next = New-Object System.Uri($current, $loc)
                    if ($next.Scheme -ne "https") {
                        throw "Blocked non-HTTPS redirect downgrade to $($next.AbsoluteUri)"
                    }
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

function Invoke-OpenFaceHttpsDownload {
    param(
        [Parameter(Mandatory = $true)][string]$Uri,
        [Parameter(Mandatory = $true)][string]$OutFile,
        [int]$MaxHops = 10
    )
    $current = [System.Uri]$Uri
    if ($current.Scheme -ne "https") {
        throw "Refusing non-HTTPS download URL: $($current.AbsoluteUri)"
    }
    for ($hop = 0; $hop -lt $MaxHops; $hop++) {
        $req = [System.Net.HttpWebRequest]::Create($current)
        $req.Method = "GET"
        $req.AllowAutoRedirect = $false
        $req.UserAgent = "openface-installer"
        $resp = $null
        try {
            $resp = $req.GetResponse()
            $code = [int]$resp.StatusCode
            if ($code -in 301, 302, 303, 307, 308) {
                $loc = $resp.Headers["Location"]
                if (-not $loc) {
                    throw "HTTPS redirect HTTP $code missing Location header from $($current.AbsoluteUri)"
                }
                $next = New-Object System.Uri($current, $loc)
                if ($next.Scheme -ne "https") {
                    throw "Blocked non-HTTPS redirect downgrade to $($next.AbsoluteUri)"
                }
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
                        throw "HTTPS redirect HTTP $code missing Location header from $($current.AbsoluteUri)"
                    }
                    $next = New-Object System.Uri($current, $loc)
                    if ($next.Scheme -ne "https") {
                        throw "Blocked non-HTTPS redirect downgrade to $($next.AbsoluteUri)"
                    }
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

$Repo = if ($env:OPENFACE_GITHUB_REPO) { $env:OPENFACE_GITHUB_REPO.Trim() } else { "openface-ai/openface" }
if ($Repo -notmatch '^[A-Za-z0-9._-]+/[A-Za-z0-9._-]+$' -or $Repo.Contains('..')) {
    throw "Invalid OPENFACE_GITHUB_REPO: $Repo"
}

$Version = if ($env:OPENFACE_VERSION) { $env:OPENFACE_VERSION.Trim() } else { "" }
if (-not $Version) {
    $LatestUri = Resolve-OpenFaceHttpsRedirect -Uri "https://github.com/$Repo/releases/latest"
    if ($LatestUri -match '/releases/tag/([^/?#]+)') {
        $Version = $Matches[1]
    } else {
        throw "Could not resolve latest release tag from $LatestUri (set `$env:OPENFACE_VERSION = 'v0.4.2')"
    }
}
if ($Version -notmatch '^v?[0-9A-Za-z._-]+$' -or $Version.Contains('..')) {
    throw "Invalid OPENFACE_VERSION: $Version"
}
if (-not $Version.StartsWith('v')) {
    $Version = "v$Version"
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

$BaseUrl = "https://github.com/$Repo/releases/download/$Version"
$SumsUrl = "$BaseUrl/SHA256SUMS.txt"
$SigUrl  = "$BaseUrl/SHA256SUMS.txt.sig"

$WorkDir = Join-Path ([System.IO.Path]::GetTempPath()) ("openface-install-" + [System.Guid]::NewGuid().ToString("N"))
New-Item -ItemType Directory -Path $WorkDir -Force | Out-Null

try {
    Write-Host "[openface] downloading SHA-256 manifest from $SumsUrl..."
    $SumsPath = Join-Path $WorkDir "SHA256SUMS.txt"
    Invoke-OpenFaceHttpsDownload -Uri $SumsUrl -OutFile $SumsPath

    Write-Host "[openface] downloading Ed25519 signature from $SigUrl..."
    $SigPath = Join-Path $WorkDir "SHA256SUMS.txt.sig"
    Invoke-OpenFaceHttpsDownload -Uri $SigUrl -OutFile $SigPath

    $PyExe = Find-OpenFacePython3
    if ($PyExe) {
        $VerifierPath = Join-Path $WorkDir "verify_ed25519.py"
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
        [System.IO.File]::WriteAllText($VerifierPath, $VerifierCode, (New-Object System.Text.UTF8Encoding($false)))
        & $PyExe $VerifierPath $PinnedPubKey $Version $SumsPath $SigPath
        if ($LASTEXITCODE -ne 0) {
            throw "Ed25519 signature verification FAILED for $Version SHA256SUMS.txt.sig! Aborting installation."
        }
        Write-Host "[openface] Ed25519 release signature verified for $Version (SHA256SUMS.txt.sig)"
    } else {
        Write-Warning "[openface] python3 not found; skipping Ed25519 verification of SHA256SUMS.txt.sig (SHA-256 checksums will still be verified)"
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

        $BinUrl = "$BaseUrl/$Asset"
        $TmpBin = Join-Path $WorkDir $Asset
        Write-Host "[openface] downloading $BinUrl..."
        Invoke-OpenFaceHttpsDownload -Uri $BinUrl -OutFile $TmpBin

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
