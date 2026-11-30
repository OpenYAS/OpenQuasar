# deployments/stop-server.ps1 - Graceful Stop for OpenQuasar Server
param(
    [int]$TimeoutSeconds = 8
)

$pidFile = Join-Path $PSScriptRoot "server.pid"

if (-not (Test-Path $pidFile)) {
    Write-Host "No server.pid found. Server does not appear to be running."
    exit 0
}

$rawContent = Get-Content $pidFile -Raw -ErrorAction SilentlyContinue
if (-not $rawContent) {
    Remove-Item $pidFile -Force -ErrorAction SilentlyContinue
    exit 0
}

$targetPid = $null
$expectedExe = $null
$expectedStartTime = $null
$configFile = $null
$listenPort = 8080

try {
    $pidObj = $rawContent | ConvertFrom-Json -ErrorAction Stop
    $targetPid = $pidObj.pid
    $expectedExe = $pidObj.exe
    $expectedStartTime = $pidObj.startTime
    $configFile = $pidObj.config
    if ($pidObj.port) {
        $listenPort = [int]$pidObj.port
    }
} catch {
    $trimmed = $rawContent.Trim()
    if ($trimmed -match '^\d+$') {
        $targetPid = [int]$trimmed
    }
}

if (-not $targetPid) {
    Write-Warning "Invalid PID content in $pidFile: $rawContent"
    Remove-Item $pidFile -Force -ErrorAction SilentlyContinue
    exit 0
}

$proc = Get-Process -Id ([int]$targetPid) -ErrorAction SilentlyContinue
if (-not $proc) {
    Write-Host "Server process PID $targetPid is no longer running."
    Remove-Item $pidFile -Force -ErrorAction SilentlyContinue
    exit 0
}

# Verify process name matches expected server binary to prevent killing unintended processes
if (-not ($proc.ProcessName -like "*openquasar*" -or $proc.ProcessName -like "*server*")) {
    Write-Warning "Process PID $targetPid is '$($proc.ProcessName)', not OpenQuasar Server. Refusing to stop."
    exit 1
}

# Verify full path if recorded in pid metadata
if ($expectedExe) {
    $actualExe = $null
    try {
        $actualExe = $proc.MainModule.FileName
    } catch {
        # Access denied or 32/64 bit mismatch on MainModule
    }
    if ($actualExe -and ($actualExe.ToLower() -ne $expectedExe.ToLower())) {
        Write-Warning "Process PID $targetPid executable path '$actualExe' does not match recorded '$expectedExe'. Refusing to stop."
        exit 1
    }
}

# Verify start time if recorded in pid metadata
if ($expectedStartTime) {
    $actualStartTime = $proc.StartTime.ToString("o")
    if ($actualStartTime -ne $expectedStartTime) {
        Write-Warning "Process PID $targetPid start time '$actualStartTime' does not match recorded '$expectedStartTime'. Process may have been recycled. Refusing to stop."
        exit 1
    }
}

Write-Host "Requesting graceful shutdown for OpenQuasar Server PID $targetPid..."

# Attempt graceful shutdown via admin HTTP endpoint
$shutdownSent = $false
$adminKey = $env:OPENQUASAR_ADMIN_KEY

if (-not $configFile) {
    $configFile = Join-Path $PSScriptRoot "production-server.yaml"
}
if (Test-Path $configFile) {
    $cfgText = Get-Content $configFile -Raw -ErrorAction SilentlyContinue
    if (-not $adminKey -and $cfgText -match 'admin_key:\s*["'']?([^"''\r\n]+)["'']?') {
        $adminKey = $matches[1]
    }
    if ($cfgText -match 'listen:\s*["'']?(?:[^:]*:)?(\d+)["'']?') {
        $listenPort = [int]$matches[1]
    }
}

if ($adminKey) {
    # If adminKey is comma-separated, take the first key
    $firstKey = $adminKey.Split(',')[0].Trim()
    try {
        $shutdownUrl = "http://127.0.0.1:$listenPort/api/v1/admin/shutdown"
        $resp = Invoke-RestMethod -Uri $shutdownUrl -Method Post -TimeoutSec 3 `
            -Headers @{ Authorization = "Bearer $firstKey" } -ErrorAction Stop
        if ($resp -and $resp.status -eq "shutting_down") {
            Write-Host "Graceful shutdown signal accepted by server: $($resp.message)"
            $shutdownSent = $true
        }
    } catch {
        Write-Host "Admin shutdown HTTP endpoint call skipped/failed: $($_.Exception.Message)"
    }
}

# Wait for process exit up to $TimeoutSeconds
$sw = [System.Diagnostics.Stopwatch]::StartNew()
$exited = $false
while ($sw.Elapsed.TotalSeconds -lt $TimeoutSeconds) {
    if ($proc.HasExited) {
        $exited = $true
        break
    }
    Start-Sleep -Milliseconds 250
}

if (-not $exited -and -not $proc.HasExited) {
    Write-Warning "Server PID $targetPid did not terminate gracefully within $TimeoutSeconds seconds. Forcing termination..."
    Stop-Process -Id ([int]$targetPid) -Force -ErrorAction SilentlyContinue
}

Remove-Item $pidFile -Force -ErrorAction SilentlyContinue
Write-Host "OpenQuasar Server PID $targetPid stopped successfully."
