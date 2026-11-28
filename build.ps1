$ErrorActionPreference = "Stop"
Set-Location $PSScriptRoot

New-Item -ItemType Directory -Force -Path "dist" | Out-Null

# Locate Android NDK clang++ for ARM64
$sdkRoot = if ($env:ANDROID_HOME) { $env:ANDROID_HOME } else { "D:\dev\android-sdk" }
$ndkDir = Get-ChildItem -Path (Join-Path $sdkRoot "ndk") -Directory -ErrorAction Stop |
  Where-Object { Test-Path (Join-Path $_.FullName "toolchains\llvm\prebuilt\windows-x86_64\bin\aarch64-linux-android21-clang++.cmd") } |
  Sort-Object Name | Select-Object -Last 1
if (-not $ndkDir) { throw "未在 $sdkRoot\ndk 下找到有效的 Android NDK 工具链" }
$clangxx = Join-Path $ndkDir.FullName "toolchains\llvm\prebuilt\windows-x86_64\bin\aarch64-linux-android21-clang++.cmd"
$llvmStrip = Join-Path $ndkDir.FullName "toolchains\llvm\prebuilt\windows-x86_64\bin\llvm-strip.exe"

Write-Host "[1/4] 编译原生 ARM64 Dear ImGui 悬浮窗与画笔引擎 (dist/quickagent-imgui-arm64)..." -ForegroundColor Cyan
$imguiDir = "android\imgui-app\third_party\imgui"
$sources = @(
  "$imguiDir\imgui.cpp",
  "$imguiDir\imgui_draw.cpp",
  "$imguiDir\imgui_tables.cpp",
  "$imguiDir\imgui_widgets.cpp",
  "$imguiDir\backends\imgui_impl_opengl3.cpp",
  "android\imgui-app\src\native_window.cpp",
  "android\imgui-app\src\touch_input.cpp",
  "android\imgui-app\src\brush_renderer.cpp",
  "android\imgui-app\src\ipc_client.cpp",
  "android\imgui-app\src\theme_engine.cpp",
  "android\imgui-app\src\rich_renderer.cpp",
  "android\imgui-app\src\main.cpp"
)
& $clangxx -std=c++17 -O2 -fno-rtti `
  -DIMGUI_IMPL_OPENGL_ES3 `
  -I "$imguiDir" `
  -I "$imguiDir\backends" `
  -I "android\imgui-app\third_party" `
  -I "android\imgui-app\src" `
  @sources `
  -static-libstdc++ -landroid -lEGL -lGLESv2 -lGLESv3 -ldl -lm -llog `
  -o "dist\quickagent-imgui-arm64"
if ($LASTEXITCODE -ne 0) { exit $LASTEXITCODE }
if (Test-Path $llvmStrip) {
  & $llvmStrip --strip-unneeded "dist\quickagent-imgui-arm64"
}

Write-Host "[2/4] 编译 Android ARM64 局域网托管与协同守护 (dist/quickagent-link-arm64)..." -ForegroundColor Cyan
$env:CGO_ENABLED = "0"
$env:GOOS = "linux"
$env:GOARCH = "arm64"
go build -trimpath -ldflags="-s -w" -o "dist/quickagent-link-arm64" ./android/cmd/quickagent-link
if ($LASTEXITCODE -ne 0) { exit $LASTEXITCODE }

Write-Host "[3/4] 编译 Windows 原生独立桌面端 (dist/QuickAgentPC.exe)..." -ForegroundColor Cyan
$env:CGO_ENABLED = "0"
$env:GOOS = "windows"
$env:GOARCH = "amd64"
go build -trimpath -ldflags="-s -w -H=windowsgui" -o "dist/QuickAgentPC.exe" ./pc/cmd/quickagent-pc
if ($LASTEXITCODE -ne 0) { exit $LASTEXITCODE }

Write-Host "[4/4] 打包纯 sh + ImGui 自解压脚本 (QuickAgent.sh，无任何 APK)..." -ForegroundColor Cyan
go run ./tools/pack `
  -template "android/launcher.sh.tmpl" `
  -app "dist/quickagent-imgui-arm64" `
  -link "dist/quickagent-link-arm64" `
  -out "QuickAgent.sh"
if ($LASTEXITCODE -ne 0) { exit $LASTEXITCODE }

Write-Host ""
Write-Host "构建完成！（纯 sh + 原生 ARM64 Dear ImGui，无任何 APK）" -ForegroundColor Green
Write-Host "  手机端脚本: $PSScriptRoot\QuickAgent.sh"
Write-Host "  电脑端程序: $PSScriptRoot\dist\QuickAgentPC.exe"
