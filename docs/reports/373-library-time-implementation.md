# 373｜影片库创建时间排序：实施前契约阻塞

**状态：未实施，不可发布。** 已 fetch 并核对 `origin/main` 与当前分支 `cruz0407/library-time-design` 的起点均为 `c1026728`，保留 #372 原文。按照任务中发现设计内部矛盾即停止的要求，未切换读写链。

## 多段同片：保留主视频与最小 tie 会选出不同文件

[372 §3](372-library-time-final-design.md#3-最小模型与身份) 同时规定「已有主视频仍在当前最高有效角色时保持它」「组内取已绑定的最小 `tie`」「明确移除主视频才重选」。`tie` 只能是首次绑定时的规范路径，不能改成发现顺序。§5 要求扫描/组织结果落定时批量绑定，查询漏项也补建。两个入口的代表及成员允许不同。

这不需要猜测旧账本或 NAS 行为。`go/internal/tasks/store.go:1840-1867` 从持久库投影组织输出，`go/internal/httpsrv/library.go:665-670` 会合并路径，而 `go/internal/tasks/library_sort.go:30-54` 读取任务代表自己的组织输出。即使两端都改为保留原始角色，仍允许一端看到同片两段、另一端只看到其中一段。

脱敏反例：同一代表的最高角色始终是组织输出 `[a.mp4, b.mp4]`，两段在同一受信目录，强身份唯一，无硬链接、映射冲突、换片或 pending。首次仅 b 可验证，按 §3 选 b。随后 a 恢复可读，单独代表 a 的查询补建其行；b 从未消失或被移除。冷启动后，两段均有已提交的绑定。保留主视频要求选 b，取最小 tie 要求选 a。反向历史（先仅 a 可验证，后补建 b）则两条规则都选 a。两个历史的 v2 契约字段及当前候选完全相同。

已在内存 SQLite 复现，下面用相同目录下的相对名简写规范路径，时间只取相对大小：

```sql
CREATE TABLE media_time_v2(path TEXT PRIMARY KEY, identity TEXT NOT NULL,
  time_ns INTEGER, source TEXT NOT NULL, tie TEXT NOT NULL,
  pending_identity TEXT, pending_op TEXT, legacy_evidence TEXT);
INSERT INTO media_time_v2 VALUES ('b.mp4','strong-b',300,'birth','b.mp4',NULL,NULL,NULL);
INSERT INTO media_time_v2 VALUES ('a.mp4','strong-a',100,'birth','a.mp4',NULL,NULL,NULL);
SELECT path,time_ns FROM media_time_v2 ORDER BY tie LIMIT 1;
```

实测两种插入顺序均返回 `a.mp4,100`，按 path 比较全部契约列相等。加入时间 200 的对照片，第一种历史按降序从「本片、对照」变成「对照、本片」。这是选片变化，纳秒比较、缓存失效或增加代表 ID 末级排序都无法修复。仅让当前查询跳过 a 的绑定也不能阻止另一入口独立绑定 a。

**需要裁决：** 当原主视频仍在最高角色，但另一段后来独立绑定且 tie 更小时，保留原主视频，还是改选最小 tie？前者需要定义可跨冷启动、重刮及任务别名变化的主片归属依据；后者需明确允许未移除主视频时重选。没有擅自加入额外持久状态或放宽语义。

## 验证边界

只核对了基线、源码路径及上述内存反例，不是生产样本结论。未实现 v2、迁移、修复交接、双入口切换或测试矩阵；未跑 Go、Linux、前端、NAS 或生产副本迁移预演。未 push、部署、操作生产数据库、原片、运行中容器或任务。
