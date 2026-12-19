param(
  [string]$Arch = "amd64",
  [string]$Version = "",
  [string]$OutDir = ""
)

$ErrorActionPreference = "Stop"

$RootDir = (Resolve-Path (Join-Path $PSScriptRoot "..\..")).Path
if ([string]::IsNullOrWhiteSpace($Version)) {
  $Version = (Get-Content (Join-Path $RootDir "VERSION") -Raw).Trim()
}
if ([string]::IsNullOrWhiteSpace($OutDir)) {
  $OutDir = Join-Path $RootDir "dist\packages"
}
New-Item -ItemType Directory -Path $OutDir -Force | Out-Null

$Commit = "unknown"
try {
  $Commit = (git -C $RootDir rev-parse --short HEAD 2>$null).Trim()
} catch {}
$BuildTime = (Get-Date).ToUniversalTime().ToString("yyyy-MM-ddTHH:mm:ssZ")
$LdFlags = "-s -w -X github.com/linlay/agent-exec-proxy/internal/buildinfo.Version=$Version -X github.com/linlay/agent-exec-proxy/internal/buildinfo.Commit=$Commit -X github.com/linlay/agent-exec-proxy/internal/buildinfo.BuildTime=$BuildTime"

$StageDir = Join-Path ([System.IO.Path]::GetTempPath()) ("exec-proxy-msi-" + [System.Guid]::NewGuid().ToString("N"))
New-Item -ItemType Directory -Path $StageDir -Force | Out-Null

try {
  $BinPath = Join-Path $StageDir "agent-exec-proxy.exe"
  $env:CGO_ENABLED = "0"
  $env:GOOS = "windows"
  $env:GOARCH = $Arch
  & go -C $RootDir build -trimpath -ldflags $LdFlags -o $BinPath ./cmd/agent-exec-proxy
  if ($LASTEXITCODE -ne 0) { exit $LASTEXITCODE }

  $WixArch = if ($Arch -eq "arm64") { "arm64" } else { "x64" }
  $OutMsi = Join-Path $OutDir "agent-exec-proxy-$Version-windows-$Arch.msi"
  $WxsPath = Join-Path $RootDir "packaging\windows\agent-exec-proxy.wxs"
  $ExampleCfg = Join-Path $RootDir "configs\proxy.example.json"

  & wix build $WxsPath `
    -arch $WixArch `
    -d "ProductVersion=$Version" `
    -d "BinaryPath=$BinPath" `
    -d "ExampleConfigPath=$ExampleCfg" `
    -o $OutMsi
  if ($LASTEXITCODE -ne 0) { exit $LASTEXITCODE }

  if (-not [string]::IsNullOrWhiteSpace($env:WINDOWS_SIGN_CERT_PFX)) {
    & signtool sign /fd SHA256 /f $env:WINDOWS_SIGN_CERT_PFX /p $env:WINDOWS_SIGN_CERT_PASSWORD /tr http://timestamp.digicert.com /td SHA256 $OutMsi
    if ($LASTEXITCODE -ne 0) { exit $LASTEXITCODE }
  }

  $Hash = (Get-FileHash -Path $OutMsi -Algorithm SHA256).Hash.ToLowerInvariant()
  "$Hash  $(Split-Path -Leaf $OutMsi)" | Set-Content -Path "$OutMsi.sha256" -Encoding ascii
  Write-Host "Built Windows MSI installer: $OutMsi"
} finally {
  Remove-Item -Recurse -Force $StageDir -ErrorAction SilentlyContinue
}
