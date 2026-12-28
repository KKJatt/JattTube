#!/bin/bash
# build.sh - the player's programs for the head unit, into native/tool (committed there: the head unit builds no native
# code). Static, as its C library is older than any build machine's. Needs git, gcc, nasm, cmake, go, python3 with pip.
#   native/build.sh [go|gpu]      go: only kk-tubed; gpu: only kk-gpu
set -euo pipefail
here=$(cd "$(dirname "$0")" && pwd); out=$here/tool; work=${BUILD_DIR:-$here/../build/native}; mkdir -p "$work"
# kk-gpu opens the car's own libraries, so it cannot be static: zig links it for the head unit's C library (glibc 2.27)
# and its loader (/lib: iDrive 7 has no /lib64). FFmpeg in it only reads files; the decoding is the graphics chip's.
gpu() {
  [ -d "$work/ffmpeg" ] || git clone -q --depth 1 -b n7.1.1 https://github.com/FFmpeg/FFmpeg "$work/ffmpeg"
  [ -d "$work/msdk" ] || git clone -q --depth 1 -b intel-mediasdk-19.1.0 https://github.com/Intel-Media-SDK/MediaSDK "$work/msdk" # headers
  [ -d "$work/zig" ] || { python3 -m venv "$work/zig" && "$work/zig/bin/pip" install -q ziglang==0.13.0; }
  for t in cc ar ranlib; do
    a=; [ $t = cc ] && a="-target x86_64-linux-gnu.2.27"
    printf '#!/bin/sh\nexec "%s" -m ziglang %s %s "$@"\n' "$work/zig/bin/python3" $t "$a" > "$work/zig-$t"; chmod +x "$work/zig-$t"
  done
  mkdir -p "$work/ffg" && cd "$work/ffg"
  # parser=hevc only because FFmpeg does not link without it here
  "$work/ffmpeg/configure" --cc="$work/zig-cc" --ar="$work/zig-ar" --ranlib="$work/zig-ranlib" --prefix="$work/ffg/out" --disable-everything \
    --disable-autodetect --disable-programs --disable-doc --disable-debug --disable-x86asm --disable-avdevice --disable-avfilter --disable-swscale \
    --disable-swresample --disable-postproc --enable-network --enable-protocol=http,tcp,file --enable-demuxer=mov,matroska \
    --enable-parser=h264,hevc,vp9 --enable-bsf=h264_mp4toannexb,null --extra-cflags="-ffunction-sections -fdata-sections"
  sed -i 's/#define HAVE_SYSCTL 1/#define HAVE_SYSCTL 0/' config.h
  make -j"$(nproc)" install
  "$work/zig-cc" -std=gnu11 -O2 -Wall -Wextra -Wno-missing-field-initializers -s -I"$work/msdk/api/include" -I"$work/ffg/out/include" -o "$out/kk-gpu" \
    "$here/gpu/kk-gpu.c" -L"$work/ffg/out/lib" -lavformat -lavcodec -lavutil -lm -ldl -lpthread -Wl,--gc-sections -Wl,--dynamic-linker=/lib/ld-linux-x86-64.so.2
  cp "$work/msdk/LICENSE" "$out/licenses/mediasdk.txt"
}
[ "${1:-}" = gpu ] && { gpu; exit 0; }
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
(gpu)
cmake -S "$work/quickjs" -B "$work/qjsb" -DCMAKE_BUILD_TYPE=Release -DCMAKE_EXE_LINKER_FLAGS=-static && cmake --build "$work/qjsb" --target qjs_exe -j"$(nproc)"
strip -o "$out/kk-qjs" "$work/qjsb/qjs"
rm -f "$out"/engine/*.whl && pip download -q --no-deps -d "$out/engine" yt-dlp yt-dlp-ejs
python3 -c "import certifi" 2>/dev/null || pip install -q certifi
cp "$(python3 -c 'import certifi;print(certifi.where())')" "$out/cacert.pem"
cp "$work/ffmpeg/COPYING.LGPLv2.1" "$out/licenses/LGPL-2.1.txt"; cp "$work/quickjs/LICENSE" "$out/licenses/quickjs-ng.txt"; cp "$(go env GOROOT)/LICENSE" "$out/licenses/go.txt"
echo "name the new engine files in native/tool/component.json"
