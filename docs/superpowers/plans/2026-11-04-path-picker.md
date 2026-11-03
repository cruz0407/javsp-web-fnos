# 容器路径选择器修复与交互改进

用户已要求修复飞牛路径不显示，并借鉴 GitHub 高星成熟项目；取舍继续按推荐推进。

根因：renderPathBrowserRows 拼接未定义 scrapedBadge，非空目录返回后抛 ReferenceError，被统一错误处理误显示成目录读取失败。

2026-11-04 GitHub API 核实：File Browser 35,875 stars（仓库现已归档，参考其成熟交互）；Nextcloud Server 37,403 stars（未归档）。读取原始源码：

- https://github.com/filebrowser/filebrowser/blob/master/frontend/src/components/Breadcrumbs.vue
- https://github.com/filebrowser/filebrowser/blob/master/frontend/src/components/files/ListingItem.vue
- https://github.com/nextcloud/server/blob/master/apps/files/src/components/BreadCrumbs.vue

采用可定位路径、逐级面包屑、明确选中态和文件信息列表等交互。自行实现在现有原生前端中，不引入或复制第三方组件。

## 推荐设计

保留现有弹窗入口及 API。顶部为路径输入与面包屑；左侧为媒体目录、根目录和最近访问；主区为搜索、未刮削过滤及名称/状态/大小列表。单击选择，双击或操作按钮进入目录，底部显示真正提交的路径并按目录/文件改变确认文案。手机隐藏低频列，保持状态和操作按钮。

继续使用控制台主题 tokens、青蓝强调、系统中文字体与等宽路径。固定选择摘要与地址栏是该组件的主要视觉特征，避免装饰。

## 执行与验收

- [x] 用生产渲染函数复现 scrapedBadge 异常；新增状态、转义、选择、加载失败和请求乱序测试。
- [x] 修复 badge，增加加载/有效路径状态及请求序号；避免旧请求覆盖当前位置或错误时提交旧路径。
- [x] 更新选择器标记和 CSS；地址栏回车跳转，底部选择摘要，导航和最近访问。
- [x] 用真实浏览器走根目录→媒体目录→子目录→视频选择、面包屑返回、目录确认、搜索和未刮削筛选；覆盖明暗及手机。
- [x] 同步静态演示资源，刷新用户当前预览，更新源码包/补丁和验证说明。

## 自查

保留容器路径概念，不假装可访问未挂载的 NAS 目录；没有连接生产 NAS。目录 scraped 只表示本层存在 NFO，不能解释为整棵目录全部已完成；仅对视频展示明确的已刮削/未刮削标签。错误状态不给出可提交的假路径。所有用户文件名和路径转义。
