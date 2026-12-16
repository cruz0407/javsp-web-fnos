# fnOS bridge consistency table (found/updated/skipped/failed/unchanged)

| 场景 | mode/scope | found | updated | skipped | failed | unchanged | 备注 |
|---|---|---:|---:|---:|---:|---:|---|
| 首次增量无基线（2 片） | manual(自动全库) | 2 | 2 | 0 | 0 | 0 |  |
| 无变更增量 | manual/incremental | 0 | 0 | 0 | 0 | 2 |  |
| 单片 NFO 变更 | manual/incremental | 1 | 1 | 0 | 0 | 1 |  |
| 飞牛条目缺失（跳过） | manual/incremental | 1 | 0 | 1 | 0 | 2 |  |
| 全库含歧义目录（3 个 NFO） | full | 3 | 2 | 1 | 0 | 0 |  |
| 全库含损坏 NFO | full | 3 | 2 | 0 | 1 | 0 |  |
| NFO 消失（失败并移出队列） | manual/incremental | 0 | 0 | 0 | 1 | 1 |  |
| 封面写入失败（保留待重试） | manual/incremental | 1 | 0 | 0 | 1 | 1 |  |
| 试运行全库 | full(dry-run) | 2 | 2 | 0 | 0 | 0 |  |
| 挂载全断开（错误+保留） | full | 0 | 0 | 0 | 2 | 0 | error 含「媒体目录不可达」 |
| 部分挂载断开（告警+失败+保留） | manual/incremental | 0 | 0 | 0 | 1 | 1 |  |
| overview 只补简介 | manual/incremental | 1 | 1 | 0 | 0 | 2 |  |
| 刮削批次仅本批 | scrape-batch/batch | 1 | 1 | 0 | 0 | 0 |  |
