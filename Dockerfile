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

# Keep the runtime dependency layers before the release arguments and application
# source so an ordinary source update reuses them instead of rebuilding Chromium
# and the Python packages.
COPY requirements.txt ./
# FastAPI serves the noVNC client and forwards its WebSocket to x11vnc.
# intel-media-va-driver is the VAAPI driver FFmpeg needs for Intel Gen8+ (iHD);
# without it -hwaccel vaapi fails even when /dev/dri is passed through.
RUN apt-get update \
    && apt-get install -y --no-install-recommends ca-certificates chromium chromium-driver ffmpeg fonts-noto-cjk intel-media-va-driver libseccomp2 x11vnc xvfb \
    && ffmpeg -version >/dev/null && ffprobe -version >/dev/null \
    && novnc_tmp="$(mktemp -d)" \
    && (cd "$novnc_tmp" && apt-get download novnc && dpkg-deb -x novnc_*.deb .) \
    && cp -a "$novnc_tmp/usr/share/novnc" /usr/share/novnc \
    && cp -a "$novnc_tmp/usr/share/doc/novnc" /usr/share/doc/novnc \
    && rm -rf "$novnc_tmp" \
    && update-ca-certificates \
    && rm -rf /var/lib/apt/lists/* \
    && rm -f /usr/lib/chromium/libVkLayer_khronos_validation.so
# Install the Python dependencies in their own layer so requirements-only updates
# do not invalidate the system/browser layer above.
RUN pip install --no-cache-dir --no-compile -r requirements.txt \
    && rm -rf /usr/local/lib/python3.12/site-packages/selenium/webdriver/common/macos \
              /usr/local/lib/python3.12/site-packages/selenium/webdriver/common/windows \
              /usr/local/lib/python3.12/site-packages/selenium/webdriver/common/linux-arm64

# Use the same trust store for requests, cloudscraper and system HTTPS clients.
ENV REQUESTS_CA_BUNDLE=/etc/ssl/certs/ca-certificates.crt SSL_CERT_FILE=/etc/ssl/certs/ca-certificates.crt

# Release identifiers belong to image metadata, not to dependency inputs. Keeping
# the ARG declarations after the RUN steps also keeps them out of those cache keys.
ARG JAVSP_WEB_RELEASE_LABEL=""
ARG JAVSP_WEB_RELEASE_COMMIT=""
ENV JAVSP_WEB_RELEASE_LABEL=${JAVSP_WEB_RELEASE_LABEL} JAVSP_WEB_RELEASE_COMMIT=${JAVSP_WEB_RELEASE_COMMIT}

COPY vendor/JavSP ./vendor/JavSP
COPY javsp_web ./javsp_web
# The authenticated ranking-extension download packages this directory at runtime.
COPY extension ./extension
RUN test -s /app/extension/manifest.json
COPY --from=next-build /build/javsp_web/web/assets/next ./javsp_web/web/assets/next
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

FROM javsp AS release
