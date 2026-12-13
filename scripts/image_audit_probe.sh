#!/bin/sh
# Runs *inside* the built image and prints machine-readable measurements and
# functional checks for the image audit. Every line is one record:
#   #DIR <bytes> <path>      directory size
#   #PKG <installed_kb> <pkg> <version>
#   #SP <bytes> <path>       site-packages entry size
#   #CHECK <name> <ok|fail> <detail>
#   #FONT <bytes> <path>
#   #LIST <name> <count> <detail>
#   #LIB <surface> <bytes> <package> <path>
# Collected by scripts/image_audit.py; never mutates the image.

set -u

du_bytes() {
    du -sbx "$1" 2>/dev/null | cut -f1
}

printf '#CHECK os_release ok %s\n' "$( (. /etc/os-release 2>/dev/null && printf '%s %s' "$ID" "$VERSION_ID") || echo unknown)"
printf '#CHECK python ok %s\n' "$(python -V 2>&1)"
printf '#CHECK entrypoint_present %s %s\n' \
    "$([ -x /app/docker-entrypoint.sh ] && echo ok || echo fail)" \
    "$(ls -l /app/docker-entrypoint.sh 2>/dev/null | awk '{print $1}')"

printf '#DIR %s /\n' "$(du_bytes /)"
for dir in /usr/lib/chromium /usr/local/lib/python3.12 /usr/local/lib/python3.12/site-packages \
           /app /app/vendor/JavSP /app/javsp_web /app/scripts /app/extension \
           /usr/share/fonts /usr/share/doc /usr/share/man /usr/share/locale \
           /usr/share/zoneinfo /usr/share/novnc /usr/lib/x86_64-linux-gnu/dri \
           /usr/local/lib/python3.12/ensurepip /var/lib/dpkg /usr/share/common-licenses \
           /usr/lib/tcl8.6 /usr/share/tcltk /usr/share/perl /usr/share/X11 /usr/share/icons \
           /usr/share/chromium /usr/lib/x86_64-linux-gnu/chromium \
           /usr/lib/x86_64-linux-gnu/libavcodec.so.61 /usr/lib/x86_64-linux-gnu \
           /usr/lib/chromium/locales; do
    size=$(du_bytes "$dir")
    [ -n "$size" ] && printf '#DIR %s %s\n' "$size" "$dir"
done

# dpkg footprint of what apt actually installed.
if command -v dpkg-query >/dev/null 2>&1; then
    dpkg-query -W -f '${Installed-Size}\t${Package}\t${Version}\n' 2>/dev/null \
        | awk -F'\t' '$1 ~ /^[0-9]+$/ {printf "#PKG %s %s %s\n", $1, $2, $3}'
fi

# Python dependency footprint.
for entry in /usr/local/lib/python3.12/site-packages/*; do
    [ -e "$entry" ] || continue
    size=$(du -sb "$entry" 2>/dev/null | cut -f1)
    [ -n "$size" ] && printf '#SP %s %s\n' "$size" "$entry"
done

# Selenium ships drivers for platforms this image never runs.
printf '#CHECK pip_check %s %s\n' \
    "$(python -m pip check >/dev/null 2>&1 && echo ok || echo fail)" \
    "$(python -m pip check 2>&1 | head -3 | tr '\n' ';')"
for plat in macos windows linux-arm64; do
    dir="/usr/local/lib/python3.12/site-packages/selenium/webdriver/common/$plat"
    if [ -d "$dir" ]; then
        printf '#LIST selenium_%s present %s\n' "$plat" "$(du_bytes "$dir")"
    else
        printf '#LIST selenium_%s absent 0\n' "$plat"
    fi
done

# Dead weight that must not leak into the runtime image.
for path in /app/tests /app/docs /app/requirements-dev.txt /app/vendor/JavSP/image/JavSP.svg \
            /app/vendor/JavSP/unittest /app/vendor/JavSP/docker /app/vendor/JavSP/.github \
            /app/Dockerfile /usr/lib/chromium/libVkLayer_khronos_validation.so; do
    if [ -e "$path" ]; then
        printf '#LIST leak_present %s %s\n' "$path" "$(du_bytes "$path")"
    else
        printf '#LIST leak_absent %s 0\n' "$path"
    fi
done
printf '#LIST pycache %s %s\n' "$(find /app -name '__pycache__' -type d 2>/dev/null | wc -l)" \
    "$(find /app -name '*.pyc' -type f 2>/dev/null | wc -l)"

# Fonts: what a Chinese UI actually resolves, and whether both weights render.
if command -v fc-match >/dev/null 2>&1; then
    for f in /usr/share/fonts/opentype/noto/*.ttc; do
        [ -f "$f" ] && printf '#FONT %s %s\n' "$(stat -c %s "$f" 2>/dev/null)" "$f"
    done
    printf '#LIST zh_fonts %s %s\n' "$(fc-list :lang=zh 2>/dev/null | wc -l)" \
        "$(fc-match -f '%{file}' 'sans-serif:lang=zh-cn' 2>/dev/null)"
    if ls /usr/share/fonts/opentype/noto/NotoSerifCJK-*.ttc >/dev/null 2>&1; then
        printf '#CHECK cjk_serif_fonts ok present %s\n' \
            "$(du -sb /usr/share/fonts/opentype/noto/NotoSerifCJK-*.ttc 2>/dev/null | awk '{s+=$1} END {print s+0}')"
    else
        printf '#CHECK cjk_serif_fonts ok absent 0\n'
    fi
    python - <<'PY'
import subprocess
from PIL import Image, ImageDraw, ImageFont

def resolve(spec):
    out = subprocess.run(['fc-match', '-f', '%{file}', spec], capture_output=True, text=True)
    return out.stdout.strip()

for weight, spec in (('regular', 'sans-serif:lang=zh-cn'),
                     ('bold', 'sans-serif:bold:lang=zh-cn'),
                     ('serif_fallback', 'serif:lang=zh-cn')):
    font_path = resolve(spec)
    try:
        font = ImageFont.truetype(font_path, 24)
        img = Image.new('L', (240, 44), 255)
        ImageDraw.Draw(img).text((2, 2), '中文字幕测试', font=font, fill=0)
        box = img.getbbox()
        ink = sum(1 for pixel in img.getdata() if pixel < 128)
        ok = 'ok' if box and ink > 200 else 'fail'
        print('#CHECK cjk_%s %s %s ink=%d' % (weight, ok, font_path, ink))
    except Exception as exc:  # noqa: BLE001 - report, never crash the probe
        print('#CHECK cjk_%s fail %s' % (weight, exc))
PY
else
    printf '#CHECK fc_match fail fc-match missing\n'
fi

# HTTPS with the image trust store.
python - <<'PY'
import os
import ssl
import urllib.request
try:
    ctx = ssl.create_default_context()
    with urllib.request.urlopen('https://api.github.com/zen', timeout=30, context=ctx) as resp:
        resp.read(1)
    print('#CHECK https ok %s' % os.environ.get('REQUESTS_CA_BUNDLE', 'default-store'))
except Exception as exc:  # noqa: BLE001
    print('#CHECK https fail %s' % exc)
PY

# Browser, driver, FFmpeg, VAAPI driver.
if command -v chromium >/dev/null 2>&1; then
    printf '#CHECK chromium %s %s\n' ok "$(chromium --version 2>&1)"
    printf '#CHECK chromium_headless %s %s\n' \
        "$(timeout 60 chromium --headless=new --no-sandbox --disable-dev-shm-usage --dump-dom about:blank 2>/dev/null | grep -q '<html' && echo ok || echo fail)" ''
else
    printf '#CHECK chromium fail missing\n'
fi
if command -v chromedriver >/dev/null 2>&1; then
    printf '#CHECK chromedriver ok %s\n' "$(chromedriver --version 2>&1 | head -1)"
else
    printf '#CHECK chromedriver fail missing\n'
fi
if command -v ffmpeg >/dev/null 2>&1; then
    printf '#CHECK ffmpeg ok %s\n' "$(ffmpeg -version 2>/dev/null | head -1)"
    printf '#CHECK ffmpeg_hwaccels %s %s\n' \
        "$(ffmpeg -hide_banner -hwaccels 2>/dev/null | grep -q vaapi && echo ok || echo fail)" \
        "$(ffmpeg -hide_banner -hwaccels 2>/dev/null | tr '\n' ',')"
else
    printf '#CHECK ffmpeg fail missing\n'
fi
for drv in /usr/lib/x86_64-linux-gnu/dri/iHD_drv_video.so /usr/lib/x86_64-linux-gnu/dri/i965_drv_video.so; do
    printf '#CHECK %s %s %s\n' "$(basename "$drv" .so)" \
        "$([ -e "$drv" ] && echo ok || echo fail)" "$(stat -c %s "$drv" 2>/dev/null || echo 0)"
done

# Runtime surfaces: extension package, Sakura sidecar runtime, static web bundle.
printf '#CHECK extension_manifest %s %s\n' \
    "$([ -s /app/extension/manifest.json ] && echo ok || echo fail)" \
    "$(stat -c %s /app/extension/manifest.json 2>/dev/null || echo 0)"
printf '#LIST next_assets %s %s\n' \
    "$(find /app/javsp_web/web/assets/next -type f 2>/dev/null | wc -l)" \
    "$(du_bytes /app/javsp_web/web/assets/next)"
if [ -x /opt/sakura/bin/python3.10 ]; then
    printf '#CHECK sakura_python ok %s\n' "$(/opt/sakura/bin/python3.10 -V 2>&1)"
    printf '#CHECK sakura_imports %s %s\n' \
        "$(/opt/sakura/bin/python3.10 -c 'import pydantic, httpx, loguru; print("ok")' 2>&1 | tail -1)" \
        "$(/opt/sakura/bin/python3.10 -c 'import pydantic; print(pydantic.VERSION)' 2>&1)"
else
    printf '#CHECK sakura_python absent not-in-target\n'
fi
printf '#CHECK sakura_plugin_assets %s %s\n' \
    "$(ls /app/javsp_web/sakura_*.py >/dev/null 2>&1 && echo ok || echo fail)" \
    "$(ls /app/javsp_web/sakura_*.py 2>/dev/null | wc -l)"
printf '#CHECK vendor_config %s %s\n' \
    "$([ -s /app/vendor/JavSP/config.yml ] && echo ok || echo fail)" \
    "$(stat -c %s /app/vendor/JavSP/config.yml 2>/dev/null || echo 0)"
# What actually occupies the image, largest first: the basis for every exclusion.
find / -xdev -type f -size +3M -printf '%s %p\n' 2>/dev/null | sort -rn | head -45 \
    | while read -r size path; do printf '#BIG %s %s\n' "$size" "$path"; done

# Shared-library questions behind the "prune upstream data" decisions.
printf '#LIST x11vnc_tk %s %s\n' "$(ldd /usr/bin/x11vnc 2>/dev/null | grep -cE 'libtk|libtcl')" \
    "$(ldd /usr/bin/x11vnc 2>/dev/null | grep -E 'libtk|libtcl' | tr -s ' ' | tr '\n' ' ')"
 printf '#LIST ffmpeg_sdl %s %s\n' "$(ldd /usr/bin/ffmpeg 2>/dev/null | grep -c 'libSDL')" \
     "$(ldd /usr/bin/ffmpeg 2>/dev/null | grep 'libSDL' | tr -s ' ' | tr '\n' ' ')"

# Shared-library closure of the four runtime surfaces that decide which system
# packages must stay: the browser, its driver, FFmpeg and the VAAPI driver. Every
# resolved dependency is one #LIB record with its own size and owning package, so
# the report can attribute the /usr/lib/x86_64-linux-gnu footprint without a
# second SSH session.
dump_libs() {
    name=$1
    target=$2
    if [ ! -e "$target" ]; then
        printf '#CHECK %s_libs absent %s\n' "$name" "$target"
        return
    fi
    ldd "$target" 2>/dev/null \
        | awk '/=> \// {print $3} /^[[:space:]]*\/.*\.so/ {print $1}' \
        | while IFS= read -r lib; do realpath -e "$lib" 2>/dev/null || printf '%s\n' "$lib"; done \
        | sort -u > "/tmp/libs.$$"
    total=0
    count=0
    while IFS= read -r lib; do
        [ -f "$lib" ] || continue
        size=$(stat -c %s "$lib" 2>/dev/null || echo 0)
        pkg=$(dpkg-query -S "$lib" 2>/dev/null | head -n 1 | cut -d: -f1)
        pkg=${pkg%%,*}
        printf '#LIB %s %s %s %s\n' "$name" "$size" "${pkg:-unknown}" "$lib"
        total=$((total + size))
        count=$((count + 1))
    done < "/tmp/libs.$$"
    rm -f "/tmp/libs.$$"
    printf '#CHECK %s_libs ok %s bytes in %s libs\n' "$name" "$total" "$count"
}

if [ -d /usr/lib/chromium/locales ]; then
    printf '#CHECK chromium_locales ok %s files %s\n' \
        "$(find /usr/lib/chromium/locales -maxdepth 1 -name '*.pak' 2>/dev/null | wc -l)" \
        "$(du_bytes /usr/lib/chromium/locales)"
else
    printf '#CHECK chromium_locales absent not-in-target\n'
fi

libva_version=$(dpkg-query -W -f='${Version}' libva2 2>/dev/null)
printf '#CHECK libva %s %s\n' "$([ -n "$libva_version" ] && echo ok || echo fail)" "${libva_version:-missing}"
ffmpeg_libva=$(ldd /usr/bin/ffmpeg 2>/dev/null | grep 'libva\.so' | tr -s ' ' | tr '\n' ';')
printf '#CHECK ffmpeg_libva %s %s\n' "$([ -n "$ffmpeg_libva" ] && echo ok || echo fail)" "$ffmpeg_libva"
ihd_driver=/usr/lib/x86_64-linux-gnu/dri/iHD_drv_video.so
if [ -e "$ihd_driver" ]; then
    if ldd "$ihd_driver" 2>/dev/null | grep -q 'libva\.so'; then
        ihd_detail="linked $(ldd "$ihd_driver" 2>/dev/null | grep 'libva\.so' | tr -s ' ' | tr '\n' ';')"
    else
        ihd_detail=plugin-loaded-by-libva
    fi
    printf '#CHECK ihd_libva ok %s\n' "$ihd_detail"
else
    printf '#CHECK ihd_libva absent not-in-target\n'
fi

dump_libs chromium /usr/lib/chromium/chromium
dump_libs chromedriver /usr/lib/chromium/chromedriver
dump_libs ffmpeg /usr/bin/ffmpeg
dump_libs ihd "$ihd_driver"

# The manual browser is the feature that needs the whole X11 + GL stack. Start
# Chromium on the Xvfb display like docker-entrypoint.sh does, then render Chinese
# text through Chromium's own pipeline (--screenshot is a headless flag; the headed
# run only has to survive on the display).
if command -v Xvfb >/dev/null 2>&1 && command -v chromium >/dev/null 2>&1; then
    Xvfb :99 -screen 0 800x600x24 -ac >/tmp/xvfb.log 2>&1 &
    xvfb_pid=$!
    for _ in $(seq 1 30); do
        [ -e /tmp/.X11-unix/X99 ] && break
        sleep 0.2
    done
    timeout 30 env DISPLAY=:99 chromium --no-sandbox --disable-dev-shm-usage \
        --user-data-dir=/tmp/audit-headed about:blank >/tmp/chromium-headed.log 2>&1 &
    headed_pid=$!
    sleep 8
    if kill -0 "$headed_pid" 2>/dev/null; then
        printf '#CHECK chromium_headed ok alive-on-Xvfb\n'
    else
        printf '#CHECK chromium_headed fail %s\n' "$(tail -2 /tmp/chromium-headed.log | tr '\n' ' ')"
    fi
    kill "$headed_pid" 2>/dev/null
    kill "$xvfb_pid" 2>/dev/null
    rm -f /tmp/audit.png
    timeout 60 chromium --headless=new --no-sandbox --disable-dev-shm-usage \
        --user-data-dir=/tmp/audit-headless --window-size=800,300 --screenshot=/tmp/audit.png \
        'data:text/html,<body style="margin:0"><div style="font:48px sans-serif;color:%23000">中文字幕测试</div></body>' \
        >/tmp/chromium-shot.log 2>&1
    python - <<'PY'
from PIL import Image
try:
    image = Image.open('/tmp/audit.png').convert('L')
    ink = sum(1 for pixel in image.getdata() if pixel < 128)
    print('#CHECK chromium_cjk_render %s %dx%d ink=%d' % ('ok' if ink > 2000 else 'fail', image.width, image.height, ink))
except Exception as exc:  # noqa: BLE001
    print('#CHECK chromium_cjk_render fail %s' % exc)
PY
else
    printf '#CHECK chromium_headed absent no-x-stack\n'
    printf '#CHECK chromium_cjk_render absent no-browser\n'
fi
printf '#CHECK x11vnc %s %s\n' "$(command -v x11vnc >/dev/null 2>&1 && echo ok || echo absent)" \
    "$(x11vnc -version 2>&1 | head -1)"
printf '#CHECK novnc %s %s\n' "$([ -s /usr/share/novnc/vnc.html ] && echo ok || echo absent)" \
    "$(ls /usr/share/novnc 2>/dev/null | wc -l)"
printf '#LIST ffmpeg_filters %s %s\n' "$(ffmpeg -hide_banner -filters 2>/dev/null | wc -l)" \
    "$(ffmpeg -hide_banner -filters 2>/dev/null | grep -c flite)"
