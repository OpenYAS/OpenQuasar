# Offline only. All successful launches use the freshly compiled fake adb.exe.
Set-StrictMode -Version 2.0
$ErrorActionPreference = 'Stop'
$diagDir = Split-Path -Parent $PSScriptRoot
$diagScript = Join-Path $diagDir 'Invoke-StationLiteDiag.ps1'
$workRoot = Join-Path ([IO.Path]::GetTempPath()) ('stage_a_mock_' + [guid]::NewGuid().ToString('N'))
$mockDirectory = Join-Path $workRoot 'mock with spaces'
[void][IO.Directory]::CreateDirectory($mockDirectory)
$mockExe = Join-Path $mockDirectory 'mock-adb.exe'
$passes = 0

function Assert {
    param([bool] $Pass, [string] $Description)
    if (-not $Pass) { throw "FAIL: $Description" }
    $script:passes++
}

# Independently reviewed contract, using exact commands and options, not
# patterns from the diagnostic's whitelist or projection.
$expectedProbes = @(
    'uname -m', 'cat /proc/sys/kernel/osrelease', 'getconf LONG_BIT', 'id -u',
    'cat /proc/device-tree/model', 'getenforce', 'cat /sys/fs/selinux/enforce',
    'cat /proc/meminfo', 'cat /proc/asound/cards', 'cat /proc/asound/pcm',
    'ls /dev/snd/', 'aplay -l', 'arecord -l',
    "amixer get 'PDM Gain'", "amixer get 'SPK mute'", "amixer get 'Master'",
    'ls /sys/class/leds/', 'grep -H . /sys/class/leds/micro:*/brightness',
    'cat /proc/bus/input/devices', 'ls /dev/input/', 'ps -A -o PID,PPID,NAME',
    'fuser /dev/snd/*', 'cat /proc/mounts', 'df -k /data',
    'command -v amixer', 'command -v aplay', 'command -v arecord',
    'ls -d /system/vendor/quasar/led_util', 'ls -d /system/vendor/quasar/ledpatterns',
    'ls -d /system/vendor/quasar/set_volume.sh', 'ls -d /data/openquasar'
)
$secretPattern = 'opaque-secret-fixture|WiFiPassword|fake-bearer-value|alice@example\.test|198\.51\.100\.77|192\.0\.2\.90|2001:db8|fe80::23|00:11:22:33:44:55'
$defaultTarget = '192.0.2.90:5555'

function Run-Mock {
    param(
        [string] $Mode = 'ok',
        [string[]] $Options = @('-ConfirmRun', 'YES'),
        [switch] $MissingExe,
        [switch] $ExistingReport
    )
    $run = Join-Path $workRoot ([guid]::NewGuid().ToString('N'))
    $out = Join-Path $run 'reports with spaces'
    $invocations = Join-Path $run 'mock-argv.log'
    [void][IO.Directory]::CreateDirectory($run)
    if ($ExistingReport) {
        [void][IO.Directory]::CreateDirectory($out)
        [IO.File]::WriteAllText((Join-Path $out 'STATION_LITE_RO_DIAG.md'), 'previous report')
    }
    $exe = if ($MissingExe) { Join-Path $run 'missing.exe' } else { $mockExe }
    $oldMode = $env:MOCK_ADB_MODE
    $oldLog = $env:MOCK_ADB_LOG
    $oldTemp = $env:TEMP
    $oldTmp = $env:TMP
    $clock = [Diagnostics.Stopwatch]::StartNew()
    try {
        $env:MOCK_ADB_MODE = $Mode
        $env:MOCK_ADB_LOG = $invocations
        $env:TEMP = $run
        $env:TMP = $run
        $ErrorActionPreference = 'Continue'
        $output = & "$PSHOME\powershell.exe" -NoProfile -ExecutionPolicy Bypass -File $diagScript -AdbPath $exe -OutputDir $out @Options 2>&1
        $exitCode = $LASTEXITCODE
    } finally {
        $env:MOCK_ADB_MODE = $oldMode
        $env:MOCK_ADB_LOG = $oldLog
        $env:TEMP = $oldTemp
        $env:TMP = $oldTmp
    }
    $argv = @()
    if (Test-Path -LiteralPath $invocations) { $argv = @([IO.File]::ReadAllLines($invocations)) }
    $files = @(Get-ChildItem -LiteralPath $run -File -Force -Recurse | Where-Object { $_.FullName -ne $invocations })
    $report = ''
    $reportPath = Join-Path $out 'STATION_LITE_RO_DIAG.md'
    if (Test-Path -LiteralPath $reportPath) { $report = [IO.File]::ReadAllText($reportPath) }
    [pscustomobject]@{
        Code = $exitCode; Text = ($output -join [Environment]::NewLine)
        Argv = $argv; Report = $report; Files = $files; Milliseconds = $clock.ElapsedMilliseconds
    }
}

function Assert-Invocations {
    param($Run, [string] $Target, [string[]] $Commands = @(), [switch] $NoInventory)
    $wanted = @()
    if (-not $NoInventory) { $wanted += 'devices' }
    foreach ($cmd in $Commands) {
        $wanted += (@('-s', $Target, 'shell', $cmd) -join [char]9)
    }
    $actual = @($Run.Argv | ForEach-Object { $_ -creplace '^[0-9]+\t', '' })
    Assert (($wanted -join [char]10) -ceq ($actual -join [char]10)) 'exact argv and probe sequence at the native executable'
}

function Assert-Private {
    param($Run)
    Assert (($Run.Text + $Run.Report) -notmatch $secretPattern) 'console and report exclude secrets and addresses'
    Assert ($Run.Files.Count -le 1 -and ($Run.Files.Count -eq 0 -or $Run.Files[0].Name -ceq 'STATION_LITE_RO_DIAG.md')) 'no other file or temporary dump'
}

try {
    Add-Type -Path (Join-Path $diagDir 'testdata\mock_adb.cs') -OutputAssembly $mockExe -OutputType ConsoleApplication

    $r = Run-Mock -Options @('-ListCommands')
    Assert ($r.Code -eq 0 -and ($r.Text -split '\r?\n' -join [char]10) -ceq ($expectedProbes -join [char]10)) 'offline list equals the independently reviewed manifest'
    Assert-Invocations $r '' -NoInventory
    foreach ($opts in @(@('-ConfirmRun', 'NO'), @('-ConfirmRun', 'YES', '-Serial', 'target;invalid'), @('-ConfirmRun', 'YES', '-TimeoutSeconds', '-1'))) {
        $r = Run-Mock -Options $opts
        Assert ($r.Code -ne 0 -and $r.Files.Count -eq 0) 'invalid or missing authorization/arguments produce no report'
        Assert-Invocations $r '' -NoInventory
    }
    $r = Run-Mock -Options @()
    Assert ($r.Code -eq 2) 'no confirmation'
    Assert-Invocations $r '' -NoInventory
    $r = Run-Mock -MissingExe
    Assert ($r.Code -eq 2) 'missing executable'
    Assert-Invocations $r '' -NoInventory

    foreach ($mode in @('offline', 'unauthorized', 'empty', 'list-error', 'invalid-list', 'multi', 'timeout-list')) {
        $r = Run-Mock -Mode $mode -Options @('-ConfirmRun', 'YES', '-TimeoutSeconds', '1')
        Assert ($r.Code -eq 4 -and $r.Files.Count -eq 0) "$mode rejects the inventory before any shell probe"
        Assert-Invocations $r ''
        Assert-Private $r
    }
    $r = Run-Mock -Options @('-ConfirmRun', 'YES', '-Serial', '192.0.2.91:5555')
    Assert ($r.Code -eq 4) 'explicit serial cannot fall back to a different connected device'
    Assert-Invocations $r ''
    $r = Run-Mock -ExistingReport
    Assert ($r.Code -eq 2 -and $r.Report -ceq 'previous report') 'existing report survives without overwrite'
    Assert-Invocations $r ''
    $r = Run-Mock -Mode 'multi' -Options @('-ConfirmRun', 'YES', '-Serial', '[2001:db8::2]:5555')
    Assert ($r.Code -eq 0) 'bracketed IPv6 target selected when first inventory entry is offline'
    Assert-Invocations $r '[2001:db8::2]:5555' $expectedProbes
    Assert-Private $r

    $r = Run-Mock
    Assert ($r.Code -eq 0 -and $r.Files.Count -eq 1) 'complete run, single report'
    Assert-Invocations $r $defaultTarget $expectedProbes
    Assert-Private $r
    foreach ($value in @('4.9.68', 'aarch64', 'Yandex Station Micro v1.2', 'MemAvailable: 80000 kB',
                         'card 0 device 2', 'card 0 device 1', 'limits 0..48', ': values=36',
                         'micro:red:ring1/brightness:7', 'mic_switch event0', 'PID=512 PPID=1 maind',
                         'PID: 512', '/data rw noexec', 'available KiB: 11345', 'UNAVAILABLE (exit 1)', 'EMPTY')) {
        Assert ($r.Report.Contains($value)) "retained observation: $value"
    }
    Assert (-not $r.Report.Contains('event99') -and -not $r.Report.Contains('PID=777')) 'unrelated handlers and process arguments are not emitted'
    $r = Run-Mock -Mode 'filter-model'
    Assert ($r.Code -eq 0 -and $r.Report.Contains('FILTERED')) 'unexpected device text is filtered'
    Assert-Private $r

    foreach ($mode in @('timeout', 'offline-after', 'unauthorized-after', 'error-after', 'error-pty', 'flood')) {
        $r = Run-Mock -Mode $mode -Options @('-ConfirmRun', 'YES', '-TimeoutSeconds', '2')
        $status = @{ timeout = 'TIMEOUT'; 'offline-after' = 'OFFLINE'; 'unauthorized-after' = 'UNAUTHORIZED'; 'error-after' = 'ADB_ERROR'; 'error-pty' = 'ADB_ERROR'; flood = 'OUTPUT_LIMIT' }[$mode]
        Assert ($r.Code -eq 4 -and $r.Report.Contains('PARTIAL') -and $r.Report.Contains($status)) "$mode aborts with a classified partial report"
        Assert-Invocations $r $defaultTarget @('uname -m')
        Assert-Private $r
        if ($mode -eq 'timeout') {
            $clientId = [int](($r.Argv[-1] -split '\t')[0])
            Assert ($r.Milliseconds -lt 12000) 'hung process returns well before the fixture completes'
            Assert ($null -eq (Get-Process -Id $clientId -ErrorAction SilentlyContinue)) 'timed-out mock client exited'
        }
    }

    # Hardware regression check: device rejects -n -T with the exact Station Lite error
    $p = [System.Diagnostics.Process]::Start((New-Object System.Diagnostics.ProcessStartInfo -Property @{
        FileName = $mockExe
        Arguments = '-s ' + $defaultTarget + ' shell -n -T "uname -m"'
        UseShellExecute = $false
        RedirectStandardError = $true
        CreateNoWindow = $true
    }))
    $err = $p.StandardError.ReadToEnd()
    $p.WaitForExit()
    Assert ($p.ExitCode -eq 1 -and $err -cmatch 'error: device only supports allocating a pty') 'rejection of -n -T matches Station Lite error'

    # Regression test: target supporting only PTY completes Stage A successfully without -n -T
    $r = Run-Mock -Mode 'pty-only'
    Assert ($r.Code -eq 0 -and $r.Files.Count -eq 1) 'pty-only device completes Stage A successfully'
    Assert-Invocations $r $defaultTarget $expectedProbes
    Assert-Private $r
    foreach ($value in @('4.9.68', 'aarch64', 'Yandex Station Micro v1.2', 'MemAvailable: 80000 kB',
                         'card 0 device 2', 'card 0 device 1', 'limits 0..48', ': values=36',
                         'micro:red:ring1/brightness:7', 'gpio-keys event0', 'PID=1752 PPID=1 soloist',
                         'PID: 1752 (soloist)', '/data rw noexec', '/ ro (noexec not listed)',
                         'available KiB: 95760', 'UNAVAILABLE (exit 1)', 'controlC0', 'micro:blue:ring1', 'event0')) {
        Assert ($r.Report.Contains($value)) "retained observation in pty mode: $value"
    }
    Assert (-not $r.Report.Contains('event99') -and -not $r.Report.Contains('PID=777')) 'unrelated handlers and process arguments are not emitted in pty mode'
    Assert ($r.Report.Contains('VALID') -and $r.Report.Contains('COMMAND_FAILED')) 'report contains differentiated statuses VALID and COMMAND_FAILED'

    # Regression test: missing commands/files are classified as COMMAND_FAILED instead of FILTERED
    $r = Run-Mock -Mode 'cmd-fail'
    Assert ($r.Code -eq 0 -and $r.Files.Count -eq 1) 'command failure mode runs to completion'
    Assert-Invocations $r $defaultTarget $expectedProbes
    Assert-Private $r
    Assert ($r.Report.Contains('COMMAND_FAILED (not found)')) 'missing commands classified as COMMAND_FAILED'
    Assert ($r.Report.Contains('COMMAND_FAILED (No such file or directory)')) 'missing enforce classified as COMMAND_FAILED'

    Write-Host "Passed: $passes"
} finally {
    # Remove only the exact scratch directory this harness created.
    $parent = [IO.Path]::GetFullPath([IO.Path]::GetTempPath()).TrimEnd([IO.Path]::DirectorySeparatorChar)
    $resolved = (Resolve-Path -LiteralPath $workRoot).ProviderPath
    if ((Split-Path -Parent $resolved).TrimEnd([IO.Path]::DirectorySeparatorChar) -ieq $parent -and
        (Split-Path -Leaf $resolved) -cmatch '^stage_a_mock_[0-9a-f]{32}$') {
        Remove-Item -LiteralPath $resolved -Recurse -Force
    }
}
