FROM node:22-bookworm-slim AS next-build
WORKDIR /build/frontend
COPY frontend/package.json frontend/package-lock.json ./
RUN npm ci
COPY frontend/ ./
RUN npm run build

FROM python:3.10-slim-bookworm AS sakura-python310
RUN python -m pip install --no-cache-dir 'pydantic>=2.11,<3' 'packaging>=26,<27' 'httpx>=0.28,<1' 'loguru>=0.7,<1'

FROM python:3.12-slim AS javsp

WORKDIR /app
ENV PYTHONUNBUFFERED=1 PYTHONDONTWRITEBYTECODE=1 JAVSP_WEB_HOST=0.0.0.0 JAVSP_WEB_PORT=8090 JAVSP_WEB_DOCKER=1 JAVSP_WEB_TIMEZONE=Asia/Shanghai TZ=Asia/Shanghai

# 1 keeps the Chromium/X11 stack; 0 builds the optional browser-less image (see
# the release-nobrowser stage at the bottom: no crawling through a real browser,
# no manual-browser viewer, no VNC). Default stays 1 so the published image keeps
# every feature.
ARG JAVSP_WEB_BROWSER=1

COPY requirements.txt ./
# Runtime libraries every target needs. Documentation and manual pages are the
# bulk of Debian's installed size and nothing reads them at runtime; copyright
# files are kept because they carry the licences. Serif CJK fonts are unused by
# the sans-serif UI, so only the Sans faces (used by javsp_web.local_preview and
# by Chromium text rendering) are unpacked. Only the Adwaita cursor set (GTK's
# pointer theme, never drawn in a VNC session) is dropped; removing the whole
# icon directory breaks the libgtk-3-common post-install icon cache. The Flite voice libraries
# stay: ffmpeg links libflite_cmu_us_*.so directly, so dropping them breaks every
# ffmpeg call, not just the speech-synthesis filter.
RUN apt-get update \
    && apt-get install -y --no-install-recommends \
        ca-certificates ffmpeg fonts-noto-cjk intel-media-va-driver libseccomp2 \
        -o "Dpkg::Options::=--path-exclude=/usr/share/doc/*" \
        -o "Dpkg::Options::=--path-include=/usr/share/doc/*/copyright" \
        -o "Dpkg::Options::=--path-exclude=/usr/share/man/*" \
        -o "Dpkg::Options::=--path-exclude=/usr/share/icons/Adwaita/cursors/*" \
        -o "Dpkg::Options::=--path-exclude=/usr/share/fonts/opentype/noto/NotoSerifCJK-*.ttc" \
    && ffmpeg -version >/dev/null && ffprobe -version >/dev/null \
    && update-ca-certificates \
    && rm -rf /var/lib/apt/lists/*
# Browser and X stack for crawling and the manual-browser viewer, in its own
# layer: dependency-only rebuilds keep it cached and the optional browser-less
# target never has to download it.
# FastAPI serves the noVNC client and forwards its WebSocket to x11vnc.
# intel-media-va-driver is the VAAPI driver FFmpeg needs for Intel Gen8+ (iHD);
# without it -hwaccel vaapi fails even when /dev/dri is passed through.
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
# Install the Python dependencies in their own layer so requirements-only updates
# do not invalidate the system/browser layers above.
# Selenium ships a driver manager for four platforms (21.9 MB). Both call sites
# pass Service(executable_path=...) with the packaged chromedriver, so the manager
# is never used; its licence notices stay.
RUN pip install --no-cache-dir --no-compile -r requirements.txt \
    && rm -rf /usr/local/lib/python3.12/site-packages/selenium/webdriver/common/macos \
              /usr/local/lib/python3.12/site-packages/selenium/webdriver/common/windows \
              /usr/local/lib/python3.12/site-packages/selenium/webdriver/common/linux-arm64 \
              /usr/local/lib/python3.12/site-packages/selenium/webdriver/common/linux-x86_64 \
    && find /usr/local/lib/python3.12/site-packages -name '__pycache__' -type d -prune -exec rm -rf {} +

# Use the same trust store for requests, cloudscraper and system HTTPS clients.
ENV REQUESTS_CA_BUNDLE=/etc/ssl/certs/ca-certificates.crt SSL_CERT_FILE=/etc/ssl/certs/ca-certificates.crt

# Release identifiers belong to image metadata, not to dependency inputs. Keeping
# the ARG declarations after the RUN steps also keeps them out of those cache keys.
ARG JAVSP_WEB_RELEASE_LABEL=""
ARG JAVSP_WEB_RELEASE_COMMIT=""
ENV JAVSP_WEB_RELEASE_LABEL=${JAVSP_WEB_RELEASE_LABEL} JAVSP_WEB_RELEASE_COMMIT=${JAVSP_WEB_RELEASE_COMMIT}

# Application layers, ordered by how often they change. Vendored crawler code and
# the static frontend bundle change with releases; the Python sources change with
# every fix, so they sit last and an ordinary source update rewrites only the
# small layer below.
COPY vendor/JavSP ./vendor/JavSP
COPY javsp_web/web ./javsp_web/web
COPY --from=next-build /build/javsp_web/web/assets/next ./javsp_web/web/assets/next
COPY javsp_web/*.py ./javsp_web/
COPY javsp_web/fnos_bridge ./javsp_web/fnos_bridge
COPY javsp_web/skills ./javsp_web/skills
# The authenticated ranking-extension download packages this directory at runtime.
COPY extension ./extension
RUN test -s /app/extension/manifest.json
COPY scripts ./scripts
COPY launcher.py README.md Dockerfile docker-entrypoint.sh ./
RUN chmod 755 /app/docker-entrypoint.sh
RUN mkdir -p /app/data

EXPOSE 8090 8091
VOLUME ["/app/data", "/video"]
CMD ["/app/docker-entrypoint.sh"]

FROM javsp AS sakura-compat
COPY --from=sakura-python310 /usr/local/bin/python3.10 /opt/sakura/bin/python3.10
COPY --from=sakura-python310 /usr/local/lib/libpython3.10.so.1.0 /opt/sakura/lib/libpython3.10.so.1.0
COPY --from=sakura-python310 /usr/local/lib/python3.10 /opt/sakura/lib/python3.10
ENV JAVSP_SAKURA_PYTHON=/opt/sakura/bin/python3.10

# Optional experiment: the same service without the browser stack. Build it with
# --build-arg JAVSP_WEB_BROWSER=0 --target release-nobrowser. It keeps the API,
# the scanner, FFmpeg transcoding, artwork and Sakura plugins, and loses every
# feature that drives a real browser: the manual browser + VNC viewer, and any
# crawl or login that needs Chromium. Never published as the default image.
FROM javsp AS release-nobrowser
ARG JAVSP_WEB_BROWSER
RUN test "$JAVSP_WEB_BROWSER" = "0" || { echo "release-nobrowser needs --build-arg JAVSP_WEB_BROWSER=0" >&2; exit 1; }
ENV JAVSP_GOOGLE_BROWSER_VNC=0
CMD ["python", "-m", "javsp_web.app_supervisor"]

FROM javsp AS release