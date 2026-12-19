# 209 后续：预览字体短空闲释放 A/B 实验

- 生成（UTC）：`2026-12-19T16:50:37Z` · 平台 `nt / python 3.12.10`
- 变体：`baseline=C:\Users\CRUZ\AppData\Local\Temp\halfgo209-tools\javsp-go-209-baseline.exe,release=C:\Users\CRUZ\AppData\Local\Temp\halfgo209-tools\javsp-go-209-release.exe`；字体空闲 TTL env=`15` s；空闲检查点 `[10, 30, 60, 120, 300]` s
- 夹具：24 部影片（10 部带真实 6s mp4 作为预览目标）

## 1. 分阶段对照（同一夹具/请求序列，各自全新进程与 data 副本）

| 阶段 | 变体 | 请求(片) | 轮询 wall s | 主进程 CPU s | 树 CPU s | 失败 |
| --- | --- | ---: | ---: | ---: | ---: | ---: |
| P1 | baseline | 2 | 0.853 | 0.297 | 0.297 | 0 |
| P1 | release | 2 | 0.892 | 0.25 | 0.25 | 0 |
| R1 | baseline | 2 | 0.745 | 0.312 | 0.312 | 0 |
| R1 | release | 2 | 0.666 | 0.359 | 0.359 | 0 |
| R2 | baseline | 2 | 0.646 | 0.359 | 0.359 | 0 |
| R2 | release | 2 | 0.736 | 0.219 | 0.219 | 0 |
| C1 | baseline | 4 | 0.834 | 0.688 | 0.688 | 0 |
| C1 | release | 4 | 1.616 | 0.891 | 0.891 | 0 |

## 2. 空闲回落（无强制 GC；HeapAlloc/HeapReleased 为 /debug/memstats 原值，Working Set 为进程树）

| 检查点 s | 变体 | 实际 s | HeapAlloc MiB | HeapIdle MiB | HeapReleased MiB | WorkingSet MiB | Private MiB | NumGC |
| ---: | --- | ---: | ---: | ---: | ---: | ---: | ---: | ---: |
| 10.0 | baseline | 10.03 | 38.74 | 29.2 | 12.75 | 79.15 | 78.61 | 8 |
| 10.0 | release | 10.03 | 37.33 | 26.95 | 19.3 | 68.34 | 67.86 | 7 |
| 30.0 | baseline | 30.03 | 38.77 | 29.2 | 12.75 | 79.16 | 78.61 | 8 |
| 30.0 | release | 30.04 | 37.37 | 26.91 | 19.3 | 68.31 | 67.8 | 7 |
| 60.0 | baseline | 60.12 | 39.38 | 28.91 | 12.75 | 85.01 | 79.91 | 8 |
| 60.0 | release | 60.04 | 37.91 | 26.48 | 19.3 | 74.11 | 69.09 | 7 |
| 120.0 | baseline | 120.17 | 39.86 | 28.7 | 12.75 | 85.1 | 79.94 | 8 |
| 120.0 | release | 120.02 | 38.48 | 25.86 | 19.3 | 74.21 | 69.2 | 7 |
| 300.0 | baseline | 300.03 | 29.57 | 38.8 | 35.38 | 62.72 | 57.29 | 10 |
| 300.0 | release | 300.02 | 10.64 | 53.8 | 52.26 | 41.42 | 36.2 | 9 |

## 3. 重开代价与并发压力

| 变体 | R1-R2 wall s | R1-R2 主进程 CPU s | 四路并发全部 done | 像素/字节一致性 |
| --- | ---: | ---: | --- | --- |
| baseline | 0.099 | -0.047 | True | 跨变体/阶段同片 sha256 一致: 是 |
| release | -0.07 | 0.14 | True | 跨变体/阶段同片 sha256 一致: 是 |

- 比对预览图张数/哈希：10 部影片；不一致项 0。

## 4. 结论与取舍

- 最后一个空闲点（300.0s）：HeapAlloc baseline 29.57 MiB vs release 10.64 MiB（释放方案少 18.93 MiB）；树 Working Set 62.72 vs 41.42 MiB。
- 重开代价（R1 重开 − R2 热态）：wall -0.07 s vs baseline 0.099 s；主进程 CPU 0.14 s vs -0.047 s。
- 四路并发 + 跨阶段/跨变体拼图 sha256：10 部影片，不一致 0 项。

