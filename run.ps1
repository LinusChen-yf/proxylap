# Downloads the latest proxylap and runs it, passing any arguments through.
# Keep this file ASCII: Windows PowerShell 5.1 decodes release assets as Latin-1.
# No Get-FileHash or Expand-Archive: the default execution policy blocks the modules they live in.
& {
    $ErrorActionPreference = 'Stop'
    $ProgressPreference = 'SilentlyContinue' # the progress bar makes 5.1 downloads crawl
    [Net.ServicePointManager]::SecurityProtocol = [Net.ServicePointManager]::SecurityProtocol -bor [Net.SecurityProtocolType]::Tls12

    $releases = 'https://github.com/LinusChen-yf/proxylap/releases/latest/download'
    $arch = if ('ARM64' -in $env:PROCESSOR_ARCHITECTURE, $env:PROCESSOR_ARCHITEW6432) { 'arm64' } else { 'amd64' }
    $file = "proxylap-windows-$arch.exe"

    $sums = Invoke-RestMethod -UseBasicParsing "$releases/checksums.txt"
    if ($sums -notmatch "(?m)^([0-9a-f]{64})  $([regex]::Escape($file))\r?$") { throw "$file is missing from the latest release" }
    $sum = $Matches[1]

    # The name carries the checksum, so a new download only happens when there is a new version.
    # Not in the core cache: "proxylap clean" could not delete its own running exe there.
    $dir = Join-Path $env:TEMP 'proxylap-run'
    $exe = Join-Path $dir "proxylap-$sum.exe"
    if (-not (Test-Path $exe)) {
        Write-Host 'Downloading proxylap'
        New-Item -ItemType Directory -Force $dir | Out-Null
        Remove-Item (Join-Path $dir '*') -Force -ErrorAction SilentlyContinue
        $part = Join-Path $dir "$PID.part"
        Invoke-WebRequest -UseBasicParsing "$releases/$file" -OutFile $part
        $sha = [Security.Cryptography.SHA256]::Create()
        $got = [BitConverter]::ToString($sha.ComputeHash([IO.File]::ReadAllBytes($part))) -replace '-'
        if ($got -ne $sum) {
            Remove-Item $part
            throw 'Checksum mismatch, the download was discarded'
        }
        Move-Item -Force $part $exe
    }
    & $exe @args
} @args
