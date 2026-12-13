# OpenFace one-line Windows PowerShell installer (SHA-256 verified):
#   irm https://openface.co/install.ps1 | iex
# Optional environment variables:
#   $env:OPENFACE_VERSION     = "v0.4.0"                 # Pin a specific release tag (default: latest)
#   $env:OPENFACE_INSTALL_ALL = "1"                      # Install openface, openface-seeder, and openface-api
#   $env:OPENFACE_BINS        = "openface openface-seeder"
#   $env:OPENFACE_INSTALL_DIR = "$env:LOCALAPPDATA\OpenFace\bin"

$ErrorActionPreference = "Stop"
$ProgressPreference = "SilentlyContinue"

# Enable TLS 1.2 without forcing Tls13 (which throws on Windows PowerShell 5.1 / .NET 4.7)
try {
    [Net.ServicePointManager]::SecurityProtocol = [Net.ServicePointManager]::SecurityProtocol -bor [Net.SecurityProtocolType]::Tls12
} catch {
    # Older hosts that already default to TLS 1.2+ via OS Schannel
}

$Repo = if ($env:OPENFACE_GITHUB_REPO) { $env:OPENFACE_GITHUB_REPO.Trim() } else { "openface-ai/openface" }
if ($Repo -notmatch '^[A-Za-z0-9._-]+/[A-Za-z0-9._-]+$' -or $Repo.Contains('..')) {
    throw "Invalid OPENFACE_GITHUB_REPO: $Repo"
}

$Version = if ($env:OPENFACE_VERSION) { $env:OPENFACE_VERSION.Trim() } else { "" }
if ($Version) {
    if ($Version -notmatch '^v?[0-9A-Za-z._-]+$' -or $Version.Contains('..')) {
        throw "Invalid OPENFACE_VERSION: $Version"
    }
    if (-not $Version.StartsWith('v')) {
        $Version = "v$Version"
    }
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

$BaseUrl = if ($Version) {
    "https://github.com/$Repo/releases/download/$Version"
} else {
    "https://github.com/$Repo/releases/latest/download"
}
$SumsUrl = "$BaseUrl/SHA256SUMS.txt"

$WorkDir = Join-Path ([System.IO.Path]::GetTempPath()) ("openface-install-" + [System.Guid]::NewGuid().ToString("N"))
New-Item -ItemType Directory -Path $WorkDir -Force | Out-Null

try {
    Write-Host "[openface] downloading SHA-256 manifest from $SumsUrl..."
    $SumsPath = Join-Path $WorkDir "SHA256SUMS.txt"
    Invoke-WebRequest -Uri $SumsUrl -OutFile $SumsPath -UseBasicParsing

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
        Invoke-WebRequest -Uri $BinUrl -OutFile $TmpBin -UseBasicParsing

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

    Write-Host "[openface] installed ($($Bins -join ', ')) into $InstallDir!"
    Write-Host "  Pull directly to HF cache : openface pull --hf-cache Qwen/Qwen3-0.6B-FP8 --seed"
    Write-Host "  Cross-seed existing disk  : openface cross-seed --auto --daemon"
    Write-Host "  Local stats & impact      : openface status"
} finally {
    if (Test-Path $WorkDir) {
        Remove-Item -Path $WorkDir -Recurse -Force -ErrorAction SilentlyContinue
    }
}
