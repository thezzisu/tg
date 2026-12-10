#!/usr/bin/env bash
# Regenerate the module with WASI SDK 29. Normal Go builds use sqlcipher.wasm.
set -euo pipefail
cd "$(dirname "$0")"
source_dir=$PWD
build_dir=$(mktemp -d)
trap 'rm -rf "$build_dir"' EXIT
module=github.com/ncruces/go-sqlite3
sqlite_go=$(go list -m -f '{{.Dir}}' "$module")
clang=${WASI_SDK_PATH:?set WASI_SDK_PATH to WASI SDK 29}/bin/clang
cd "$build_dir"

curl -fsSL --retry 3 https://bearssl.org/bearssl-0.6.tar.gz -o bearssl.tar.gz
echo '6705bba1714961b41a728dfc5debbe348d2966c117649392f8c8139efc83ff14  bearssl.tar.gz' | sha256sum -c -
tar xzf bearssl.tar.gz
cp "$source_dir"/{sqlite3.c,sqlite3.h,provider.c,settings.h,tokenizer.c,main.c} .
patch -s -p0 < "$sqlite_go/sqlite3/vfs_find.patch"
patch -s -p0 < "$sqlite_go/sqlite3/busy_timeout.patch"
patch -s -p0 < "$source_dir/wasi.patch"

# The embedded runtime only uses core SQLite, with no optional extension modules.
mapfile -t exports < <(awk '!/sqlite3_anycollseq_init/ {print "-Wl,--export="$0}' "$sqlite_go/embed/exports.txt")
bear=bearssl-0.6/src
"$clang" --target=wasm32-wasi -std=c23 -O2 -DNDEBUG \
  -I. -I"$sqlite_go/sqlite3" -I"$sqlite_go/sqlite3/libc" -Ibearssl-0.6/inc -I"$bear" \
  -D_HAVE_SQLITE_CONFIG_H -DSQLITE_CUSTOM_INCLUDE=settings.h \
  -DSQLITE_OMIT_LOAD_EXTENSION -DSQLITE_EXPERIMENTAL_PRAGMA_20251114 \
  -mexec-model=reactor -mnontrapping-fptoint -msimd128 -mbulk-memory \
  -msign-ext -mreference-types -mmultivalue -mno-extended-const -fno-stack-protector \
  -Wl,--stack-first -Wl,--strip-all -Wl,--import-undefined "${exports[@]}" \
  main.c "$bear"/symcipher/aes_ct{,_enc,_dec,_cbcenc,_cbcdec}.c \
  "$bear"/mac/hmac.c "$bear"/hash/sha{1,2small,2big}.c \
  "$bear"/codec/{dec32be,enc32be,dec64be,enc64be}.c -o sqlcipher.wasm
mv sqlcipher.wasm "$source_dir/sqlcipher.wasm"
