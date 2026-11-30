[CmdletBinding(DefaultParameterSetName='Whisper')]
param(
    [Parameter(Mandatory, ParameterSetName='Whisper')][string]$WhisperExe,
    [Parameter(Mandatory, ParameterSetName='Whisper')][string]$WhisperModel,
    [Parameter(ParameterSetName='Whisper')][switch]$WarmWhisper,
    [Parameter(Mandatory, ParameterSetName='Vosk')][string]$VoskPython,
    [Parameter(Mandatory, ParameterSetName='Vosk')][string]$VoskModel,
    [Parameter(Mandatory)][string]$PiperPython,
    [Parameter(Mandatory)][string]$PiperModel,
    [string]$InputWavs,
    [int]$ASRPort = 18881,
    [int]$TTSPort = 18882,
    [int]$ServerPort = 18883,
    [int]$Threads = 4
)
$ErrorActionPreference = 'Stop'
$repo = (Resolve-Path "$PSScriptRoot/../..").Path
$useVosk = $PSCmdlet.ParameterSetName -eq 'Vosk'
if ($useVosk) {
    $VoskPython = (Resolve-Path -LiteralPath $VoskPython).Path
    $VoskModel = (Resolve-Path -LiteralPath $VoskModel).Path
    $asrSettings = "backend: vosk_local`n  model: vosk-model-small-ru-0.22"
} else {
    $WhisperExe = (Resolve-Path -LiteralPath $WhisperExe).Path
    $WhisperModel = (Resolve-Path -LiteralPath $WhisperModel).Path
    $asrSettings = 'backend: whisper_cpp'
}
$PiperPython = (Resolve-Path -LiteralPath $PiperPython).Path
$PiperModel = (Resolve-Path -LiteralPath $PiperModel).Path
$voice = [IO.Path]::GetFileNameWithoutExtension($PiperModel)
if ($voice -notmatch '^[a-zA-Z0-9_-]+$') { throw 'Use a Piper model with a standard voice filename' }
$run = Join-Path ([IO.Path]::GetTempPath()) ("oq-local-voice-" + [Guid]::NewGuid().ToString('N'))
New-Item -ItemType Directory -Path $run | Out-Null
$out = New-Item -ItemType Directory -Path (Join-Path $run 'answers')
$token = [Guid]::NewGuid().ToString('N')
$admin = [Guid]::NewGuid().ToString('N')
$configPath = Join-Path $run 'server.yaml'
@"
listen: 127.0.0.1:$ServerPort
database_path: ":memory:"
auth:
  admin_key: "$admin"
  open_registration: false
  devices:
    voice-lab: "$token"
asr:
  enabled: true
  $asrSettings
  base_url: "http://127.0.0.1:$ASRPort"
  language: ru
  allow_loopback: true
  allowed_devices: [voice-lab]
  allowed_profiles: [local_ru]
  default_profile: local_ru
  max_concurrent: 1
tts:
  enabled: true
  base_url: "http://127.0.0.1:$TTSPort/v1"
  model: piper
  voice: "$voice"
  allow_loopback: true
  allowed_devices: [voice-lab]
  allowed_profiles: [local_ru]
  default_profile: local_ru
  max_concurrent: 1
"@ | Set-Content -LiteralPath $configPath -Encoding utf8

function Start-LabProcess($Name, $File, $Arguments) {
    Start-Process -FilePath $File -ArgumentList $Arguments -WorkingDirectory $run -PassThru -WindowStyle Hidden `
        -RedirectStandardOutput (Join-Path $run "$Name.out.log") `
        -RedirectStandardError (Join-Path $run "$Name.err.log")
}

function Wait-LabProcess($Process, $URL) {
    $deadline = [DateTime]::UtcNow.AddSeconds(45)
    while ([DateTime]::UtcNow -lt $deadline) {
        if ($Process.HasExited) { throw "Process $($Process.Id) exited. See logs in $run" }
        try {
            $response = Invoke-WebRequest -UseBasicParsing -Uri $URL -TimeoutSec 2
            if ($response.StatusCode -eq 200 -and !$Process.HasExited) { return }
        } catch { Start-Sleep -Milliseconds 250 }
    }
    throw "Timed out waiting for $URL. See logs in $run"
}

function Warm-Whisper {
    # One second of generated PCM16LE silence. No microphone or user audio.
    $wav = [byte[]]::new(32044)
    $header = [byte[]](82,73,70,70,36,125,0,0,87,65,86,69,102,109,116,32,16,0,0,0,1,0,1,0,
        128,62,0,0,0,125,0,0,2,0,16,0,100,97,116,97,0,125,0,0)
    $header.CopyTo($wav, 0)
    $silence = Join-Path $run 'warmup.wav'
    [IO.File]::WriteAllBytes($silence, $wav)
    $timer = [Diagnostics.Stopwatch]::StartNew()
    $url = "http://127.0.0.1:$ASRPort/inference"
    curl.exe --fail --silent --show-error --max-time 90 --form "file=@$silence" --form 'response_format=json' $url | Out-Null
    if ($LASTEXITCODE) { throw "Whisper warm-up failed. See logs in $run" }
    'Whisper warm-up={0:N2}s' -f $timer.Elapsed.TotalSeconds
}

$processes = @{}
$pidPaths = @{ piper = (Join-Path $run 'piper.pid'); asr = (Join-Path $run 'vosk.pid') }
$envNames = 'OQ_LOCAL_VOICE_URL', 'OQ_LOCAL_VOICE_TOKEN', 'OQ_LOCAL_VOICE_INPUTS', 'OQ_LOCAL_VOICE_OUTPUTS'
$previousEnv = @{}
foreach ($name in $envNames) { $previousEnv[$name] = [Environment]::GetEnvironmentVariable($name) }
Push-Location $repo
try {
    $serverExe = Join-Path $run 'openquasar-server.exe'
    go build -o $serverExe ./server/cmd/openquasar-server
    if ($LASTEXITCODE) { throw 'OpenQuasar Server build failed' }

    $piperAdapter = Join-Path $PSScriptRoot 'piper_http.py'
    $piperArgs = @(('"' + $piperAdapter + '"'), '--model', ('"' + $PiperModel + '"'), '--port', $TTSPort,
        '--pid-file', ('"' + $pidPaths.piper + '"'))
    if ($InputWavs) {
        $InputWavs = (Resolve-Path -LiteralPath $InputWavs).Path
    } else {
        $InputWavs = Join-Path $run 'synthetic-inputs'
        $piperArgs += @('--prepare-inputs', ('"' + $InputWavs + '"'))
    }
    if ($useVosk) {
        $processes.asr = Start-LabProcess 'vosk' $VoskPython @(
            ('"' + (Join-Path $PSScriptRoot 'vosk_http.py') + '"'), '--port', $ASRPort,
            '--model', ('"' + $VoskModel + '"'), '--pid-file', ('"' + $pidPaths.asr + '"')
        )
        $asrHealth = '/health'
    } else {
        $processes.asr = Start-LabProcess 'whisper' $WhisperExe @(
            '--host', '127.0.0.1', '--port', $ASRPort, '--language', 'ru', '--threads', $Threads,
            '--model', ('"' + $WhisperModel + '"')
        )
        $asrHealth = '/'
    }
    $processes.piper = Start-LabProcess 'piper' $PiperPython $piperArgs
    $processes.openquasar = Start-LabProcess 'openquasar' $serverExe @('-config', ('"' + $configPath + '"'), '-mode', 'native')
    Wait-LabProcess $processes.asr "http://127.0.0.1:${ASRPort}$asrHealth"
    if ($WarmWhisper) { Warm-Whisper }
    Wait-LabProcess $processes.piper "http://127.0.0.1:$TTSPort/health"
    Wait-LabProcess $processes.openquasar "http://127.0.0.1:$ServerPort/api/v1/health"

    $env:OQ_LOCAL_VOICE_URL = "http://127.0.0.1:$ServerPort"
    $env:OQ_LOCAL_VOICE_TOKEN = $token
    $env:OQ_LOCAL_VOICE_INPUTS = $InputWavs
    $env:OQ_LOCAL_VOICE_OUTPUTS = $out.FullName
    go test -count=1 -v ./client/pkg/alice -run '^TestLocalVoiceWithWhisperAndPiper$'
    if ($LASTEXITCODE) { throw 'Local voice scenario failed' }
} finally {
    foreach ($name in $envNames) { [Environment]::SetEnvironmentVariable($name, $previousEnv[$name]) }
    foreach ($name in $processes.Keys) {
        $process = $processes[$name]
        $worker = $process
        if ($pidPaths.ContainsKey($name) -and (Test-Path -LiteralPath $pidPaths[$name])) {
            $workerPID = [int](Get-Content -LiteralPath $pidPaths[$name] -Raw)
            $worker = Get-Process -Id $workerPID -ErrorAction SilentlyContinue
        }
        if ($worker -and !$worker.HasExited) {
            $worker.Refresh()
            '{0} CPU={1:N2}s peak working set={2:N1} MiB' -f $name, $worker.TotalProcessorTime.TotalSeconds, ($worker.PeakWorkingSet64 / 1MB)
        }
        if (!$process.HasExited) {
            Stop-Process -Id $process.Id -ErrorAction SilentlyContinue
        }
        if ($worker -and $worker.Id -ne $process.Id -and !$worker.HasExited) {
            Stop-Process -Id $worker.Id -ErrorAction SilentlyContinue
        }
    }
    Pop-Location
    Write-Output "WAV and process logs: $run"
}
