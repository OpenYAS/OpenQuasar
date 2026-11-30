<#
.SYNOPSIS
    Stage A read-only Station Lite diagnostics over an existing ADB transport.

.DESCRIPTION
    -ListCommands prints the fixed probe list without launching ADB.
    -ConfirmRun YES is required to collect a report. -Serial selects an exact
    entry from adb devices. Without -Serial, exactly one entry is required.
    Only allowlisted observations are saved. Raw process output stays in memory.
    OutputDir defaults to station_lite_diag_<timestamp> in the current directory.
#>
[CmdletBinding()]
param(
    [string] $AdbPath = 'R:\Software\ADB\adb.exe',
    [string] $OutputDir = '',
    [string] $Serial = '',
    [ValidateRange(1, 120)]
    [int] $TimeoutSeconds = 15,
    [switch] $ListCommands,
    [string] $ConfirmRun = ''
)

Set-StrictMode -Version 2.0
$ErrorActionPreference = 'Stop'

# Keys are complete, literal shell commands. No caller or device data is
# substituted into them. Each regular expression selects only specific facts,
# never arbitrary text. 'facts' marks probes with a structured parser below.
$Probes = [ordered]@{
    'uname -m' = '^(?:aarch64|armv[5678]l|x86_64|i[3-6]86)$'
    'cat /proc/sys/kernel/osrelease' = '^(?<fact>[0-9]{1,3}\.[0-9]{1,3}\.[0-9]{1,3})(?:[-+][^ ]*)?$'
    'getconf LONG_BIT' = '^(?:32|64)$'
    'id -u' = '^[0-9]{1,6}$'
    'cat /proc/device-tree/model' = '^(?:Yandex Station Micro v1\.2|Amlogic A113X Station Micro)$'
    'getenforce' = '^(?:Enforcing|Permissive|Disabled)$'
    'cat /sys/fs/selinux/enforce' = '^[01]$'
    'cat /proc/meminfo' = '^(?:MemTotal|MemAvailable|MemFree|SwapTotal|SwapFree):\s+[0-9]{1,12}\s+kB$'
    'cat /proc/asound/cards' = '^(?<fact>[0-9]{1,3})\s+\['
    'cat /proc/asound/pcm' = '^(?<fact>[0-9]{2,3}-[0-9]{2,3}):'
    'ls /dev/snd/' = 'facts'
    'aplay -l' = 'facts'
    'arecord -l' = 'facts'
    "amixer get 'PDM Gain'" = 'facts'
    "amixer get 'SPK mute'" = 'facts'
    "amixer get 'Master'" = 'facts'
    'ls /sys/class/leds/' = 'facts'
    'grep -H . /sys/class/leds/micro:*/brightness' = '^/sys/class/leds/micro:(?:red|green|blue):ring[1-3]/brightness:[0-9]{1,3}$'
    'cat /proc/bus/input/devices' = 'facts'
    'ls /dev/input/' = 'facts'
    'ps -A -o PID,PPID,NAME' = 'facts'
    'fuser /dev/snd/*' = 'facts'
    'cat /proc/mounts' = 'facts'
    'df -k /data' = 'facts'
    'command -v amixer' = '^(?:/system/bin/|/system/xbin/|/usr/bin/|/bin/)?amixer$'
    'command -v aplay' = '^(?:/system/bin/|/system/xbin/|/usr/bin/|/bin/)?aplay$'
    'command -v arecord' = '^(?:/system/bin/|/system/xbin/|/usr/bin/|/bin/)?arecord$'
    'ls -d /system/vendor/quasar/led_util' = '^/system/vendor/quasar/led_util$'
    'ls -d /system/vendor/quasar/ledpatterns' = '^/system/vendor/quasar/ledpatterns$'
    'ls -d /system/vendor/quasar/set_volume.sh' = '^/system/vendor/quasar/set_volume\.sh$'
    'ls -d /data/openquasar' = '^/data/openquasar$'
}

$SerialPattern = '\A[A-Za-z0-9_.:\[\]-]{1,255}\z'
$OutputLimit = 256KB

function Clear-PtyArtifacts {
    param([string] $Text)

    if ([string]::IsNullOrEmpty($Text)) { return $Text }
    # Strip ANSI escape sequences (CSI, OSC, and 2-byte escape sequences)
    $sanitized = $Text -replace '\x1B(?:\[[0-?]*[ -/]*[@-~]|\].*?(?:\x07|\x1B\\)|[@-Z\\-_]|[()][A-Z0-2])', ''
    # Strip C0 control characters and DEL, preserving \t (9), \n (10)
    $sanitized = $sanitized -replace '[\x00-\x08\x0B\x0C\x0E-\x1F\x7F]', ''
    # Normalize PTY CR/LF permutations (\r\r\n, \r\n, lone \r) into standard \n
    $sanitized = $sanitized -replace '\r+\n', "`n" -replace '\r', "`n"
    return $sanitized
}

function Get-CommandFailureReason {
    param([string] $Stdout, [string] $Stderr)

    $combined = ($Stderr + "`n" + $Stdout).Trim()
    if ($combined -match '(?im)\b(?:command\s+)?not found\b') { return 'not found' }
    if ($combined -match '(?im)\bNo such file or directory\b') { return 'No such file or directory' }
    if ($combined -match '(?im)\bcan''t open\b') { return 'cannot open file' }
    if ($combined -match '(?im)\bPermission denied\b') { return 'Permission denied' }
    if ($combined -match '(?im)\binvalid option\b') { return 'invalid option' }
    return ''
}

function Invoke-ProbeProcess {
    param([string] $Executable, [string] $Target, [string] $Command = '')

    if ($Command -ceq '') {
        $arguments = 'devices'
    } else {
        if ($Target -cnotmatch $SerialPattern -or -not ($Probes.Keys -ccontains $Command) -or
            $Command -cnotmatch '\A[A-Za-z0-9_./:,*'' -]+\z') {
            throw 'Refusing an unknown probe or invalid argument.'
        }
        # Only these restricted alphabets cross the Windows native argument
        # boundary. Outer quotes form one argv element; single quotes inside
        # that element are POSIX quoting for the remote amixer argument.
        $arguments = '-s "' + $Target + '" shell "' + $Command + '"'
    }

    $psi = New-Object System.Diagnostics.ProcessStartInfo
    $psi.FileName = $Executable
    $psi.Arguments = $arguments
    $psi.UseShellExecute = $false
    $psi.RedirectStandardInput = $true
    $psi.RedirectStandardOutput = $true
    $psi.RedirectStandardError = $true
    $psi.CreateNoWindow = $true

    $proc = New-Object System.Diagnostics.Process
    $proc.StartInfo = $psi
    $started = $false
    $channels = @()
    $status = 'ADB_ERROR'
    $exitCode = $null
    $clock = [Diagnostics.Stopwatch]::StartNew()
    try {
        $started = $proc.Start()
        if ($started) {
            $proc.StandardInput.Close()
            foreach ($reader in @($proc.StandardOutput, $proc.StandardError)) {
                $buffer = New-Object char[] 4096
                $channels += [pscustomobject]@{
                    Reader = $reader
                    Buffer = $buffer
                    Text = New-Object Text.StringBuilder
                    Pending = $reader.ReadAsync($buffer, 0, $buffer.Length)
                }
            }
            $status = 'TIMEOUT'
            while ($clock.ElapsedMilliseconds -lt ($TimeoutSeconds * 1000)) {
                foreach ($channel in $channels) {
                    if ($null -eq $channel.Pending -or -not $channel.Pending.IsCompleted) { continue }
                    $n = $channel.Pending.GetAwaiter().GetResult()
                    if ($n -eq 0) {
                        $channel.Pending = $null
                    } elseif ($channel.Text.Length + $n -gt $OutputLimit) {
                        $status = 'OUTPUT_LIMIT'
                        break
                    } else {
                        [void]$channel.Text.Append($channel.Buffer, 0, $n)
                        $channel.Pending = $channel.Reader.ReadAsync($channel.Buffer, 0, $channel.Buffer.Length)
                    }
                }
                if ($status -eq 'OUTPUT_LIMIT') { break }
                if ($proc.WaitForExit(0) -and $null -eq $channels[0].Pending -and $null -eq $channels[1].Pending) {
                    $exitCode = $proc.ExitCode
                    $status = 'EXITED'
                    break
                }
                Start-Sleep -Milliseconds 10
            }
        }
    } catch {
        # Native exceptions may contain paths or arguments. Only publish status.
        $status = 'ADB_ERROR'
    } finally {
        if ($started -and $status -ne 'EXITED') {
            # Stop only this local client. Do not kill the server or its tree.
            try {
                if (-not $proc.HasExited) { $proc.Kill() }
                [void]$proc.WaitForExit(1000)
            } catch {}
        }
        foreach ($channel in $channels) {
            try { $channel.Reader.Dispose() } catch {}
        }
        $proc.Dispose()
    }

    $stdout = ''
    $stderr = ''
    if ($status -eq 'EXITED') {
        $stdout = Clear-PtyArtifacts $channels[0].Text.ToString()
        $stderr = Clear-PtyArtifacts $channels[1].Text.ToString()
    }
    [pscustomobject]@{ Status = $status; ExitCode = $exitCode; Stdout = $stdout; Stderr = $stderr }
}

function Get-TransportState {
    param([string] $Text)

    $cleaned = Clear-PtyArtifacts $Text
    if ($cleaned -match '(?im)^(?:adb(?:\.exe)?:\s*)?(?:error:\s*)?device\s+(?:[^\r\n]*\s)?offline\b') { return 'OFFLINE' }
    if ($cleaned -match '(?im)^(?:adb(?:\.exe)?:\s*)?(?:error:\s*)?device\s+(?:[^\r\n]*\s)?unauthorized\b') { return 'UNAUTHORIZED' }
    if ($cleaned -match '(?im)^(?:adb(?:\.exe)?:|error:|no devices/emulators found\b|device .*not found\b)') { return 'ADB_ERROR' }
    return ''
}

function Get-Observations {
    param([string] $Command, [string] $Text)

    $cleaned = Clear-PtyArtifacts $Text

    if ($Command -ceq 'cat /proc/bus/input/devices') {
        foreach ($block in ($cleaned -split '\n[ \t]*\n')) {
            $nameMatch = [regex]::Match($block, '(?m)^N: Name="([A-Za-z0-9_ . -]{1,64})"$')
            $handlerMatch = [regex]::Match($block, '(?m)^H: Handlers=(?:[A-Za-z0-9_]+ )*(event[0-9]{1,4})(?: [A-Za-z0-9_]+)*[ \t]*$')
            if ($nameMatch.Success -and $handlerMatch.Success) {
                $devName = $nameMatch.Groups[1].Value
                if ($devName -notmatch '(?i)secret|password|bearer|token|private') {
                    '{0} {1}' -f $devName, $handlerMatch.Groups[1].Value
                }
            }
        }
        return
    }

    foreach ($row in ($cleaned -split '\n')) {
        $line = $row.Trim().TrimEnd([char]0)
        if ([string]::IsNullOrWhiteSpace($line)) { continue }

        if ($Probes[$Command] -cne 'facts') {
            if ($line -cmatch $Probes[$Command]) {
                if ($Matches.ContainsKey('fact')) { $Matches['fact'] } else { $Matches[0] }
            }
            continue
        }
        switch -CaseSensitive ($Command) {
            'ls /dev/snd/' {
                foreach ($token in ($line -split '\s+')) {
                    if ($token -cmatch '^(?:controlC[0-9]{1,3}|pcmC[0-9]{1,3}D[0-9]{1,3}[cp]|timer|seq)$') {
                        $token
                    }
                }
            }
            'ls /sys/class/leds/' {
                foreach ($token in ($line -split '\s+')) {
                    if ($token -cmatch '^micro:(?:red|green|blue):ring[1-3]$') {
                        $token
                    }
                }
            }
            'ls /dev/input/' {
                foreach ($token in ($line -split '\s+')) {
                    if ($token -cmatch '^event[0-9]{1,4}$') {
                        $token
                    }
                }
            }
            { $_ -ceq 'aplay -l' -or $_ -ceq 'arecord -l' } {
                if ($line -cmatch '^card ([0-9]{1,3}):[^,]*, device ([0-9]{1,3}):') { "card $($Matches[1]) device $($Matches[2])" }
            }
            { $_.StartsWith('amixer get ', [StringComparison]::Ordinal) } {
                if ($line -cmatch '^Simple mixer control ''(PDM Gain|SPK mute|Master)'',[0-9]{1,3}$') {
                    if ($Command -ceq "amixer get '$($Matches[1])'") { $Matches[0] }
                } elseif ($line -cmatch '^Limits: (?:Playback |Capture )?([0-9]{1,6}) - ([0-9]{1,6})$') {
                    "limits $($Matches[1])..$($Matches[2])"
                } elseif ($line -cmatch '^(?:Mono|Front Left|Front Right): (?:Playback|Capture) ([0-9]{1,6})(?: \[[0-9]{1,3}%\])?(?: \[-?[0-9]{1,4}(?:\.[0-9]{1,2})?dB\])?(?: \[(?:on|off)\])?$') {
                    $Matches[0]
                } elseif ($line -cmatch '^(?:Mono|Front Left|Front Right): (?:Playback |Capture )?\[(?:on|off)\]$' -or
                          $line -cmatch '^Item[0-9]{1,2}: ''(?:on|off|mute|unmute)''$') {
                    $Matches[0]
                } elseif ($line -cmatch '^; type=INTEGER,values=[0-9]{1,3},min=([0-9]{1,6}),max=([0-9]{1,6}),step=[0-9]{1,6}$') {
                    "limits $($Matches[1])..$($Matches[2])"
                } elseif ($line -cmatch '^: values=(?:[0-9]{1,6}|on|off|mute|unmute)(?:,[0-9]{1,6})?$') {
                    $Matches[0]
                }
            }
            'ps -A -o PID,PPID,NAME' {
                if ($line -cmatch '^([0-9]{1,7})\s+([0-9]{1,7})\s+(?:\[?)(?:[A-Za-z0-9_./-]+/)?([A-Za-z0-9_.-]{1,64})(?:\]?)$') {
                    $procId = $Matches[1]
                    $ppId = $Matches[2]
                    $pName = $Matches[3]
                    if ($pName -notmatch '(?i)secret|password|bearer|token') {
                        $script:ProcessTable[$procId] = $pName
                        "PID=$procId PPID=$ppId $pName"
                    }
                }
            }
            'fuser /dev/snd/*' {
                if ($line -cmatch '^(?:[0-9]{1,7}[a-zA-Z]?[ \t]+)*[0-9]{1,7}[a-zA-Z]?$') {
                    foreach ($tok in ($line -split '\s+')) {
                        if ($tok -cmatch '^([0-9]{1,7})') {
                            $targetPid = $Matches[1]
                            if ($script:ProcessTable.ContainsKey($targetPid)) {
                                "PID: $targetPid ($($script:ProcessTable[$targetPid]))"
                            } else {
                                "PID: $targetPid"
                            }
                        }
                    }
                }
            }
            'cat /proc/mounts' {
                if ($line -cmatch '^\S+\s+(/\S*)\s+(\S+)\s+([^ \t]+)\s+[0-9]+\s+[0-9]+$') {
                    $location = $Matches[1]
                    $options = $Matches[3] -split ','
                    if ($location -cmatch '^/(?:data|system|bkupgrade|tmp)?$') {
                        $mode = if ($options -ccontains 'ro') { 'ro' } elseif ($options -ccontains 'rw') { 'rw' } else { 'rw' }
                        $noexec = if ($options -ccontains 'noexec') { 'noexec' } else { '(noexec not listed)' }
                        "$location $mode $noexec"
                    }
                }
            }
            'df -k /data' {
                if ($line -cmatch '[0-9]{1,12}\s+[0-9]{1,12}\s+([0-9]{1,12})\s+[0-9]{1,3}%\s+(/\S*)$') {
                    "available KiB: $($Matches[1])"
                }
            }
        }
    }
}

if ($ListCommands) {
    $Probes.Keys
    exit 0
}
if ($ConfirmRun -cne 'YES') {
    Write-Host 'Stage A requires -ConfirmRun YES. Use -ListCommands for offline inspection.'
    exit 2
}
if ($Serial -ne '' -and $Serial -cnotmatch $SerialPattern) {
    Write-Host 'Invalid -Serial.'
    exit 2
}
try {
    $adbFile = Get-Item -LiteralPath $AdbPath
    if ($adbFile -isnot [IO.FileInfo] -or $adbFile.Extension -ine '.exe') { throw 'Expected ADB executable.' }
} catch {
    Write-Host 'ADB executable not found or invalid.'
    exit 2
}

$inventory = Invoke-ProbeProcess -Executable $adbFile.FullName
if ($inventory.Status -ne 'EXITED' -or $inventory.ExitCode -ne 0) {
    $state = if ($inventory.Status -eq 'EXITED') { 'ADB_ERROR' } else { $inventory.Status }
    Write-Host "adb devices failed ($state). No shell probes ran."
    exit 4
}
$state = Get-TransportState ($inventory.Stdout + [Environment]::NewLine + $inventory.Stderr)
if ($state -ne '') {
    Write-Host "adb devices failed ($state). No shell probes ran."
    exit 4
}
$devices = @()
$header = $false
foreach ($rawLine in ($inventory.Stdout -split '\r?\n')) {
    $line = $rawLine.Trim()
    if ($line -ceq 'List of devices attached') { $header = $true; continue }
    if ([string]::IsNullOrWhiteSpace($line)) { continue }
    if (-not $header -or $line -cnotmatch '^([A-Za-z0-9_.:\[\]-]{1,255})[ \t]+(device|offline|unauthorized|recovery|sideload|bootloader|authorizing|no permissions)(?:[ \t].*)?$') {
        Write-Host 'Unexpected adb devices output. No shell probes ran.'
        exit 4
    }
    $devices += [pscustomobject]@{ Serial = $Matches[1]; State = $Matches[2] }
}
$selected = @($devices | Where-Object { $Serial -ceq '' -or $_.Serial -ceq $Serial })
if (-not $header -or $selected.Count -ne 1) {
    Write-Host 'No unique target from adb devices. Specify the exact -Serial when multiple devices are listed.'
    exit 4
}
if ($selected[0].State -cne 'device') {
    Write-Host "Target state: $($selected[0].State). No shell probes ran."
    exit 4
}
$target = $selected[0].Serial

if ($OutputDir -eq '') {
    $OutputDir = Join-Path (Get-Location) ('station_lite_diag_' + (Get-Date -Format 'yyyyMMdd_HHmmss_fff'))
}
try {
    $provider = $null
    $drive = $null
    $directory = $ExecutionContext.SessionState.Path.GetUnresolvedProviderPathFromPSPath($OutputDir, [ref]$provider, [ref]$drive)
    if ($provider.Name -ne 'FileSystem') { throw 'Expected a filesystem path.' }
    [void][IO.Directory]::CreateDirectory($directory)
    $reportPath = Join-Path $directory 'STATION_LITE_RO_DIAG.md'
    # Reserve the report without overwriting a file from a previous run.
    $reportFile = [IO.File]::Open($reportPath, [IO.FileMode]::CreateNew, [IO.FileAccess]::Write)
} catch {
    Write-Host 'Cannot create the local report. Use a new output directory.'
    exit 2
}

$report = New-Object Text.StringBuilder
[void]$report.AppendLine('# Station Lite Stage A (read-only)')
[void]$report.AppendLine(('- Date: ' + (Get-Date -Format 'yyyy-MM-dd HH:mm:ss')))
$complete = $true
$script:ProcessTable = @{}
try {
    foreach ($probe in $Probes.Keys) {
        $res = Invoke-ProbeProcess -Executable $adbFile.FullName -Target $target -Command $probe
        [void]$report.AppendLine()
        [void]$report.AppendLine("## $probe")
        $state = $res.Status
        if ($state -eq 'EXITED') {
            $state = Get-TransportState ($res.Stderr + [Environment]::NewLine + $res.Stdout)
        }
        if ($state -ne '') {
            [void]$report.AppendLine($state)
            $complete = $false
            break
        }
        if ($res.ExitCode -ne 0) {
            [void]$report.AppendLine("COMMAND_FAILED: UNAVAILABLE (exit $($res.ExitCode))")
        } else {
            $failureReason = Get-CommandFailureReason -Stdout $res.Stdout -Stderr $res.Stderr
            if ($failureReason -ne '') {
                [void]$report.AppendLine("COMMAND_FAILED ($failureReason)")
            } elseif ([string]::IsNullOrWhiteSpace($res.Stdout)) {
                [void]$report.AppendLine('EMPTY')
            } else {
                $observations = @(Get-Observations -Command $probe -Text $res.Stdout)
                if ($observations.Count -gt 0) {
                    [void]$report.AppendLine('VALID')
                    foreach ($fact in $observations) { [void]$report.AppendLine("    $fact") }
                } else {
                    [void]$report.AppendLine('FILTERED (no recognized observations)')
                }
            }
        }
    }
    [void]$report.AppendLine()
    if ($complete) { [void]$report.AppendLine('Run status: COMPLETE (review observations before Stage B)') }
    else { [void]$report.AppendLine('Run status: PARTIAL (transport or process failure)') }
    $bytes = [Text.Encoding]::UTF8.GetBytes($report.ToString())
    $reportFile.Write($bytes, 0, $bytes.Length)
    $reportFile.Flush()
} catch {
    Write-Host 'Cannot finish the local report.'
    exit 2
} finally {
    $reportFile.Dispose()
}
if (-not $complete) {
    Write-Host "Stage A stopped ($state). See the partial report."
    exit 4
}
Write-Host 'Stage A finished. See STATION_LITE_RO_DIAG.md in the output directory.'
exit 0
