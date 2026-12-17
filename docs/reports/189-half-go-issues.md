# 189/191 半 Go 问题总清单（master list，全 Go 同步修对照）

- 用途：记录半 Go（go 分支/预览镜像）实测碰到的全部问题；**全 Go（go-full）凡同源者必须同样修复**，修完过 P9 全路由审计+对照 Python 功能冒烟才重部署/验收。
- 状态记法：✅已修(批次/分支) / 🔧修复中(批次) / ⏳待修 / 🌐环境非代码 / ⚠️流程。
- 生产 Python(8090/sha-04fade5) 全程未动；预览容器隔离。

## A. 功能缺口（半 Go 实测暴露）
| # | 问题 | 根因 | 状态 | 全 Go 是否同修 |
|---|---|---|---|---|
| A1 | 40帧预览拼图不显示、详情图慢 | **误诊更正**：artwork 51 路由 B3 已挂载(非 stub)。真根因①预览指纹 Go sha256[:16] vs Python[:32]→NAS Python 写的预览状态全失配→GET /preview 404；②派生重采样比 Pillow 慢3-5x | ✅ P5(84d08a03, go=bf942a29)：32位对齐+Pillow 同构 box预降+定点Catmull-Rom(66/74/134→37/48/97ms, MAE≤3)+媒体回落 | 是：cherry-pick P5 到 go-full |
| A2 | 人工验证中心 noVNC「无法连接到服务器」 | **误诊更正**：supervisor 行 B7 已有；真因=一次性后台 supervisor 在 NAS 死掉无 respawn/就绪门→stale control socket→EnsureDesktop/5900 无后端 | ✅ P6(bbf1967e, go=b54a30d5)：bounded backoff respawn+flock 单 owner+就绪门+novnc binary 子协议；5 Go e2e+4 POSIX entrypoint 测试；CI 三 job 绿、go-preview-b172711 | 是：cherry-pick P6；NAS runbook 复验(supervisor 存活/vnc-start/noVNC 帧/kill-respawn)随统一镜像 17fdc0d |
| A3 | 发现页 MissAV/JavLibrary/JavRanking 红框源全挂（JavDB/FC2 正常） | **误诊更正**：javranking provider+seam+wire tick、MissAV 4跳、JavLibrary CF/CookieCloud/镜像链、terminal_reason 在 go 基线已存在且单测锁定；真缺口仅 P3c 引擎交换点+head-only 兜底 | ✅ P8(9850e1cb+0e2a9f7e, go=9010c29)：自 go-full 原样移植 browser 28文件+wire 接线(默认python一键回退)；24包绿+CI Go job 绿 | go-full 已含 P3c；**NAS 复验需设 JAVSP_BROWSER_ENGINE=go** 复验四红框板刷新+JavDB/FC2 不回归 |
| A4 | 系统设置 FFmpeg「硬解验证失败/回退软解」但设备可用 | 根因细化：bookworm ffmpeg5.1.9 缺 FFmpeg6.0+ verbose 行「because of requested hwaccel method vaapi」→verify 误报静默回退；基镜像与生产不一致 | ✅ P7：runtime=python:3.12-slim(trixie,ffmpeg7.1.6)+go-build golang:1.24-trixie+verify_preview_vaapi.py+CI 基镜像/发行版相等断言+verify 语义对照；go-preview-ff14354 发布 | 是：cherry-pick P7；**NAS 真机 --require-hardware 复验待跑**(GitHub runner 无 GPU) |
| A5 | 影片库首屏/冷启动慢 | overview 冷路径逐片 stat；每片独立目录布局下 B10 目录缓存无收益（下限每片一次 stat）；派生图冷生成 | ⏳ 优化项：inotify/事件驱动失效或布局感知缓存；首屏预热 | 是 |
| A6 | 自定义 .py 刮削器不可用 | 业主决策纯 Go 弃 L2（破坏性变更，已文档化） | ✅ 决策非 bug；L3 recipe 未来 | 同决策 |

## B. Parity/正确性缺陷（迭代中已修或待修）
| # | 问题 | 状态 | 全 Go |
|---|---|---|---|
| B1 | JAVSP_WEB_DISABLED_BUILT_INS 缺键传 null（Python 恒 []）→ python -m javsp TypeError | ✅ B11(go+go-full) | 已含 |
| B2 | PYTHONPATH 缺仓库根 → No module named javsp_web | ✅ B11 | 已含 |
| B3 | P1/P2 合并 sites 私有 helper 同名冲突致基线编译失败 | ✅ W-int | 已含 |
| B4 | fc2 NotFound 消息前缀应 'fc2:'（parsing 传 site 短名） | ✅ P2 | 已含 |
| B5 | 显式 part_numbers 0 应生成 -CD0 而非无后缀 | ✅ P4b1 | 已含 |
| B6 | HTML5-vs-lxml：tbody 插入/mgstage 游离 td/EUC-JP wave-dash U+301C | ✅ P1 | 已含 |
| B7 | 终态 terminal_reason 移植 parity 缺口 | ✅ P3c | 已含 |
| B8 | f101w Go rod 快读取命中 372B head-only 骨架即判 done（0/3） | ✅ P3c(go-full)；go 待 P8 cherry-pick | 已含(go-full) |
| B9 | **生产 Python UC browser_stealth.install 缺 userAgentMetadata → javlibrary 0/3**（补上 3/3） | ⏳ **Python 侧也要修**（生产+半 Go+全 Go 共用 browser_stealth.py） | 是（Python 共用） |
| B10 | reaper WNOHANG 空转误判抢子进程 / ResolveURL 缺 ws404 / CfT zip 误选 LICENSE | ✅ P3b-linux | 已含 |
| B11 | NFO genre/tag 块顺序差异（Python list(set) 哈希随机化）→ canonical 后一致 | ✅ P4a（归因非缺陷） | 已含 |

## C. 环境/平台（非代码缺陷，如实记录）
| # | 问题 | 状态 |
|---|---|---|
| C1 | javlibrary 在 MSP/SJC/IAD 数据中心出口对称 240s 超时=出口不可过（非 Go 缺陷）；家宽出口待 NAS A/B | 🌐  NAS 家宽 A/B+48h soak |
| C2 | 本机 TUN/Clash 间歇故障致 GitHub 全路由 SSL 断（~1h+多次） | 🌐 业主重启代理/切节点 |
| C3 | 百炼 deepseek-flash 输入/输出内容审查拦成人夹具/代码（DataInspectionFailed） | 🌐 模型策略：涉成人轻活 DS 官方、重活/被拦百炼 qwen4-max |
| C4 | deepseek-official/micu 余额不足（402/403）；DS 官方后充值 | 🌐 额度管理 |
| C5 | trim-cli docker create 的 bind rw 不生效/不支持 volume/device；file 写 scope 拒 | 🌐 平台限制→改 SSH+真 docker CLI 部署 |
| C6 | worker sleep 1500 长阻塞触发 tool-quiet | ⚠️ 已指引短轮询 |

## D. 流程/交付教训
| # | 问题 | 纠正 |
|---|---|---|
| D1 | **半成品（含大量 501 stub）被部署当「可验收」** | 硬门禁：231/231 无 stub + 逐族 parity 全绿 + P9 审计才重部署/验收/切换 |
| D2 | 预览 data 留诊断临时账号 diag_tmp | 重部署时清理 |
| D3 | 方案讨论「做低风险部分」被误执行为改 live code（189 Dockerfile 误改已回滚） | 无明确开工指令不动 live |

## E. 全 Go 待修同步清单（go-full）
1. A1 cherry-pick P5(84d08a03) 到 go-full（预览指纹32位+派生快路径+媒体回落；非端点缺失）。
2. A2 cherry-pick P6 到 go-full（supervisor respawn/就绪门/binary 子协议）；NAS runbook 复验。
3. A4 cherry-pick P7 到 go-full（trixie/ffmpeg7.1.6/verify 语义）；NAS 真机 --require-hardware 复验。
4. A3 NAS 端到端复验红框源（设 JAVSP_BROWSER_ENGINE=go；provider/seam/P3c 已齐）。
5. B9 Python browser_stealth userAgentMetadata（生产+半 Go+全 Go 共用，单独修）。
6. A5 首屏/冷路径优化（inotify/布局感知缓存/预热）。
7. C1 NAS 家宽 A/B + 48h soak（业主/代跑）。
8. P9 全路由审计 + 对照 Python 功能冒烟（门禁）。