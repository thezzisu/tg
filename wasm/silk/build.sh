#!/usr/bin/env bash
# Regenerate internal/voice/voice.wasm with WASI SDK 29+.
# Normal Go builds embed voice.wasm directly and require only the Go toolchain.
set -euo pipefail
cd "$(dirname "$0")"
source_dir=$PWD
dest_wasm="$source_dir/../../internal/voice/voice.wasm"
build_dir=$(mktemp -d)
trap 'rm -rf "$build_dir"' EXIT
clang=${WASI_SDK_PATH:?set WASI_SDK_PATH to WASI SDK}/bin/clang
cd "$build_dir"

archive_commit="507be6bca8ce1fb977a061481f1d79e8c610e309"
curl -fsSL --retry 3 "https://codeload.github.com/kn007/silk-v3-decoder/tar.gz/${archive_commit}" -o sdk.tar.gz
echo 'd9ee6a2c5ee411f29f3ef31b4a43c238d8aaf942640792012db1ee348b147a38  sdk.tar.gz' | sha256sum -c -
tar xzf sdk.tar.gz
sdk_root="silk-v3-decoder-${archive_commit}/silk"

"$clang" --target=wasm32-wasi -O2 -DNDEBUG \
  -I"$sdk_root/interface" -I"$sdk_root/src" \
  -mexec-model=reactor -mnontrapping-fptoint -mbulk-memory -msign-ext \
  -fno-stack-protector -ffunction-sections -fdata-sections \
  -Wl,--gc-sections -Wl,--strip-all \
  -Wl,--export=malloc -Wl,--export=free -Wl,--export=tg_voice_decode_wav \
  "$source_dir/main.c" "$sdk_root"/src/*.c -o voice.wasm

mv voice.wasm "$dest_wasm"
