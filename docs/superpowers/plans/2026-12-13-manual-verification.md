# JavSP 发现与刮削人工验证中心

## 项目和目标
cruz0407/javsp-web-fnos，先 fetch 核对 main a394843 和 #160 在途改动。管理员在发现、刮削任务和顶栏看到待验证数、站点、所属操作、状态和剩余时间，点击在站内打开容器 Chromium 手动操作。成功后回原页面继续本次读取，跳过只影响对应来源。保留搜索、页码、筛选及其他任务。桌面手机可操作，刷新后能找回待处理项。

## 调查和接口
先读 browser_manager.py 的 status/browser_active/close_scope、manual_browser_api.py、vnc_proxy.py、tasks.py:2881、server.py 单源测试、vendor/JavSP/javsp/flaresolverr.py、discovery.py:136/366、discovery_api.py 及 React 路由。复现旧版预设有开关但界面无入口和发现直接报错，先锁定现有响应及权限。复用 GET /api/manual-browser 的 sessions(id,scope,host,status,expires_at)、DELETE 和同源 desktop WebSocket。先固定契约、过期单位和脱敏夹具，各路并行。

## 并行分工
A 会话与权限。独占 browser_manager、manual_browser_api、vnc_proxy。复用现有 noVNC，单桌面互斥，排队可见，只有当前 waiting 可接管。核查与 Google 浏览器共享显示器，禁止串屏，切换前断开旧连接。相同授权上下文同站提示合并，不混用不同账号、代理、任务的页面或结果。取消、过期、任务结束、退出登录、降权及切换会话都要收回访问。Origin、管理员、会话归属和有效期校验，内部接口限本机授权任务，禁止外部指定任意网址或暴露令牌、Cookie、完整 URL、VNC 端口。
B React 验证中心。独立 features/manual-verification，顶栏徽标、列表、倒计时、打开、最小化、跳过、过期和失败重试。复用容器 noVNC 资产与同源 ws/wss，不重复打包。手机触控缩放、键盘、返回及隐私模式。关闭面板不等于取消。只管理员查询，后台降频、回焦补拉、单一订阅、无任务不发桌面连接。提供组件供 C/D 使用。
C 发现。独占 discovery.py、discovery_api.py 和发现页面。在明确站点验证时显示入口，普通403、429、登录、断网和未收录分开。独立于刮削预设，管理员显式接管。长等待不占用原 HTTP 请求和全局缓存锁。仅允许原受支持站点的只读请求；验证后用有效同站页面继续原解析，核对来源、页码、结果，禁止挑战页污染缓存。保留上一份可用结果和失败提示，不自动重复提交有副作用操作。
D 刮削。独占任务适配层、TaskInspector 和预设提示。复用现有 opt-in 开关、超时30–300秒和任务绑定。查普通刮削、单源测试、补简介和智能补漏子任务支持范围，明确标示不支持的路径。等待时其他来源继续，超时/跳过不误伤其他任务，不重跑整批、不重复写文件。验证页面消失不等于刮削成功，按实际同片解析及写入判定。未启用时提示设置位置，不私改用户预设。
E 隔离验收与整合。先独立建可控挑战页和浏览器测试。统一接 main.tsx、server.py、全局样式和 CI。与 #160 E/G/F/J 约定文件所有权，#160 G 暂不并改 browser_manager、vnc_proxy，入口变更随后整合，F 默认镜像必须保留远程浏览器，缺组件明确降级。不可引入自动解题、绕过验证或跨站转移验证凭据。

## 验证和交付
必需现有仓库依赖、隔离数据、完整镜像 Chromium/Xvfb/x11vnc/noVNC 和浏览器，外站真实挑战需本人操作为可选。先 python -m pytest -q tests/test_manual_browser.py tests/test_manual_browser_api.py tests/test_discovery_subscriptions.py 并加新回归，npm --prefix frontend run typecheck、npm --prefix frontend test、npm --prefix frontend run build。覆盖并发、重连、取消、超时、禁用、非管理员、跨会话、缓存、重启、重定向及手机。隔离全功能容器实际通过桌面操作测试页并证明发现原页恢复、刮削同片成功、第二来源不被阻塞，不能只 mock。记录截图、请求及资源释放。外站未验单列。无 NAS 生产写入、无凭据交接、不部署。先候选分支同 SHA 容器 CI，和 #160 协调发布，避免自动升级。原群回传 SHA、各路验收、回滚点、已知缺口，提醒 GPTBot 复核。
