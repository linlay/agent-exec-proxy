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
  if ($env:ENV_ZIP -and $env:ENV_NAME) { throw "Choose either ENV_ZIP or ENV_NAME" }
  $Target = if ($env:ENV_NAME) { $env:ENV_NAME } else { "zenmind" }
  if ($Target -notin @("zenmind", "cutej-dev", "cutej-prod")) { throw "Unknown environment" }
  $ProfilePath = if ($env:ENV_ZIP) { (Resolve-Path -LiteralPath $env:ENV_ZIP).Path } else { Join-Path $RootDir "internal\config\env.$Target.json" }
  $Profile = & go -C $RootDir run ./tools/packenv -stage $StageDir $ProfilePath
  if ($LASTEXITCODE -ne 0) { exit $LASTEXITCODE }
  $Product = [IO.File]::ReadAllText((Join-Path $StageDir "product-name"))
  $Deployment = [IO.File]::ReadAllText((Join-Path $StageDir "environment-id"))
  $Suffix = if ($Deployment -and $Deployment -ne "zenmind") { "-$Deployment" } else { "" }
  $LdFlags += " -X github.com/linlay/agent-exec-proxy/internal/config.bundledOverride=$Profile"
  $BinPath = Join-Path $StageDir "agent-exec-proxy.exe"
  $env:CGO_ENABLED = "0"
  $env:GOOS = "windows"
  $env:GOARCH = $Arch
  & go -C $RootDir build -trimpath -ldflags $LdFlags -o $BinPath ./cmd/agent-exec-proxy
  if ($LASTEXITCODE -ne 0) { exit $LASTEXITCODE }

  $WixArch = if ($Arch -eq "arm64") { "arm64" } else { "x64" }
  $OutMsi = Join-Path $OutDir "$Product$Suffix-$Version-windows-$Arch.msi"
  $WxsPath = Join-Path $RootDir "packaging\windows\agent-exec-proxy.wxs"
  $ExampleCfg = Join-Path $StageDir "proxy.example.json"

  & wix build $WxsPath `
    -arch $WixArch `
    -d "ProductName=$Product" `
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
  [IO.File]::WriteAllText("$OutMsi.sha256", "$Hash  $(Split-Path -Leaf $OutMsi)`n", [Text.UTF8Encoding]::new($false))
  Write-Host "Built Windows MSI installer: $OutMsi"
} finally {
  Remove-Item -Recurse -Force $StageDir -ErrorAction SilentlyContinue
}
