#!/bin/bash
# build.sh - the player's programs for the head unit, into native/tool (committed there: the head unit builds no native
# code). Static, as its C library is older than any build machine's. Needs git, gcc, nasm, cmake, go, python3 with pip.
#   native/build.sh [go]      go: only kk-tubed
set -euo pipefail
here=$(cd "$(dirname "$0")" && pwd); out=$here/tool; work=${BUILD_DIR:-$here/../build/native}; mkdir -p "$work"
(cd "$here/tubed" && CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -trimpath -buildvcs=false -ldflags "-s -w" -o "$out/kk-tubed" .)
mkdir -p "$out/py" && cp "$here/tubed/py/resolver.py" "$out/py/"
[ "${1:-}" = go ] && exit 0
[ -d "$work/ffmpeg" ] || git clone -q --depth 1 -b n7.1.1 https://github.com/FFmpeg/FFmpeg "$work/ffmpeg"
[ -d "$work/quickjs" ] || git clone -q --depth 1 -b v0.19.0 https://github.com/quickjs-ng/quickjs "$work/quickjs"
# LGPL parts only; no TLS and no network but loopback http, which kk-tubed serves
mkdir -p "$work/ffb" && cd "$work/ffb" && "$work/ffmpeg/configure" --disable-everything --disable-autodetect --disable-doc --disable-debug \
  --disable-ffplay --disable-ffprobe --enable-static --disable-shared --extra-ldflags=-static --enable-network --enable-protocol=http,tcp,file,pipe \
  --enable-demuxer=mov,matroska --enable-decoder=h264,aac,opus,vp9,hevc --enable-parser=h264,aac,opus,vp9 \
  --enable-bsf=h264_mp4toannexb,vp9_superframe_split,aac_adtstoasc --enable-encoder=rawvideo,pcm_s16le --enable-muxer=rawvideo,pcm_s16le,null \
  --enable-filter=scale,fps,format,aformat,aresample,null,anull,setpts,trim,atrim --enable-swscale --enable-swresample
make -j"$(nproc)" && strip -o "$out/kk-ffmpeg" ffmpeg
cmake -S "$work/quickjs" -B "$work/qjsb" -DCMAKE_BUILD_TYPE=Release -DCMAKE_EXE_LINKER_FLAGS=-static && cmake --build "$work/qjsb" --target qjs_exe -j"$(nproc)"
strip -o "$out/kk-qjs" "$work/qjsb/qjs"
rm -f "$out"/engine/*.whl && pip download -q --no-deps -d "$out/engine" yt-dlp yt-dlp-ejs
python3 -c "import certifi" 2>/dev/null || pip install -q certifi
cp "$(python3 -c 'import certifi;print(certifi.where())')" "$out/cacert.pem"
cp "$work/ffmpeg/COPYING.LGPLv2.1" "$out/licenses/LGPL-2.1.txt"; cp "$work/quickjs/LICENSE" "$out/licenses/quickjs-ng.txt"; cp "$(go env GOROOT)/LICENSE" "$out/licenses/go.txt"
echo "name the new engine files in native/tool/component.json"
