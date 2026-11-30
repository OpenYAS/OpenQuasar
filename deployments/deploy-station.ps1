# Deploy to a station already selected and authorized in ADB.
param(
    [Parameter(Mandatory)][ValidatePattern('^[A-Za-z0-9_.:\[\]-]+$')][string]$StationIP,
    [Parameter(Mandatory)][string]$LocalBinary,
    [Parameter(Mandatory)][ValidatePattern('^/data/openquasar(?:/[A-Za-z0-9_-]+)+$')][string]$RemoteDir,
    [string]$ADBPath = 'adb'
)

$ErrorActionPreference = 'Stop'

function Invoke-StationAdb {
    & $ADBPath -s $StationIP @args
    if ($LASTEXITCODE -ne 0) {
        throw "ADB command failed with exit code $LASTEXITCODE"
    }
}

function Invoke-StationShell {
    param([Parameter(Mandatory)][string]$Command)
    $sentinel = '__ADB_EXIT='
    $wrapped = "{ $Command ; }; printf '\n$sentinel%d\n' `$?"
    $out = & $ADBPath -s $StationIP shell $wrapped
    if ($LASTEXITCODE -ne 0) {
        throw "ADB shell command failed with exit code $LASTEXITCODE"
    }
    $lines = @($out)
    $exitLine = $lines | Where-Object { $_ -match '^__ADB_EXIT=(\d+)$' } | Select-Object -Last 1
    if (-not $exitLine) {
        throw "ADB shell did not report remote exit code for: $Command"
    }
    $remoteCode = [int]([regex]::Match($exitLine, '^__ADB_EXIT=(\d+)$').Groups[1].Value)
    $clean = @($lines | Where-Object { $_ -notmatch '^__ADB_EXIT=\d+$' })
    if ($remoteCode -ne 0) {
        $msg = ($clean -join "`n").Trim()
        throw "Remote shell command failed with exit code $remoteCode`: $msg"
    }
    return $clean
}

$binary = Get-Item -LiteralPath $LocalBinary
$helper = Get-Item -LiteralPath (Join-Path $PSScriptRoot 'station-release.sh')
if ($binary.PSIsContainer -or $binary.Length -lt 1) { throw 'A nonempty client binary is required' }
$hash = (Get-FileHash -LiteralPath $binary.FullName).Hash.ToLowerInvariant()
$helperHash = (Get-FileHash -LiteralPath $helper.FullName).Hash.ToLowerInvariant()
$nonce = [Guid]::NewGuid().ToString('N')
$stage = ".openquasar-client-$nonce.stage"
$helperStage = ".station-release-$nonce.sh"

if ((Invoke-StationAdb get-state | Out-String).Trim() -ne 'device') {
    throw 'Select and authorize the intended station in ADB before deployment'
}
Invoke-StationShell "test -d $RemoteDir && test -f $RemoteDir/client.yaml" | Out-Null
try {
    Invoke-StationAdb push $helper.FullName "$RemoteDir/$helperStage"
    $remoteHelperHash = ((Invoke-StationShell "sha256sum $RemoteDir/$helperStage" | Out-String).Trim() -split '\s+')[0]
    if ($remoteHelperHash -ne $helperHash) { throw 'Station helper SHA-256 mismatch' }
    Invoke-StationShell "sh $RemoteDir/$helperStage check-space $($binary.Length)" | Out-Null
    Invoke-StationAdb push $binary.FullName "$RemoteDir/$stage"
    Invoke-StationShell "sh $RemoteDir/$helperStage install $stage $hash $($binary.Length)"
    Invoke-StationShell "mv -f $RemoteDir/$helperStage $RemoteDir/station-release.sh && chmod 755 $RemoteDir/station-release.sh" | Out-Null
    Write-Host "Verified client SHA-256 $hash and local SDK health on the selected station"
} finally {
    & $ADBPath -s $StationIP shell "rm -f $RemoteDir/$stage $RemoteDir/$helperStage" | Out-Null
}
