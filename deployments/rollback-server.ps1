# deployments/rollback-server.ps1 - Rollback to Previous OpenQuasar Server Version
param(
    [string]$BackupExe,
    [string]$Config
)

$rootDir = (Resolve-Path "$PSScriptRoot\..").Path

if (-not $BackupExe) {
    $candidateBackups = @(
        (Join-Path $rootDir "bin\oq-release-backup-66e1729\server-5588.exe"),
        (Join-Path $rootDir "bin\backup\openquasar-server.exe"),
        (Join-Path $rootDir "bin\openquasar-server-backup.exe")
    )
    foreach ($cand in $candidateBackups) {
        if (Test-Path $cand) {
            $BackupExe = $cand
            break
        }
    }
}

if (-not $BackupExe -or -not (Test-Path $BackupExe)) {
    Write-Error "Backup server executable not found! Checked candidate backup paths."
    exit 1
}

Write-Host "Found rollback executable: $BackupExe"

$backupDir = Join-Path $PSScriptRoot "backup"
if (-not (Test-Path $backupDir)) {
    New-Item -ItemType Directory -Path $backupDir -Force | Out-Null
}

# 1. Attempt online SQLite snapshot via admin endpoint before stopping
$pidFile = Join-Path $PSScriptRoot "server.pid"
if (Test-Path $pidFile) {
    $adminKey = $env:OPENQUASAR_ADMIN_KEY
    $listenPort = 8080
    if (-not $Config) {
        $Config = Join-Path $PSScriptRoot "production-server.yaml"
    }
    if (Test-Path $Config) {
        $cfgText = Get-Content $Config -Raw -ErrorAction SilentlyContinue
        if (-not $adminKey -and $cfgText -match 'admin_key:\s*["'']?([^"''\r\n]+)["'']?') {
            $adminKey = $matches[1]
        }
        if ($cfgText -match 'listen:\s*["'']?(?:[^:]*:)?(\d+)["'']?') {
            $listenPort = [int]$matches[1]
        }
    }
    if ($adminKey) {
        $firstKey = $adminKey.Split(',')[0].Trim()
        $timestamp = (Get-Date).ToString("yyyyMMdd_HHmmss")
        $targetSnapshot = Join-Path $backupDir "openquasar_online_snapshot_$timestamp.db"
        try {
            $resp = Invoke-RestMethod -Uri "http://127.0.0.1:$listenPort/api/v1/admin/backup" -Method Post `
                -Headers @{ Authorization = "Bearer $firstKey" } `
                -Body (@{ target_path = $targetSnapshot } | ConvertTo-Json) `
                -ContentType "application/json" -TimeoutSec 5 -ErrorAction Stop
            if ($resp -and $resp.status -eq "ok") {
                Write-Host "Online database backup created via VACUUM INTO: $targetSnapshot"
            }
        } catch {
            Write-Host "Online backup endpoint call skipped/failed ($($_.Exception.Message)), will use filesystem snapshot."
        }
    }
}

# 2. Gracefully stop running server
Write-Host "Stopping current server instance..."
& (Join-Path $PSScriptRoot "stop-server.ps1")

# 3. Database validation & integrity check
$dbDir = Join-Path $PSScriptRoot "data"
$dbCandidates = @(
    (Join-Path $PSScriptRoot "openquasar.db"),
    (Join-Path $dbDir "openquasar.db"),
    (Join-Path $rootDir "data\openquasar.db")
)
foreach ($dbFile in $dbCandidates) {
    if (Test-Path $dbFile) {
        Write-Host "Verifying SQLite database at $dbFile..."
        $walFile = "$dbFile-wal"
        $shmFile = "$dbFile-shm"
        if (Test-Path $walFile) {
            Write-Host "WAL file present: $walFile ($((Get-Item $walFile).Length) bytes)"
        }
        # Create a pre-rollback database backup snapshot if not already present
        $timestamp = (Get-Date).ToString("yyyyMMdd_HHmmss")
        $snapshotName = "openquasar_pre_rollback_$timestamp.db"
        Copy-Item -Path $dbFile -Destination (Join-Path $backupDir $snapshotName) -Force
        if (Test-Path $walFile) {
            Copy-Item -Path $walFile -Destination (Join-Path $backupDir "$snapshotName-wal") -Force
        }
        Write-Host "Database snapshot created: $snapshotName"

        # Basic SQLite header check: first 16 bytes must match "SQLite format 3\0"
        try {
            $bytes = [System.IO.File]::ReadAllBytes($dbFile)
            $header = [System.Text.Encoding]::ASCII.GetString($bytes, 0, [Math]::Min(16, $bytes.Length))
            if (-not $header.StartsWith("SQLite format 3")) {
                Write-Warning "Database header check warning: header is '$header'"
            } else {
                Write-Host "Database SQLite format header verified."
            }
        } catch {
            Write-Warning "Could not verify SQLite header: $($_.Exception.Message)"
        }
        break
    }
}

# 4. Start rollback server
Write-Host "Starting rollback server from $BackupExe..."
& (Join-Path $PSScriptRoot "start-server.ps1") -Exe $BackupExe -Config $Config
