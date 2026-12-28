# 296 Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:executing-plans to implement this plan task-by-task.

**Goal:** 将已批准的 295 契约落在独立管理域，默认关闭。

**Architecture:** HTTPS 代理只向本机 ACL socket 转发；单站宿主持项目锁，复用原工具，以受限持久账本和 cutover journal 分别记录请求和放写边界。

**Tech Stack:** Python 3.11+ 标准库、OpenSSL、Compose v2、原生 JS、systemd。

## Global Constraints

仅本地提交；不碰生产、真实 Docker 或真实站点。单项目、固定签名离线投递、独立管理员，未知即阻断。

---

- [ ] `tests/test_update_host.py` 先验证签名/版本/doctor 拒绝、互斥、重放和释放边界，再实现 `scripts/update_host.py` 的 `Manager.status()/submit()` 与执行器，运行 `python -m pytest -q tests/test_update_host.py` 并提交。
- [ ] `tests/test_update_api.py` 与 `tests/update_console.test.cjs` 先验证鉴权、请求白名单、故障和重连，再实现 `scripts/update_api.py`、`scripts/console/` 和设置说明；运行 pytest、node --test 并提交。
- [ ] `deploy/inapp-update/` 提供安装和禁用配置，`docs/inapp-update.md` 说明授权、验收和恢复，更新 README、升级指南；跑已有离线回归和静态检查，将结果及限制写入 `docs/reports/296-inapp-update-full.md` 后提交。
