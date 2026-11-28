#!/usr/bin/env sh
set -e
cd "$(dirname "$0")"
mkdir -p dist

SDK_ROOT="${ANDROID_HOME:-$HOME/Android/Sdk}"
NDK_DIR="$(ls -d "$SDK_ROOT"/ndk/* 2>/dev/null | sort | tail -n 1)"
[ -n "$NDK_DIR" ] || { echo "Android NDK not found under $SDK_ROOT/ndk"; exit 1; }
HOST_TAG="$(ls "$NDK_DIR/toolchains/llvm/prebuilt" | head -n 1)"
CLANGXX="$NDK_DIR/toolchains/llvm/prebuilt/$HOST_TAG/bin/aarch64-linux-android21-clang++"
STRIP="$NDK_DIR/toolchains/llvm/prebuilt/$HOST_TAG/bin/llvm-strip"

echo "[1/4] Building native ARM64 Dear ImGui binary..."
IMGUI_DIR="android/imgui-app/third_party/imgui"
"$CLANGXX" -std=c++17 -O2 -fno-rtti \
  -DIMGUI_IMPL_OPENGL_ES3 \
  -I "$IMGUI_DIR" -I "$IMGUI_DIR/backends" \
  -I "android/imgui-app/third_party" -I "android/imgui-app/src" \
  "$IMGUI_DIR/imgui.cpp" \
  "$IMGUI_DIR/imgui_draw.cpp" \
  "$IMGUI_DIR/imgui_tables.cpp" \
  "$IMGUI_DIR/imgui_widgets.cpp" \
  "$IMGUI_DIR/backends/imgui_impl_opengl3.cpp" \
  android/imgui-app/src/native_window.cpp \
  android/imgui-app/src/touch_input.cpp \
  android/imgui-app/src/brush_renderer.cpp \
  android/imgui-app/src/ipc_client.cpp \
  android/imgui-app/src/theme_engine.cpp \
  android/imgui-app/src/rich_renderer.cpp \
  android/imgui-app/src/main.cpp \
  -static-libstdc++ -landroid -lEGL -lGLESv2 -lGLESv3 -ldl -lm -llog \
  -o dist/quickagent-imgui-arm64
[ -x "$STRIP" ] && "$STRIP" --strip-unneeded dist/quickagent-imgui-arm64 || true

echo "[2/4] Building Android ARM64 quickagent-link..."
CGO_ENABLED=0 GOOS=linux GOARCH=arm64 go build -trimpath -ldflags="-s -w" -o dist/quickagent-link-arm64 ./android/cmd/quickagent-link

echo "[3/4] Building PC workbench..."
EXT=""
case "$(go env GOOS)" in windows) EXT=".exe" ;; esac
CGO_ENABLED=0 go build -trimpath -ldflags="-s -w" -o "dist/QuickAgentPC${EXT}" ./pc/cmd/quickagent-pc

echo "[4/4] Packing pure sh + ImGui QuickAgent.sh (zero APK)..."
go run ./tools/pack \
  -template android/launcher.sh.tmpl \
  -app dist/quickagent-imgui-arm64 \
  -link dist/quickagent-link-arm64 \
  -out QuickAgent.sh

chmod +x QuickAgent.sh
echo "Done! Outputs: ./QuickAgent.sh (zero APK) and ./dist/QuickAgentPC${EXT}"
