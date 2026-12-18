# 189/191 半 Go 问题总清单（master list，全 Go 同步修对照）

- 用途：记录半 Go（go 分支/预览镜像）实测碰到的全部问题；**全 Go（go-full）凡同源者必须同样修复**，修完过 P9 全路由审计+对照 Python 功能冒烟才重部署/验收。
- 状态记法：✅已修(批次/分支) / 🔧修复中(批次) / ⏳待修 / 🌐环境非代码 / ⚠️流程。
- 生产 Python(8090/sha-04fade5) 全程未动；预览容器隔离。

## A. 功能缺口（半 Go 实测暴露）
| # | 问题 | 根因 | 状态 | 全 Go 是否同修 |
|---|---|---|---|---|
| A1 | 40帧预览拼图不显示、详情图慢 | **误诊更正**：artwork 51 路由 B3 已挂载(非 stub)。真根因①预览指纹 Go sha256[:16] vs Python[:32]→NAS Python 写的预览状态全失配→GET /preview 404；②派生重采样比 Pillow 慢3-5x | ✅ P5(84d08a03, go=bf942a29)：32位对齐+Pillow 同构 box预降+定点Catmull-Rom(66/74/134→37/48/97ms, MAE≤3)+媒体回落 | ✅ 192 已同步 go-full（5556ca59 = 84d08a03） |
| A2 | 人工验证中心 noVNC「无法连接到服务器」 | **误诊更正**：supervisor 行 B7 已有；真因=一次性后台 supervisor 在 NAS 死掉无 respawn/就绪门→stale control socket→EnsureDesktop/5900 无后端 | ✅ P6(bbf1967e, go=b54a30d5)：bounded backoff respawn+flock 单 owner+就绪门+novnc binary 子协议；5 Go e2e+4 POSIX entrypoint 测试；CI 三 job 绿、go-preview-b172711 | ✅ 192 已同步 go-full（388fdc9d + 610ba6c7）；NAS runbook 复验随统一镜像 |
| A3 | 发现页 MissAV/JavLibrary/JavRanking 红框源全挂（JavDB/FC2 正常） | **误诊更正**：javranking provider+seam+wire tick、MissAV 4跳、JavLibrary CF/CookieCloud/镜像链、terminal_reason 在 go 基线已存在且单测锁定；真缺口仅 P3c 引擎交换点+head-only 兜底 | ✅ P8(9850e1cb+0e2a9f7e, go=9010c29)：自 go-full 原样移植 browser 28文件+wire 接线(默认python一键回退)；24包绿+CI Go job 绿 | ✅ go-full 已含 P3c；192 同步 9850e1cb（1adaecd6，仅 REPORT：browser 包与 wire 接线 go-full 已同源同内容）；**NAS 复验需设 JAVSP_BROWSER_ENGINE=go** |
| A4 | 系统设置 FFmpeg「硬解验证失败/回退软解」但设备可用 | 根因细化：bookworm ffmpeg5.1.9 缺 FFmpeg6.0+ verbose 行「because of requested hwaccel method vaapi」→verify 误报静默回退；基镜像与生产不一致 | ✅ P7：runtime=python:3.12-slim(trixie,ffmpeg7.1.6)+go-build golang:1.24-trixie+verify_preview_vaapi.py+CI 基镜像/发行版相等断言+verify 语义对照；go-preview-ff14354 发布 | ✅ 192 已同步 go-full（35be462e + 17541b6c）；**NAS 真机 --require-hardware 复验待跑** |
| A5 | 影片库首屏/冷启动慢 | overview 冷路径逐片 stat；每片独立目录布局下 B10 目录缓存无收益（下限每片一次 stat）；派生图冷生成 | 🔧 192 同步 B10 目录级 stat 快照缓存（634ee1ee）入 go-full；inotify/事件驱动失效/首屏预热仍 ⏳ | ✅ B10 已入 |
| A6 | 自定义 .py 刮削器不可用 | 业主决策纯 Go 弃 L2（破坏性变更，已文档化） | ✅ 决策非 bug；L3 recipe 未来 | 同决策 |

## B. Parity/正确性缺陷（迭代中已修或待修）
| # | 问题 | 状态 | 全 Go |
|---|---|---|---|
| B1 | JAVSP_WEB_DISABLED_BUILT_INS 缺键传 null（Python 恒 []）→ python -m javsp TypeError | ✅ B11(go+go-full) | ✅ 192 同步(8f7e45ad) |
| B2 | PYTHONPATH 缺仓库根 → No module named javsp_web | ✅ B11 | ✅ 192 同步(8f7e45ad) |
| B3 | P1/P2 合并 sites 私有 helper 同名冲突致基线编译失败 | ✅ W-int | 已含 |
| B4 | fc2 NotFound 消息前缀应 'fc2:'（parsing 传 site 短名） | ✅ P2 | 已含 |
| B5 | 显式 part_numbers 0 应生成 -CD0 而非无后缀 | ✅ P4b1 | 已含 |
| B6 | HTML5-vs-lxml：tbody 插入/mgstage 游离 td/EUC-JP wave-dash U+301C | ✅ P1 | 已含 |
| B7 | 终态 terminal_reason 移植 parity 缺口 | ✅ P3c | 已含 |
| B8 | f101w Go rod 快读取命中 372B head-only 骨架即判 done（0/3） | ✅ P3c(go-full)；go 已 P8(9850e1cb) | ✅ 已含 + 192 同步 |
| B9 | **生产 Python UC browser_stealth.install 缺 userAgentMetadata → javlibrary 0/3**（补上 3/3） | ⏳ **Python 侧也要修**（生产+半 Go+全 Go 共用 browser_stealth.py；192 核对 go/go-full/main 三线均未含 userAgentMetadata） | 待修（三线共用） |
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
1. ✅ A1 P5(84d08a03) 已入 go-full（192: 5556ca59）。
2. ✅ A2 P6 已入 go-full（192: 388fdc9d+610ba6c7）；NAS runbook 复验仍待。
3. ✅ A4 P7 已入 go-full（192: 35be462e）；NAS 真机 --require-hardware 复验仍待。
4. ⏳ A3 NAS 端到端复验红框源（设 JAVSP_BROWSER_ENGINE=go；provider/seam/P3c/P8 已齐）。
5. ⏳ B9 Python browser_stealth userAgentMetadata（生产+半 Go+全 Go 共用，三线均未修）。
6. ⏳ A5 首屏/冷路径优化（B10 目录 stat 缓存已入；inotify/布局感知/预热待做）。
7. ⏳ C1 NAS 家宽 A/B + 48h soak（业主/代跑）。
8. 🔧 P9 全路由审计已入 go-full（4ea936c8，231 路由 full205/minimal26/stub0）；对照 Python 功能冒烟门禁待 CI/NAS 跑。
9. ✅ P10/P12/P13/P14/P15/P16/P17/P18/P19 均已同步 go-full（详见 §F）。

## F. 192 · go-full 同步结果（分支 cruz0407/192-gofull-sync，基线 origin/go-full=b7e5a65e）

- 做法：按 go 分支提交时间顺序 cherry-pick -x 逐项同步；冲突处保 go-full 结构（crawler/sites/provider/nfo/organize/browser 未回退）。
- 前置依赖：go-full 原本缺 B10（016799fe 目录 stat 快照）+ B11 env parity（a891a0f6），P14 依赖 B10 故一并同步。
- 核对结论：同步后 `git diff origin/go -- <共享代码>` 仅剩 go-full 独有项（providerengine/browser-linux workflow/browser_ab）。

| 批次 | go 源 commit | go-full 同步 commit | 状态 |
|---|---|---|---|
| B10 | 016799fe + 6a1e0524 | 634ee1ee + 0aadd0b8（+docs） | ✅ 零冲突 |
| B11 env | a891a0f6 (+e872e26d tree-memory) | 8f7e45ad + 3ecf9a83 | ✅（bench_tree_memory.py 冲突取 go 侧） |
| P5 | 84d08a03 | 5556ca59 | ✅ 零冲突 |
| P6 | f6f749d4 + b1727111 | 388fdc9d + 610ba6c7 | ✅ 零冲突 |
| P7 | ff143541 | 35be462e (+17541b6c docs) | ✅ 零冲突 |
| P8 | 9850e1cb | 1adaecd6 | ✅ 仅 REPORT（browser 包/wire 接线 go-full 已同源；go.mod/workflow 冲突取 go-full 侧） |
| P9 | d98bcafe | 4ea936c8 | ✅ 文档（231 路由 full205/minimal26/stub0） |
| P10 | 30db19ca | b11baa74 | ✅ 自动合并零冲突 |
| P12 | 263c7157 | ad8076b3 | ✅ 零冲突 |
| P13 | 493f6fea | 48806d7c | ✅ 零冲突 |
| P14 | 41abf75c | 62c9f1ef | ✅（依赖 B10 先入；library.go/library_cache_test.go 冲突以 B10+go-full 结构适配） |
| P15 | 006782cc | 2c47f8e9 | ✅ 零冲突 |
| P16 | 95dd7a39 | 33131947 | ✅ 零冲突 |
| P17 | f5877aa9 + ab470a26 + c1db96d5 + c8551ad7 + 00793257 | e8a03a70 + de34e705 + 90bfaccd + 2f5739f1 + 23994007 | ✅（workflow branches 行与 test_desktop_lease.py 两处取 go-full 侧；browser_manager.py/tasks.py go-full 已含租约实现） |
| P17(PY) | a4a182ad | （空补丁，Tree 已一致） | ✅ go-full 已具备 |
| P18 | 5bf32c78（main PY 线） | a025e595 | ✅（workflow 冲突：新增 desktop-entrypoint job 追加，保 go-full go job） |
| P19 | 65f96e55 | 2c75e5c6 (+6f9dd9db docs) | ✅（go.mod/go.sum 合并 go-full goquery/cascadia + utls/brotli/circl/klauspost/x-crypto） |
| 文档 | 423b8d6c/1363fbdc/bbf1967e/0e2a9f7e/9ad6107e/e6c3c62b/143cffd1/0da64832 | cf5a2f4d/15626c3d/c3d60cb2/a437a05d/17541b6c/f65792a4/6f9dd9db/ff0d5fcd | ✅ |

- CI 接线：`.github/workflows/docker-fnos.yml` push 分支加 `cruz0407/192-gofull-sync`，go-preview 条件含本分支，生产 Python build job 对本分支跳过（沿用 go-dev 先例）。
- 验证（本机 Windows，CGO_ENABLED=0，CI 走 cgo+libwebp）：go build ./... / go vet ./... / GOOS=linux go build+vet 全绿；go test ./... 31 包 ok（含 artwork 33s / fnos 27s / wire 13.5s）；pytest test_desktop_lease+test_discovery_subscriptions+test_idle_desktop 43 passed/7 skipped；POSIX entrypoint 8 测本机 skip（非 POSIX）；frontend npm test 184/184 pass。
- 仍待（非本轮可完成）：B9 Python browser_stealth.userAgentMetadata（三线均未修）；A5 inotify/首屏预热；C1 NAS 家宽 A/B+48h soak；NAS 真机 P7 --require-hardware 与 P6 runbook 复验；P9 门禁后统一镜像验收；CI（cgo）真机跑一遍。
