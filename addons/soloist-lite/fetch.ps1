param(
    [Parameter(Mandatory)][ValidateSet('arm32', 'arm64')][string] $Architecture,
    [Parameter(Mandatory)][string] $Output
)
$ErrorActionPreference = 'Stop'
if (Test-Path -LiteralPath $Output) { throw 'Choose a new output archive.' }
$uri = "https://soloist-builds.spotifycdn.com/soloist_release_$Architecture.tar.gz"
$file = [IO.Path]::GetFullPath($Output)
$temp = "$file.$([Guid]::NewGuid().ToString('N')).part"
try {
    & curl.exe --fail --silent --show-error --proto '=https' --tlsv1.2 --max-time 120 -o $temp $uri
    if ($LASTEXITCODE -ne 0) { throw 'Spotify download failed.' }
    $entries = @(& tar -tzf $temp)
    if ($LASTEXITCODE -ne 0 -or $entries -notcontains 'soloist' -or $entries -notcontains 'THIRD_PARTY_LICENSES.txt') {
        throw 'The archive does not match the documented Spotify layout.'
    }
    [IO.File]::Move($temp, $file)
    Get-FileHash -LiteralPath $file -Algorithm SHA256
} finally {
    if (Test-Path -LiteralPath $temp -PathType Leaf) { Remove-Item -LiteralPath $temp }
}
