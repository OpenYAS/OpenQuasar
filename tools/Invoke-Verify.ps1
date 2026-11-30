[CmdletBinding()]
param(
    [ValidateSet('Test', 'E2E', 'Vet', 'Build')]
    [string]$Target = 'Test',
    [string[]]$Packages = @('./...')
)
$ErrorActionPreference = 'Stop'

Push-Location (Join-Path $PSScriptRoot '..')
try {
    switch ($Target) {
        Test  { go test @Packages -count=1 }
        E2E   { go test ./tests/e2e/ -v -count=1 }
        Vet   { go vet @Packages }
        Build {
            $env:GOWORK = "off"
            go run ./tools/package -check-yass
            if ($LASTEXITCODE -ne 0) { exit $LASTEXITCODE }
            go build @Packages
        }
    }
    exit $LASTEXITCODE
} finally {
    Pop-Location
}
