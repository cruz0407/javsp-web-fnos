# 264 overview benchmark

- 机器: Linux-7.0.0-1024-azure-x86_64-with-glibc2.43 · CPU 4 逻辑核 · Python 3.12.16 · SQLite 3.46.1
- 夹具: `/home/runner/work/javsp-web-fnos/javsp-web-fnos/perf-fixtures` · 热请求 200 次（limit=24）、探针 100 次（limit=1 / 无 limit）、并发 5×40；冷启动 3 次取中位

## 规模 1000 部（顺序: current-go, current-go-ttl0, d5-go, 3911-go, py-final）

| 指标 | current-go | current-go-ttl0 | d5-go | 3911-go | py-final |
| --- | ---: | ---: | ---: | ---: | ---: |
| 冷启动 /health 中位 ms | 42.26 | 42.35 | 42.37 | 22.06 | 860.11 |
| 冷 overview 首请求中位 ms | 19.27 | 22.73 | 18.45 | 18.18 | 114.19 |
| 空闲 RSS MiB | 67.3 | 67.0 | 66.8 | 67.3 | 85.5 |
| 峰值 RSS/HWM MiB | 73.0 | 73.4 | 71.3 | 72.6 | 96.8 |
| Go heap_alloc MiB | 32.6 | 32.6 | 32.6 | 32.5 | — |
| 冷启动后首 overview ms | 19.58 | 21.78 | 17.97 | 18.64 | 117.27 |
| overview_limit24 p50 ms | 0.65 | 2.08 | 2.0 | 2.08 | 15.54 |
| overview_limit24 p95 ms | 0.72 | 3.09 | 3.16 | 3.27 | 16.09 |
| overview_limit24 bytes | 33740 | 33740 | 32636 | 32636 | 32636 |
| overview_limit24 errors | 0 | 0 | 0 | 0 | 0 |
| overview_limit1 p50 ms | 0.58 | 2.11 | 2.0 | 2.03 | 15.41 |
| overview_limit1 p95 ms | 0.63 | 2.94 | 3.01 | 3.03 | 16.08 |
| overview_limit1 bytes | 1727 | 1727 | 1681 | 1681 | 1681 |
| overview_limit1 errors | 0 | 0 | 0 | 0 | 0 |
| overview_nolimit p50 ms | 0.63 | 2.12 | 2.07 | 1.99 | 15.59 |
| overview_nolimit p95 ms | 0.67 | 3.3 | 3.47 | 2.9 | 16.01 |
| overview_nolimit bytes | 33740 | 33740 | 32636 | 32636 | 32636 |
| overview_nolimit errors | 0 | 0 | 0 | 0 | 0 |
| 304 命中率 | 1.0 | 1.0 | 1.0 | 1.0 | 1.0 |
| 5 并发 limit=24 p95 ms | 2.89 | 4.97 | 5.03 | 4.59 | 39.2 |
| 5 并发 limit=24 req/s | 2900.1 | 1501.9 | 1479.9 | 1557.6 | 156.2 |
| 5 并发 limit=1 p95 ms | 2.44 | 5.35 | 4.52 | 4.56 | 41.75 |
| 过期探测首请求 ms |  |  |  |  |  |

## 规模 10000 部（顺序: py-final, 3911-go, d5-go, current-go-ttl0, current-go）

| 指标 | py-final | 3911-go | d5-go | current-go-ttl0 | current-go |
| --- | ---: | ---: | ---: | ---: | ---: |
| 冷启动 /health 中位 ms | 900.43 | 83.14 | 124.15 | 164.62 | 164.61 |
| 冷 overview 首请求中位 ms | 983.61 | 42.06 | 40.83 | 73.15 | 57.11 |
| 空闲 RSS MiB | 85.5 | 134.4 | 131.0 | 126.8 | 134.2 |
| 峰值 RSS/HWM MiB | 175.2 | 151.9 | 148.0 | 149.9 | 135.4 |
| Go heap_alloc MiB | — | 73.4 | 81.4 | 61.6 | 81.9 |
| 冷启动后首 overview ms | 999.2 | 38.69 | 60.16 | 71.41 | 58.18 |
| overview_limit24 p50 ms | 120.69 | 16.49 | 17.45 | 16.62 | 0.64 |
| overview_limit24 p95 ms | 125.48 | 31.2 | 32.83 | 32.61 | 0.71 |
| overview_limit24 bytes | 32755 | 32755 | 32755 | 33859 | 33859 |
| overview_limit24 errors | 0 | 0 | 0 | 0 | 0 |
| overview_limit1 p50 ms | 120.2 | 16.9 | 16.76 | 16.24 | 0.59 |
| overview_limit1 p95 ms | 124.46 | 31.31 | 31.74 | 30.67 | 0.64 |
| overview_limit1 bytes | 1687 | 1687 | 1687 | 1733 | 1733 |
| overview_limit1 errors | 0 | 0 | 0 | 0 | 0 |
| overview_nolimit p50 ms | 120.56 | 17.27 | 16.6 | 16.31 | 0.64 |
| overview_nolimit p95 ms | 125.06 | 31.45 | 31.02 | 33.52 | 0.69 |
| overview_nolimit bytes | 32755 | 32755 | 32755 | 33859 | 33859 |
| overview_nolimit errors | 0 | 0 | 0 | 0 | 0 |
| 304 命中率 | 1.0 | 1.0 | 1.0 | 1.0 | 1.0 |
| 5 并发 limit=24 p95 ms | 143.91 | 47.26 | 34.57 | 34.92 | 2.69 |
| 5 并发 limit=24 req/s | 36.5 | 166.7 | 242.0 | 169.5 | 2998.8 |
| 5 并发 limit=1 p95 ms | 144.85 | 35.53 | 32.57 | 201.6 | 2.26 |
| 过期探测首请求 ms |  |  |  |  |  |

