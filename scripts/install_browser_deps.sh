#!/usr/bin/env bash
# 为 Playwright/Chromium 安装 Ubuntu 系统依赖：有限重试、连接/读取超时、总限时，
# 主源失败自动切换到经过校验的备用 Ubuntu 镜像（保留 APT 签名校验）。
#
# 适用范围：Ubuntu（24.04 noble / amd64 为验证目标）的 GitHub Actions runner。
# 不修改系统内的 sources.list / apt.conf；所有 apt 选项通过命令行传入，源写入临时目录，
# 因此失败重跑不会留下持久状态。签名由 Ubuntu keyring 校验，绝不使用 trusted=yes。
#
# 用法：
#   bash scripts/install_browser_deps.sh                 # 从本地 Playwright 解析 Chromium 依赖
#   bash scripts/install_browser_deps.sh pkg1 pkg2 ...   # 显式包列表（离线/模拟用）
#   BROWSER_DEPS_PACKAGES="pkg1 pkg2" bash scripts/...   # 同上，环境变量方式
#
# 可配置项（均有默认值，见下）：主源、主源 security、备用源列表、重试次数、
# 各阶段超时、总超时、包列表。详见 docs/ci-apt-browser-fallback.md。
set -uo pipefail

readonly ROOT_DIR=$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")/.." && pwd)
readonly TAG='[browser-deps]'

log() { printf '%s %s\n' "$TAG" "$*"; }
err() { printf '%s ERROR: %s\n' "$TAG" "$*" >&2; }

die() {
  local message=$1
  local code=${2:-2}
  err "$message"
  exit "$code"
}

# ---- 配置 -------------------------------------------------------------------
# 主源（archive.ubuntu.com），安全源可单独指定。
PRIMARY=${BROWSER_DEPS_PRIMARY:-http://archive.ubuntu.com/ubuntu}
PRIMARY_SECURITY=${BROWSER_DEPS_PRIMARY_SECURITY:-http://security.ubuntu.com/ubuntu}
# 备用源：空格分隔的 archive 根；如需独立 security 源用 archive@security 形式。
# 默认使用 Azure 镜像（与 GitHub runner 同云，通常比 archive.ubuntu.com 快）
# 和阿里云镜像（作为跨境网络下的第二备选）。
FALLBACKS=${BROWSER_DEPS_FALLBACKS:-http://azure.archive.ubuntu.com/ubuntu https://mirrors.aliyun.com/ubuntu}

# APT 级有限重试与连接/读取超时（每个文件/连接）。
APT_RETRIES=${BROWSER_DEPS_APT_RETRIES:-2}
HTTP_TIMEOUT=${BROWSER_DEPS_HTTP_TIMEOUT:-20}
# 每个源单次 update / install 的硬限时（秒），以及整个脚本的总限时（秒）。
UPDATE_TIMEOUT=${BROWSER_DEPS_UPDATE_TIMEOUT:-180}
INSTALL_TIMEOUT=${BROWSER_DEPS_INSTALL_TIMEOUT:-900}
TOTAL_TIMEOUT=${BROWSER_DEPS_TOTAL_TIMEOUT:-1500}

APT_GET=${BROWSER_DEPS_APT_GET:-apt-get}
KEYRING=${BROWSER_DEPS_KEYRING:-/usr/share/keyrings/ubuntu-archive-keyring.gpg}
TIMEOUT_BIN=${BROWSER_DEPS_TIMEOUT_BIN-timeout}
if [[ -n $TIMEOUT_BIN ]] && ! command -v "$TIMEOUT_BIN" >/dev/null 2>&1; then
  TIMEOUT_BIN=''
fi

# 本机 elevation：root 直接执行；否则 sudo -n（CI 中密码免交互）。
# 可用 BROWSER_DEPS_ELEVATE 覆盖（空字符串表示不提权，用于本地模拟）。
ELEVATE=()
if [[ -n ${BROWSER_DEPS_ELEVATE+x} ]]; then
  if [[ -n $BROWSER_DEPS_ELEVATE ]]; then
    read -r -a ELEVATE <<<"$BROWSER_DEPS_ELEVATE"
  fi
elif [[ ${EUID:-$(id -u)} -ne 0 ]]; then
  ELEVATE=(sudo -n)
fi

for value in "$APT_RETRIES" "$HTTP_TIMEOUT" "$UPDATE_TIMEOUT" "$INSTALL_TIMEOUT" "$TOTAL_TIMEOUT"; do
  [[ $value =~ ^[0-9]+$ ]] || die "超时/重试配置必须是整数：'$value'"
done
(( TOTAL_TIMEOUT > 0 && UPDATE_TIMEOUT > 0 && INSTALL_TIMEOUT > 0 )) || die '超时时间必须大于 0'

# ---- 系统与架构 -------------------------------------------------------------
OS_ID=${BROWSER_DEPS_OS_ID:-}
CODENAME=${BROWSER_DEPS_CODENAME:-}
ARCH=${BROWSER_DEPS_ARCH:-}
if [[ -z $OS_ID || -z $CODENAME || -z $ARCH ]]; then
  [[ -r /etc/os-release ]] || die '无法读取 /etc/os-release；请用 BROWSER_DEPS_OS_ID/CODENAME/ARCH 覆盖'
  # shellcheck disable=SC1091
  . /etc/os-release
  OS_ID=${OS_ID:-${ID:-}}
  CODENAME=${CODENAME:-${VERSION_CODENAME:-}}
  ARCH=${ARCH:-$(dpkg --print-architecture 2>/dev/null || uname -m)}
fi
[[ $OS_ID == ubuntu ]] || die "仅支持 Ubuntu（检测到 '$OS_ID'）"
[[ -n $CODENAME ]] || die '无法确定 Ubuntu 版本代号（VERSION_CODENAME）'
case $ARCH in
  x86_64) ARCH=amd64 ;;
  aarch64) ARCH=arm64 ;;
esac
[[ $ARCH == amd64 || $ARCH == arm64 ]] || die "不支持的架构 '$ARCH'（已验证 amd64，允许 arm64）"
[[ -r $KEYRING ]] || die "缺少 Ubuntu 签名 keyring：$KEYRING（不允许跳过签名校验）"

# ---- 临时目录与 apt 隔离 -----------------------------------------------------
TMP_DIR=$(mktemp -d "${TMPDIR:-/tmp}/javsp-browser-deps.XXXXXX")
trap 'rm -rf "$TMP_DIR"' EXIT
# apt 下载方法以 _apt 用户写入 lists/partial，需要祖先目录可遍历、partial 可写。
chmod 755 "$TMP_DIR"
SOURCEPARTS=$TMP_DIR/sources
LISTS_DIR=$TMP_DIR/lists
SHIM_DIR=$TMP_DIR/shim
mkdir -p "$SOURCEPARTS" "$LISTS_DIR/partial" "$SHIM_DIR"
chmod 755 "$SOURCEPARTS"
chmod 777 "$LISTS_DIR" "$LISTS_DIR/partial"

# ---- 依赖包列表 -------------------------------------------------------------
# 显式参数或 BROWSER_DEPS_PACKAGES 优先（离线/模拟）。否则从 Playwright 解析：
# 1.65+ 的 `install-deps --dry-run` 只执行 `apt-get install -s` 报告缺失包，不再打印
# 安装命令；因此注入临时 apt-get 垫片捕获其完整包列表，旧版（打印命令）则解析输出。
PACKAGES=()
if (($# > 0)); then
  PACKAGES=("$@")
elif [[ -n ${BROWSER_DEPS_PACKAGES:-} ]]; then
  read -r -a PACKAGES <<<"$BROWSER_DEPS_PACKAGES"
else
  PW_CLI=${BROWSER_DEPS_PLAYWRIGHT:-$ROOT_DIR/frontend/node_modules/.bin/playwright}
  [[ -x $PW_CLI ]] || die "找不到 Playwright 可执行文件 $PW_CLI；先 npm ci 或设置 BROWSER_DEPS_PACKAGES"
  cat >"$SHIM_DIR/apt-get" <<'SHIM'
#!/usr/bin/env bash
# 仅用于捕获 Playwright dry-run 的包列表，不执行安装。
if [[ ${1:-} == install ]]; then
  printf '%s\n' "$@" >"${BROWSER_DEPS_PACKAGE_DUMP:?}"
  echo "0 upgraded, 0 newly installed, 0 to remove and 0 not upgraded."
  exit 0
fi
echo "browser-deps shim: unexpected apt-get invocation: $*" >&2
exit 1
SHIM
  chmod 755 "$SHIM_DIR/apt-get"
  package_dump=$TMP_DIR/playwright-packages.txt
  log "解析 Chromium 依赖：$PW_CLI install-deps --dry-run chromium"
  if ! dry_run=$(PATH="$SHIM_DIR:$PATH" BROWSER_DEPS_PACKAGE_DUMP="$package_dump" \
      "$PW_CLI" install-deps --dry-run chromium 2>"$TMP_DIR/dry-run.err"); then
    cat "$TMP_DIR/dry-run.err" >&2
    [[ -n $dry_run ]] && printf '%s\n' "$dry_run" >&2
    die 'playwright install-deps --dry-run chromium 执行失败'
  fi
  package_line=''
  if [[ -s $package_dump ]]; then
    mapfile -t dump_args <"$package_dump"
    for ((i = 0; i < ${#dump_args[@]}; i++)); do
      if [[ ${dump_args[i]} == --no-install-recommends ]]; then
        package_line="${dump_args[*]:i+1}"
        break
      fi
    done
  else
    install_line=$(grep -m1 -- '--no-install-recommends' <<<"$dry_run" || true)
    [[ -n $install_line ]] || die 'Playwright dry-run 输出中没有依赖包列表'
    package_line=${install_line#*--no-install-recommends }
  fi
  package_line=${package_line//\'/}
  package_line=${package_line//\"/}
  read -r -a PACKAGES <<<"$package_line"
fi
((${#PACKAGES[@]} > 0)) || die 'Chromium 依赖包列表为空'
for pkg in "${PACKAGES[@]}"; do
  [[ $pkg =~ ^[a-z0-9][a-z0-9.+:-]*$ ]] || die "非法的依赖包名：'$pkg'"
done

# ---- 源定义 -----------------------------------------------------------------
# 每个 spec 形如 archive|security；备用源可用 archive@security 指定独立安全源。
SPECS=("$PRIMARY|$PRIMARY_SECURITY")
for fallback in $FALLBACKS; do
  if [[ $fallback == *@* ]]; then
    SPECS+=("${fallback%@*}|${fallback#*@}")
  else
    SPECS+=("$fallback|$fallback")
  fi
done

write_sources() { # archive security suite_file
  local archive=$1 security=$2 file=$3
  [[ $archive == */ ]] && archive=${archive%/}
  [[ $security == */ ]] && security=${security%/}
  cat >"$file" <<EOF
Types: deb
URIs: $archive
Suites: $CODENAME $CODENAME-updates $CODENAME-backports
Components: main restricted universe multiverse
Signed-By: $KEYRING

Types: deb
URIs: $security
Suites: $CODENAME-security
Components: main restricted universe multiverse
Signed-By: $KEYRING
EOF
}

APT_OPTS=(
  -o "Acquire::Retries=$APT_RETRIES"
  -o "Acquire::http::Timeout=$HTTP_TIMEOUT"
  -o "Acquire::https::Timeout=$HTTP_TIMEOUT"
  -o "Acquire::ftp::Timeout=$HTTP_TIMEOUT"
  -o "Acquire::http::Pipeline-Depth=0"
  -o "Acquire::Queue-Mode=access"
  -o "DPkg::Lock::Timeout=60"
  -o "Dir::Etc::sourcelist=/dev/null"
  -o "Dir::Etc::sourceparts=$SOURCEPARTS/"
  -o "Dir::State::lists=$LISTS_DIR"
)

START_SECONDS=$SECONDS
DEADLINE=$((START_SECONDS + TOTAL_TIMEOUT))

remaining() {
  echo $((DEADLINE - SECONDS))
}

# run_phase <阶段名> <日志文件> <阶段限时> <apt 参数...>
# 返回 apt/timeout 的退出码；124/137 表示超时。
run_phase() {
  local phase=$1 log_file=$2 limit=$3
  shift 3
  local rem
  rem=$(remaining)
  if ((rem <= 0)); then
    err "总限时 ${TOTAL_TIMEOUT}s 已用尽，跳过：$phase"
    return 124
  fi
  ((limit > rem)) && limit=$rem
  local -a cmd=()
  [[ -n $TIMEOUT_BIN ]] && cmd+=("$TIMEOUT_BIN" -k 5 "${limit}s")
  cmd+=("${ELEVATE[@]}" env DEBIAN_FRONTEND=noninteractive APT_LISTCHANGES_FRONTEND=none \
    "$APT_GET" "${APT_OPTS[@]}" "$@")
  log "执行 $phase（限时 ${limit}s）：${cmd[*]}"
  "${cmd[@]}" 2>&1 | tee "$log_file"
  local rc=${PIPESTATUS[0]}
  if ((rc == 124 || rc == 137)); then
    err "$phase 超时（${limit}s，exit=$rc）"
  fi
  return "$rc"
}

show_failure() { # log_file
  log "失败原因（$1 末尾 20 行）："
  tail -n 20 "$1" 2>/dev/null | sed 's/^/  | /'
}

log "Ubuntu $CODENAME / $ARCH；包数=${#PACKAGES[@]}；源=${#SPECS[@]}；重试=Acquire::Retries=$APT_RETRIES；连接/读取超时=${HTTP_TIMEOUT}s；update限时=${UPDATE_TIMEOUT}s；install限时=${INSTALL_TIMEOUT}s；总限时=${TOTAL_TIMEOUT}s"
log "主源：$PRIMARY（security: $PRIMARY_SECURITY）"
log "备用源：$FALLBACKS"

FAILURES=()
ATTEMPT=0
for spec in "${SPECS[@]}"; do
  ATTEMPT=$((ATTEMPT + 1))
  archive=${spec%%|*}
  security=${spec#*|}
  write_sources "$archive" "$security" "$SOURCEPARTS/ubuntu.sources"
  # 每次尝试使用独立的包索引，避免回退后仍从主源索引解析下载地址。
  rm -rf "$LISTS_DIR"
  mkdir -p "$LISTS_DIR/partial"
  chmod 777 "$LISTS_DIR" "$LISTS_DIR/partial"
  log "---- 尝试 $ATTEMPT/${#SPECS[@]}：$archive（security: $security）----"
  log "当前源文件 $SOURCEPARTS/ubuntu.sources："
  sed 's/^/  | /' "$SOURCEPARTS/ubuntu.sources"

  update_log=$TMP_DIR/attempt-$ATTEMPT-update.log
  run_phase "apt-get update（$archive）" "$update_log" "$UPDATE_TIMEOUT" update
  rc=$?
  # apt-get update 只要有一个源成功就返回 0；archive 已死而 security 仍可用时
  # 会误判为成功。显式把 Err/E 行或连接失败视为本源失败，立即切换备用源。
  if ((rc == 0)) && grep -qE '^(Err|E): |Failed to fetch|Could not connect|Unable to connect' "$update_log"; then
    err "apt-get update 日志包含源错误，按失败处理"
    rc=100
  fi
  if ((rc != 0)); then
    show_failure "$update_log"
    FAILURES+=("$archive: apt-get update 失败/超时（rc=$rc）")
    ((rc == 124 || rc == 137)) && TIMED_OUT=1
    continue
  fi

  install_log=$TMP_DIR/attempt-$ATTEMPT-install.log
  run_phase "apt-get install --no-install-recommends（$archive）" "$install_log" "$INSTALL_TIMEOUT" \
    install -y --no-install-recommends "${PACKAGES[@]}"
  rc=$?
  if ((rc != 0)); then
    show_failure "$install_log"
    FAILURES+=("$archive: apt-get install 失败/超时（rc=$rc）")
    ((rc == 124 || rc == 137)) && TIMED_OUT=1
    continue
  fi

  log "成功：已从 $archive 安装 ${#PACKAGES[@]} 个包（尝试 $ATTEMPT/${#SPECS[@]}，总耗时 $((SECONDS - START_SECONDS))s）"
  exit 0
done

err "所有 ${#SPECS[@]} 个源均失败（总耗时 $((SECONDS - START_SECONDS))s）："
for failure in "${FAILURES[@]}"; do
  err "  - $failure"
done
if (( $(remaining) <= 0 )); then
  err "总限时 ${TOTAL_TIMEOUT}s 已用尽"
  exit 124
fi
if [[ ${TIMED_OUT:-0} == 1 ]]; then
  err '存在超时失败；已用尽有限重试/备用源，未无限等待'
fi
exit 3
