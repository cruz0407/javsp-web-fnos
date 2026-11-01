# fnos_bridge（vendored）

来源：https://github.com/xiaotian89/fnos-nfo-bridge （MIT License，见 `LICENSE`）。

作用：读取媒体目录中的 `.nfo`，把标题、原名、简介、时长、发行日期、演员、标签
直接写进飞牛影视（fnOS trim.media）的 SQLite 数据库，并下载演员头像。

相对上游的改动：
- 由 FastAPI 后台线程调度（不再依赖容器的 cron 循环）；
- 配置从 JavSP WEB 的 `data/fnos_bridge.json` 读取，可在「飞牛同步」页面里修改；
- 日志进入内存环形缓冲，页面可查看；
- 使用 `/video`（刮削媒体目录）作为默认媒体目录，数据库/图片目录通过挂载传入。
