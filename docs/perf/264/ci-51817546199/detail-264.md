# 264 detail fan-out benchmark

- 机器: Linux-7.0.0-1024-azure-x86_64-with-glibc2.43 · CPU 4 逻辑核
- 夹具: 4 部 x 12 静帧 1280x720, diverge=2, slots=6, rounds=3, preview/status 轮询 20 次

| 指标 | current-go | d5-go | 3911-go | py-final |
| --- | ---: | ---: | ---: | ---: |
| cold wall p50 ms | 246.6 | 251.6 | 250.9 | 439.1 |
| cold wall p95 ms | 248.0 | 252.6 | 251.3 | 443.2 |
| cold 总字节/次 | 223055 | 222132 | 222132 | 215473 |
| cold 错误数 | 3 | 3 | 3 | 3 |
| hot wall p50 ms | 6.2 | 6.1 | 6.8 | 252.5 |
| hot wall p95 ms | 7.0 | 6.8 | 8.2 | 252.8 |
| hot 总字节/次 | 223055 | 222132 | 222132 | 215473 |
| hot 错误数 | 3 | 3 | 3 | 3 |
| revalidate wall p50 ms | 4.0 | 4.4 | 4.5 | 142.6 |
| revalidate wall p95 ms | 4.4 | 4.9 | 5.4 | 144.6 |
| revalidate 总字节/次 | 0 | 0 | 0 | 0 |
| revalidate 错误数 | 0 | 0 | 0 | 0 |
| second_open wall p50 ms | — | 110.0 | 113.5 | 279.1 |
| second_open wall p95 ms | — | 113.4 | 115.5 | 281.0 |
| second_open 总字节/次 | — | 213197 | 213197 | 205959 |
| second_open 错误数 | — | 2 | 2 | 2 |

