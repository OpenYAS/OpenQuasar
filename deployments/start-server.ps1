# deployments/start-server.ps1 - OpenQuasar Server Production Launcher
param(
    [switch]$Foreground,
    [string]$Config,
    [string]$Exe
)

$rootDir = (Resolve-Path "$PSScriptRoot\..").Path

if (-not $Exe) {
    $candidateExes = @(
        (Join-Path $rootDir "bin\openquasar-server-release.exe"),
        (Join-Path $rootDir "bin\openquasar-server.exe"),
        (Join-Path $rootDir "openquasar-server.exe")
    )
    foreach ($cand in $candidateExes) {
        if (Test-Path $cand) {
            $Exe = $cand
            break
        }
    }
}

if (-not $Exe -or -not (Test-Path $Exe)) {
    Write-Error "OpenQuasar server executable not found. Checked bin\openquasar-server-release.exe"
    exit 1
}

if (-not $Config) {
    $Config = Join-Path $PSScriptRoot "production-server.yaml"
    if (-not (Test-Path $Config)) {
        $exampleConfig = Join-Path $PSScriptRoot "production-server.example.yaml"
        if (Test-Path $exampleConfig) {
            Write-Warning "production-server.yaml not found, falling back to production-server.example.yaml"
            $Config = $exampleConfig
        } else {
            Write-Error "Config file not found: $Config"
            exit 1
        }
    }
}

$logFileOut = Join-Path $PSScriptRoot "server.log"
$logFileErr = Join-Path $PSScriptRoot "server.err"
$pidFile = Join-Path $PSScriptRoot "server.pid"

if (Test-Path $pidFile) {
    $existingContent = Get-Content $pidFile -Raw -ErrorAction SilentlyContinue
    if ($existingContent) {
        $existingPid = $null
        try {
            $parsedJson = $existingContent | ConvertFrom-Json -ErrorAction Stop
            $existingPid = $parsedJson.pid
        } catch {
            if ($existingContent.Trim() -match '^\d+$') {
                $existingPid = [int]$existingContent.Trim()
            }
        }
        if ($existingPid) {
            $existingProc = Get-Process -Id ([int]$existingPid) -ErrorAction SilentlyContinue
            if ($existingProc -and ($existingProc.ProcessName -like "*openquasar*" -or $existingProc.ProcessName -like "*server*")) {
                Write-Host "OpenQuasar Server is already running with PID $existingPid"
                exit 0
            }
        }
    }
    Remove-Item $pidFile -Force -ErrorAction SilentlyContinue
}

# Determine server listen port from config or default
$listenPort = 8080
if (Test-Path $Config) {
    $cfgContent = Get-Content $Config -Raw -ErrorAction SilentlyContinue
    if ($cfgContent -match 'listen:\s*["'']?(?:[^:]*:)?(\d+)["'']?') {
        $listenPort = [int]$matches[1]
    }
}

if ($Foreground) {
    Write-Host "Starting OpenQuasar Server in foreground on port $listenPort..."
    & $Exe -config $Config -mode native
} else {
    Write-Host "Starting OpenQuasar Server in background (port $listenPort)..."
    $proc = Start-Process -FilePath $Exe -ArgumentList "-config `"$Config`" -mode native" `
        -RedirectStandardOutput $logFileOut -RedirectStandardError $logFileErr -PassThru

    $resolvedExe = (Resolve-Path $Exe).Path
    $resolvedConfig = (Resolve-Path $Config).Path
    $pidData = @{
        pid = $proc.Id
        exe = $resolvedExe
        startTime = $proc.StartTime.ToString("o")
        config = $resolvedConfig
        port = $listenPort
    } | ConvertTo-Json
    $pidData | Out-File -FilePath $pidFile -Encoding ascii
    Write-Host "OpenQuasar Server process started with PID $($proc.Id)"

    # Health check: verify real /api/v1/health endpoint up to 10 seconds
    $healthUrl = "http://127.0.0.1:$listenPort/api/v1/health"
    $sw = [System.Diagnostics.Stopwatch]::StartNew()
    $healthy = $false
    $lastErr = ""

    while ($sw.Elapsed.TotalSeconds -lt 10) {
        if ($proc.HasExited) {
            Write-Error "Server process PID $($proc.Id) exited prematurely with exit code $($proc.ExitCode)!"
            if (Test-Path $logFileErr) {
                Get-Content $logFileErr -Tail 20 | Write-Host
            }
            Remove-Item $pidFile -Force -ErrorAction SilentlyContinue
            exit 1
        }

        try {
            $resp = Invoke-RestMethod -Uri $healthUrl -TimeoutSec 2 -ErrorAction Stop
            if ($resp -and $resp.status -eq "ok") {
                $healthy = $true
                Write-Host "OpenQuasar Server health verified: status=ok, devices_online=$($resp.devices_online) (PID $($proc.Id))."
                break
            }
        } catch {
            $lastErr = $_.Exception.Message
        }

        Start-Sleep -Milliseconds 400
    }

    if (-not $healthy) {
        Write-Error "Server health check on $healthUrl failed within 10s: $lastErr"
        if (Test-Path $logFileErr) {
            Get-Content $logFileErr -Tail 20 | Write-Host
        }
        Remove-Item $pidFile -Force -ErrorAction SilentlyContinue
        exit 1
    }
}
