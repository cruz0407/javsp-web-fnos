# Go runtime production image (items 189 B7 → P20). Since item 189 P20 the
# main branch publishes THIS file as the fnos bridge production image
# (ghcr.io/cruz0407/javsp-web-fnos:latest + sha-<short7>, v* on a tag push);
# the Python ./Dockerfile is kept for the py-final branch and for parity
# assertions only. The Go binary is the web/orchestration process; Python
# stays in the image as the scraper sidecar, the channel health probe and the
# manual-browser session bridge (UC/selenium + Xvfb/x11vnc/noVNC). The /app
# layout, env and the frozen data/ names are identical to ./Dockerfile, so a
# NAS data directory written by the Python image is read as-is (the Go store
# migrates tasks.json -> tasks.db and keeps tasks.pre-sqlite.json).

FROM node:22-bookworm-slim AS next-build
WORKDIR /build/frontend
COPY frontend/package.json frontend/package-lock.json ./
RUN npm ci
COPY frontend/ ./
RUN npm run build

# Go stage: CGO_ENABLED=1 + libwebp-dev keeps the same libwebp encoder family
# the Python image gets through Pillow 12.3.0 (go/internal/imaging golden).
# The build stage must share the runtime's Debian release: cgo links the
# dynamic libwebp.so.7 and glibc from this stage, so building on bookworm
# against a trixie runtime is an ABI mismatch. Upstream publishes no
# golang:1.23-trixie tag; golang:1.24-trixie is the closest trixie-based Go
# image and builds this go 1.22 module unchanged.
FROM golang:1.24-trixie AS go-build
RUN apt-get update \
    && apt-get install -y --no-install-recommends libwebp-dev pkg-config \
    && rm -rf /var/lib/apt/lists/*
WORKDIR /build/go
COPY go/go.mod go/go.sum ./
RUN go mod download
COPY go/ ./
RUN CGO_ENABLED=1 GOOS=linux GOARCH=amd64 \
    go build -trimpath -buildvcs=false -ldflags='-s -w' -o /out/javsp-go . \
    && pkg-config --modversion libwebp \
    && ls -lh /out/javsp-go \
    && CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -trimpath -buildvcs=false \
        -ldflags='-s -w' -o /out/javsp-go-cfprobe ./internal/discovery/cfprobe \
    && ls -lh /out/javsp-go-cfprobe

# MKVToolNix CLI builder (item 324 phase A). Builds only the pinned,
# signature-verified mkvmerge CLI (no Qt GUI) in the same Debian suite as the
# runtime so the shared libraries match the runtime ABI. The source tarball,
# upstream .sha256 and OpenPGP signature are verified against
# scripts/mkvtoolnix.lock + scripts/mkvtoolnix-signing-key.gpg before building;
# the runtime installs only the library package list derived from ldd and never
# downloads code or dependencies. Target platform: linux/amd64.
FROM debian:trixie-slim AS mkv-build
ENV DEBIAN_FRONTEND=noninteractive
RUN [ "$(uname -m)" = "x86_64" ] || { echo "mkvmerge build supports linux/amd64 only" >&2; exit 1; } \
    && apt-get update \
    && apt-get install -y --no-install-recommends \
        build-essential ca-certificates curl gpgv ruby rake pkg-config xz-utils \
        zlib1g-dev libogg-dev libvorbis-dev libflac-dev libgmp-dev libcmark-dev \
        libboost-dev libboost-filesystem-dev libboost-system-dev libfmt-dev \
        libdvdread-dev nlohmann-json3-dev qt6-base-dev qt6-base-dev-tools \
        xsltproc docbook-xsl \
    && rm -rf /var/lib/apt/lists/*
WORKDIR /build/mkvtoolnix
COPY scripts/mkvtoolnix.lock scripts/mkvtoolnix-signing-key.gpg scripts/build-mkvmerge.sh ./
RUN sh ./build-mkvmerge.sh --dest /out --work /tmp/mkvbuild \
    && /out/mkvmerge --version | head -n1 | grep -F "v104.0" \
    && ldd /out/mkvmerge > /tmp/mkvmerge.ldd \
    && ! grep -q "not found" /tmp/mkvmerge.ldd

# Runtime base is intentionally the exact same unpinned tag as the production
# ./Dockerfile `javsp` stage (python:3.12-slim). Both resolve to the same Debian
# release (currently trixie) and therefore the same apt ffmpeg (7.1.x) and
# libva/intel-media-va-driver stack. Do not pin this back to -bookworm: Debian
# bookworm ships ffmpeg 5.1.9, whose verbose log predates the
# "Selecting decoder ... because of requested hwaccel method" line introduced
# in ffmpeg 6.0, so /api/ffmpeg/verify rejects a working VAAPI setup as
# "FFmpeg 未实际启用 vaapi（可能已静默回退软解）".
FROM python:3.12-slim AS runtime

WORKDIR /app
ENV PYTHONUNBUFFERED=1 PYTHONDONTWRITEBYTECODE=1 \
    JAVSP_WEB_HOST=0.0.0.0 JAVSP_WEB_PORT=8090 JAVSP_WEB_DOCKER=1 \
    JAVSP_WEB_TIMEZONE=Asia/Shanghai TZ=Asia/Shanghai \
    JAVSP_WEB_DATA_DIR=/app/data JAVSP_VENDOR_DIR=/app/vendor/JavSP \
    JAVSP_PYTHON=/usr/local/bin/python3 \
    JAVSP_BROWSER_BRIDGE_PORT=8095 \
    PYTHONPATH=/app

# Same browser switch as ./Dockerfile: default 1 keeps Chromium/chromedriver/X11.
ARG JAVSP_WEB_BROWSER=1

COPY requirements.txt ./
# Pinned mkvmerge CLI + runtime library package manifest derived in mkv-build.
# The runtime never downloads the tool. The repair feature is controlled by the
# admin in the conversion & repair center (policy.enabled defaults false) and
# derives its writable media root from the trusted media mount (/video or the
# configured media directories); no compose/env change is required to enable
# it. Optional deployment overrides remain: JAVSP_REPAIR_ENABLED=0 is a kill
# switch, JAVSP_REPAIR_ENABLED=1 explicitly allows, and JAVSP_REPAIR_ROOT=/path
# pins an explicit writable root (rejecting the web layer from ever setting it).
COPY --from=mkv-build /out/mkvmerge-runtime-packages.txt /tmp/mkvmerge-runtime-packages.txt
COPY --from=mkv-build /out/mkvmerge /usr/local/bin/mkvmerge
COPY --from=mkv-build /out/COPYING.mkvtoolnix /usr/share/doc/mkvtoolnix/COPYING
COPY --from=mkv-build /out/MKVTOOLNIX-SOURCE-OFFER.txt /usr/share/doc/mkvtoolnix/MKVTOOLNIX-SOURCE-OFFER.txt
COPY scripts/mkvtoolnix.lock scripts/build-mkvmerge.sh /usr/share/doc/mkvtoolnix/
# Runtime libraries every target needs (copied semantics from ./Dockerfile):
# docs/man-pages/serif-CJK/Adwaita cursors are dropped; copyright files and
# the Flite voice libraries ffmpeg links directly stay. The mkvmerge library
# packages come from the builder's ldd/dpkg-query manifest.
RUN apt-get update \
    && apt-get install -y --no-install-recommends \
        ca-certificates ffmpeg fonts-noto-cjk intel-media-va-driver vainfo libseccomp2 \
        $(cat /tmp/mkvmerge-runtime-packages.txt) \
        -o "Dpkg::Options::=--path-exclude=/usr/share/doc/*" \
        -o "Dpkg::Options::=--path-include=/usr/share/doc/*/copyright" \
        -o "Dpkg::Options::=--path-exclude=/usr/share/man/*" \
        -o "Dpkg::Options::=--path-exclude=/usr/share/icons/Adwaita/cursors/*" \
        -o "Dpkg::Options::=--path-exclude=/usr/share/fonts/opentype/noto/NotoSerifCJK-*.ttc" \
    && rm -f /tmp/mkvmerge-runtime-packages.txt \
    && mkvmerge --version | head -n1 | grep -F "v104.0" \
    && ffmpeg -version >/dev/null && ffprobe -version >/dev/null \
    && command -v vainfo >/dev/null \
    && ! ldd "$(command -v mkvmerge)" | grep -q "not found" \
    && update-ca-certificates \
    && rm -rf /var/lib/apt/lists/*
# Build-time toolchain contract: both supported rational frame rates run
# through the real extract -> mkvmerge -> remux probe (no runtime download).
COPY scripts/repair_runtime_probe.sh scripts/repair_probe_high_2997.h264.b64 scripts/repair_probe_main_30000.h264.b64 /tmp/
RUN sh /tmp/repair_runtime_probe.sh --seconds 1 \
    && rm -f /tmp/repair_runtime_probe.sh /tmp/repair_probe_high_2997.h264.b64 /tmp/repair_probe_main_30000.h264.b64
# Browser and X stack for crawling and the manual-browser viewer (same layer as
# ./Dockerfile): Chromium + chromedriver drive UC/selenium in the Python
# bridge, Xvfb/x11vnc own the desktop, noVNC is served by Go from
# /usr/share/novnc, and intel-media-va-driver enables VAAPI for FFmpeg.
RUN if [ "$JAVSP_WEB_BROWSER" = "1" ]; then \
        apt-get update \
        && apt-get install -y --no-install-recommends chromium chromium-driver x11vnc xvfb \
            -o "Dpkg::Options::=--path-exclude=/usr/share/doc/*" \
            -o "Dpkg::Options::=--path-include=/usr/share/doc/*/copyright" \
            -o "Dpkg::Options::=--path-exclude=/usr/share/man/*" \
            -o "Dpkg::Options::=--path-exclude=/usr/share/icons/Adwaita/cursors/*" \
            -o "Dpkg::Options::=--path-exclude=/usr/share/tcltk/*" \
        && novnc_tmp="$(mktemp -d)" \
        && (cd "$novnc_tmp" && apt-get download novnc && dpkg-deb -x novnc_*.deb .) \
        && cp -a "$novnc_tmp/usr/share/novnc" /usr/share/novnc \
        && cp -a "$novnc_tmp/usr/share/doc/novnc" /usr/share/doc/novnc \
        && rm -rf "$novnc_tmp" \
        && rm -f /usr/lib/chromium/libVkLayer_khronos_validation.so \
        && rm -rf /var/lib/apt/lists/* ; \
    else \
        echo "JAVSP_WEB_BROWSER=0: building without Chromium, chromedriver, Xvfb and x11vnc" ; \
    fi
# Python sidecar dependencies: requirements.txt minus the web-only server stack
# FastAPI/uvicorn serve in the Python image; the Go binary serves HTTP here, so
# fastapi, uvicorn, pystray and their FastAPI-only satellites
# (opentelemetry-api, python-multipart) are filtered out at build time. The
# Python sidecar still gets Selenium/undetected-chromedriver, Pillow, lxml,
# requests/cloudscraper, PyYAML, pydantic (also pulled by confz and
# pydantic-extra-types) for the browser bridge, health probe and scraper.
RUN grep -Ev '^(fastapi|uvicorn|pystray|opentelemetry-api|python-multipart)([<>=!~\[;]|$)' \
        requirements.txt > /tmp/requirements-sidecar.txt \
    && pip install --no-cache-dir --no-compile -r /tmp/requirements-sidecar.txt \
    && rm -f /tmp/requirements-sidecar.txt \
    && rm -rf /usr/local/lib/python3.12/site-packages/selenium/webdriver/common/macos \
              /usr/local/lib/python3.12/site-packages/selenium/webdriver/common/windows \
              /usr/local/lib/python3.12/site-packages/selenium/webdriver/common/linux-arm64 \
              /usr/local/lib/python3.12/site-packages/selenium/webdriver/common/linux-x86_64 \
    && find /usr/local/lib/python3.12/site-packages -name '__pycache__' -type d -prune -exec rm -rf {} +

# Use the same trust store for requests, cloudscraper and system HTTPS clients.
ENV REQUESTS_CA_BUNDLE=/etc/ssl/certs/ca-certificates.crt SSL_CERT_FILE=/etc/ssl/certs/ca-certificates.crt

# Require this gate before attempting a staged upgrade on a candidate copy.
LABEL io.javsp.upgrade-maintenance="1"
# Release identifiers belong to image metadata, not to dependency inputs.
ARG JAVSP_WEB_RELEASE_LABEL=""
ARG JAVSP_WEB_RELEASE_COMMIT=""
ENV JAVSP_WEB_RELEASE_LABEL=${JAVSP_WEB_RELEASE_LABEL} JAVSP_WEB_RELEASE_COMMIT=${JAVSP_WEB_RELEASE_COMMIT}

# Application layers, ordered by how often they change (same layout as the
# Python image so data/ and vendor paths stay identical for NAS parity).
COPY vendor/JavSP ./vendor/JavSP
COPY javsp_web/web ./javsp_web/web
COPY --from=next-build /build/javsp_web/web/assets/next ./javsp_web/web/assets/next
COPY javsp_web/*.py ./javsp_web/
COPY javsp_web/fnos_bridge ./javsp_web/fnos_bridge
COPY javsp_web/skills ./javsp_web/skills
COPY scripts ./scripts
COPY VERSION README.md requirements.txt Dockerfile Dockerfile.go ./
COPY docker-entrypoint-go.sh ./
COPY --from=go-build /out/javsp-go /app/javsp-go
# Probe helper for scripts/missav_probe.py's go-utls variant (189 P19): it runs
# the production discovery Cloudflare-compatible transport (uTLS ClientHello) so
# an operator can prove the MissAV direct fast path from the container egress.
COPY --from=go-build /out/javsp-go-cfprobe /app/javsp-go-cfprobe
RUN chmod 755 /app/docker-entrypoint-go.sh /app/javsp-go /app/javsp-go-cfprobe \
    && mkdir -p /app/data

EXPOSE 8090 8091
VOLUME ["/app/data", "/video"]

# Probe the Go listener and the browser bridge on loopback; both are required
# for the production image (manual verification is unavailable without the
# bridge). Same dependency set as the Python image's manual-browser viewer.
HEALTHCHECK --interval=30s --timeout=6s --start-period=60s --retries=3 \
    CMD ["python3", "-c", "import json,os,sys,urllib.request; port=os.environ.get('JAVSP_WEB_PORT','8090'); bridge=os.environ.get('JAVSP_BROWSER_BRIDGE_PORT','8095'); ok=lambda u: json.loads(urllib.request.urlopen(u, timeout=2).read() or b'{}').get('status')=='ok'; sys.exit(0 if ok('http://127.0.0.1:'+port+'/health') and ok('http://127.0.0.1:'+bridge+'/health') else 1)"]

CMD ["/app/docker-entrypoint-go.sh"]