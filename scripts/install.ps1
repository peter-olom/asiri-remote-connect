$ErrorActionPreference = "Stop"

$ProjectRoot = Split-Path -Parent $PSScriptRoot
$Version = (Get-Content (Join-Path $ProjectRoot "VERSION") -Raw).Trim()
$Architecture = [System.Runtime.InteropServices.RuntimeInformation]::OSArchitecture.ToString().ToLowerInvariant()

switch ($Architecture) {
    "x64" { $TargetArchitecture = "amd64" }
    "arm64" { $TargetArchitecture = "arm64" }
    default { throw "remote-connect: unsupported architecture: $Architecture" }
}

$Asset = "remote-connect_v${Version}_windows_${TargetArchitecture}.exe"
$ReleaseUrl = "https://github.com/peter-olom/asiri-remote-connect/releases/download/v${Version}"
$TempDirectory = Join-Path ([System.IO.Path]::GetTempPath()) ("remote-connect-" + [System.Guid]::NewGuid().ToString("N"))

try {
    New-Item -ItemType Directory -Path $TempDirectory | Out-Null
    $BinaryPath = Join-Path $TempDirectory $Asset
    $ChecksumsPath = Join-Path $TempDirectory "SHA256SUMS"
    Invoke-WebRequest -Uri "$ReleaseUrl/$Asset" -OutFile $BinaryPath
    Invoke-WebRequest -Uri "$ReleaseUrl/SHA256SUMS" -OutFile $ChecksumsPath

    $Expected = $null
    foreach ($Line in Get-Content $ChecksumsPath) {
        $Parts = $Line -split "\s+", 2
        if ($Parts.Count -eq 2 -and $Parts[1].Trim() -eq $Asset) {
            $Expected = $Parts[0].Trim().ToLowerInvariant()
            break
        }
    }
    if (-not $Expected) {
        throw "remote-connect: release checksum is missing for $Asset"
    }

    $Actual = (Get-FileHash -Algorithm SHA256 $BinaryPath).Hash.ToLowerInvariant()
    if ($Actual -ne $Expected) {
        throw "remote-connect: checksum verification failed for $Asset"
    }

    $BinDirectory = Join-Path $ProjectRoot "bin"
    New-Item -ItemType Directory -Force -Path $BinDirectory | Out-Null
    $Destination = Join-Path $BinDirectory "remote-connect.exe"
    Copy-Item -Force $BinaryPath $Destination
    Write-Output "Installed Remote Connect $Version at $Destination"
}
finally {
    if (Test-Path $TempDirectory) {
        Remove-Item -Recurse -Force $TempDirectory
    }
}
