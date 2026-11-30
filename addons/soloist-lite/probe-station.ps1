param(
    [Parameter(Mandatory)][string] $Adb,
    [Parameter(Mandatory)][ValidatePattern('^[0-9.]+:5555$')][string] $Station,
    [Parameter(Mandatory)][string] $Bundle,
    [Parameter(Mandatory)][ValidatePattern('^[a-fA-F0-9]{64}$')][string] $ResidentSHA256
)
$ErrorActionPreference = 'Stop'
$root = (Resolve-Path -LiteralPath $Bundle).Path
$manifest = Get-Content -Raw -LiteralPath (Join-Path $root 'manifest.json') | ConvertFrom-Json
if ($manifest.arch -ne 'arm64' -or $manifest.loader -ne 'lib64/ld-linux-aarch64.so.1') {
    throw 'This probe requires the ARM64 Station Lite runtime.'
}
$libs = @($manifest.files | Where-Object {$_.path.StartsWith('lib64/')})
if ($libs.Count -eq 0) { throw 'The manifest has no runtime libraries.' }
foreach ($entry in $libs) {
    if ($entry.path -cnotmatch '^lib64/[a-zA-Z0-9_.+-]+$') { throw 'Invalid library path.' }
    $local = Join-Path $root $entry.path
    if ((Get-FileHash -LiteralPath $local).Hash -ne $entry.sha256) { throw "Hash mismatch for $($entry.path)." }
}
$needKiB = [Math]::Ceiling(($libs | Measure-Object bytes -Sum).Sum / 1024) + 2048
$remoteBinary = '/data/openquasar/spotify/bin/soloist.run'
$expected = $ResidentSHA256.ToLowerInvariant()
$preflight = @'
awk '/^MemAvailable:/ {print; ok=($2>=49152)} END {exit !ok}' /proc/meminfo || exit 18
df -Pk /data | awk 'NR==2 {print; exit !($4>=__REQUIRED__)}' || exit 19
test "$(sha256sum __BIN__ | cut -d ' ' -f 1)" = __SHA__ || exit 20
mktemp -d /data/openquasar/.oq-soloist-lite.XXXXXX
'@
$preflight = $preflight.Replace('__REQUIRED__', [string]$needKiB).Replace('__BIN__', $remoteBinary).Replace('__SHA__', $expected)
$lines = @(& $Adb -s $Station shell $preflight | ForEach-Object {$_.Trim()})
$lines | Where-Object {$_ -ne ''}
$dirs = @($lines | Where-Object {$_ -cmatch '^/data/openquasar/\.oq-soloist-lite\.[a-zA-Z0-9]+$'})
if ($dirs.Count -ne 1) { throw 'Station preflight failed.' }
$owned = [string]$dirs[0]
$names = [Collections.Generic.List[string]]::new()
try {
    & $Adb -s $Station shell "mkdir $owned/lib64"
    foreach ($entry in $libs) {
        $remote = "$owned/$($entry.path)"
        $names.Add($remote)
        & $Adb -s $Station push (Join-Path $root $entry.path) $remote
        if ($LASTEXITCODE -ne 0) { throw "ADB push failed for $($entry.path)." }
        $confirmation = @(& $Adb -s $Station shell "sha256sum $remote" | ForEach-Object {$_.Trim()})
        if (-not ($confirmation | Where-Object {$_ -match "^(?i)$($entry.sha256)\s+"})) { throw "Station hash mismatch for $($entry.path)." }
    }
    $loader = "$owned/$($manifest.loader)"
    $libdir = "$owned/lib64"
    $probe = @'
unset LD_PRELOAD LD_LIBRARY_PATH LD_AUDIT
chmod 700 __LOADER__ || exit 21
__LOADER__ --inhibit-cache --library-path __LIB__ --verify __BIN__ || exit 22
__LOADER__ --inhibit-cache --library-path __LIB__ --list __BIN__ || exit 23
__LOADER__ --inhibit-cache --library-path __LIB__ --list __LIB__/libpulse.so.0 || exit 24
__LOADER__ --inhibit-cache --library-path __LIB__ __BIN__ --version || exit 25
echo OQ_SOLOIST_PROBE_OK
'@
    $lines = @(& $Adb -s $Station shell ($probe.Replace('__LOADER__', $loader).Replace('__LIB__', $libdir).Replace('__BIN__', $remoteBinary)) | ForEach-Object {$_.Trim()})
    $lines | Where-Object {$_ -ne ''}
    if ($lines -notcontains 'OQ_SOLOIST_PROBE_OK') { throw 'Loader probe did not complete.' }
} finally {
    if ($names.Count -gt 0) { & $Adb -s $Station shell ('rm -f ' + ($names -join ' ')) }
    & $Adb -s $Station shell "rmdir $owned/lib64 $owned; test ! -e $owned && echo OQ_SOLOIST_CLEANUP_OK"
}
