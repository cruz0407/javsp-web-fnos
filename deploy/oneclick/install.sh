#!/bin/sh
# JavSP 个人版一键升级：把 docker-compose.override.yml 放进现有 Compose 目录，
# 并重建一次 JavSP + Watchtower，让 JavSP 带上升级标签与环境变量。
#
# 用法: sh deploy/oneclick/install.sh <Compose 目录>
#
# 约束：不覆盖已存在的 override；不停止/卸载其他服务；不改原 Compose；
# 不触碰旧的 fnos-personal 更新助手；不在输出或命令行打印 token。
set -eu

usage() {
    echo "用法: sh deploy/oneclick/install.sh <Compose 目录>" >&2
    echo "例如: sh deploy/oneclick/install.sh /vol1/1000/javsp/compose-smart-plan" >&2
}

case "${1:-}" in
    -h|--help) usage; exit 0;;
esac
if [ "$#" -ne 1 ]; then
    usage
    exit 2
fi

dir=$1
if [ ! -d "$dir" ]; then
    echo "Compose 目录不存在: $dir" >&2
    exit 1
fi

override="$dir/docker-compose.override.yml"
if [ -e "$override" ] || [ -L "$override" ]; then
    echo "已存在 $override：不会覆盖。请先核对现有 override；如需重新安装，请自行备份并移走旧文件后再运行。" >&2
    exit 1
fi

script_dir=$(CDPATH= cd -- "$(dirname -- "$0")" && pwd)
src="$script_dir/docker-compose.override.yml"
if [ ! -f "$src" ]; then
    echo "找不到 $src：请在完整仓库中运行本脚本。" >&2
    exit 1
fi

if ! command -v docker >/dev/null 2>&1; then
    echo "未找到 docker 命令；请在飞牛 fnOS 宿主以 root（或 docker 组用户）运行。" >&2
    exit 1
fi
if ! docker compose version >/dev/null 2>&1; then
    echo "需要 Docker Compose v2（docker compose 子命令）。" >&2
    exit 1
fi

found=''
for name in compose.yaml compose.yml docker-compose.yaml docker-compose.yml; do
    if [ -f "$dir/$name" ]; then
        found=$name
        break
    fi
done
if [ -z "$found" ]; then
    echo "在 $dir 未找到 compose.yaml / compose.yml / docker-compose.yaml / docker-compose.yml。" >&2
    exit 1
fi

# 服务名必须是 javsp-web-fnos，否则 override 不会生效；在写入文件前先确认并退出。
if ! (cd "$dir" && docker compose -f "$found" config --services 2>/dev/null | grep -qx 'javsp-web-fnos'); then
    echo "在 $dir/$found 未找到名为 javsp-web-fnos 的服务，或 Compose 配置无法解析。" >&2
    echo "请按 docs/oneclick-update.md 调整 override 中的服务名后再试；本次未写入任何文件。" >&2
    exit 1
fi

install -m 0644 "$src" "$override"
echo "已写入 $override"

# 先显式拉取最新镜像：本地已有旧 latest 时 `docker compose up -d` 不会重新拉取，
# 用户会仍看到旧镜像里的旧设置页。pull 只下载镜像、不重建/停止现有容器；失败时
# 移走本次写入的 override 并退出，不执行 up，原容器保持不动。
if ! (cd "$dir" && docker compose pull javsp-web-fnos javsp-watchtower); then
    rm -f "$override"
    echo "拉取最新镜像失败：已移除本次写入的 $override，原服务未改动。请检查网络/镜像仓库后重试。" >&2
    exit 1
fi

(cd "$dir" && docker compose up -d --no-deps javsp-web-fnos javsp-watchtower)

cat <<EOF

完成。以后升级只需：打开 JavSP「系统设置 → 系统更新」→ 点击「一键升级到最新版」。
- Watchtower 只按按钮触发更新（不周期轮询），只处理带标签的 javsp-web-fnos。
- 原有挂载、设备、端口、网络与 Compose 文件保持不变；升级期间容器会短暂重启，不做自动备份。
- 如服务名不是 javsp-web-fnos 或镜像不是 ghcr.io/cruz0407/javsp-web-fnos:latest，见 docs/oneclick-update.md。
- 查看容器: cd $dir && docker compose ps
- 查看 Watchtower 日志: cd $dir && docker compose logs --tail=100 javsp-watchtower
- 停止 Watchtower: cd $dir && docker compose stop javsp-watchtower
- 本脚本不显示 token；如需更换默认本地 token，在 $dir 的 .env 写入 JAVSP_UPDATE_TOKEN=新值 后执行 docker compose up -d。
EOF
