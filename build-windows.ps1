# Build the Windows binary next to routing.yml and .env.
# Usage (PowerShell): powershell -ExecutionPolicy Bypass -File .\build-windows.ps1
$ErrorActionPreference = 'Stop'
Push-Location $PSScriptRoot
try {
    go build -trimpath -o mikrotik-routing.exe ./cmd/mikrotik-routing
    Write-Host ("built: " + (Join-Path $PSScriptRoot 'mikrotik-routing.exe'))
} finally {
    Pop-Location
}
