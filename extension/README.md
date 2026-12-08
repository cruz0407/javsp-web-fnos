# Chromium 扩展安装与使用

## 安装（Chrome / Edge，解压加载）

1. 将本仓库的 `extension/` 目录保留在本地。Chrome 打开 `chrome://extensions`，Edge 打开 `edge://extensions`，开启「开发者模式」。
2. 选择「加载已解压的扩展」，选中 `extension/` 目录。浏览器会读取 `manifest.json`（Manifest V3）。
3. 点击扩展图标，填写 JavSP 根地址，例如 `https://nas.example:8090`。点击「授权并保存」，仅授权该 NAS 主机。使用「打开 JavSP 登录」，在同一浏览器配置文件中登录 JavSP。
4. 刷新 JavSP 页面后扩展会注入 JavSP 桥接脚本；刷新 JavDB 或 JavLibrary 页面后内容脚本生效。

扩展声明访问 `javdb.com`、`f101w.com`、`javlibrary.com`，另按需请求所配 NAS 的主机权限。扩展只保存 NAS 根地址，由后台请求使用浏览器管理的 JavSP 登录 Cookie。

## JavDB 已拥有 / 回填

列表和详情会显示「已拥有」「未拥有」或「状态未知」。遇到未知时，按提示检查地址、登录、权限或网络，然后刷新页面。

在详情页点击「回填到 JavSP」，在新开的刮削工作区核对番号、标题、演员、标签和封面。选择一个 NAS 上的视频文件和刮削预设，点击「确认回填并刮削」。取消回填可返回普通手动刮削。提交后在任务区查看文件检查、刮削和整理结果。草稿与创建时的登录会话绑定，有效期十分钟，打开预览时消费。切换登录、重启服务或草稿过期后，在 JavDB 重新发起回填。

## JavLibrary 月榜 / 总榜浏览器刷新

JavSP「发现 → 榜单」选择 `JavLibrary · 高评价` 或 `JavLibrary · 最想要`，周期选择月榜或总榜，点击「浏览器刷新」：

1. JavSP 创建一次性、短期的导入请求（默认 5 分钟）。JavSP 页面通过桥接 content script 把 token/source/period 交给扩展 background；token 不写入来源站 URL、Referer 或页面存储。
2. 扩展 background 保存 token（仅受信任扩展上下文可读的 `storage.session`），并打开干净的 `f101w.com` / `javlibrary.com` 榜单第一页。
3. 在来源站完成人机验证。扩展不会绕过验证，也不自动上传；页面右下角出现「JavSP 榜单回传」面板后才可操作。来源站 content script 不读取 token，只提取当前页可见番号、标题、原站链接和封面。
4. 用户点击面板后，content 把条目提交给 background；background 校验发起标签页的源站域名、周期和条目数量，再用 token 直接 POST JavSP。
5. JavSP 校验登录会话、请求令牌未过期/未使用、来源域名、榜单路径、月/总周期、第一页、条目数量/格式/顺序后，把首页写成独立的 `first_page` 快照；上次完整榜单保持原样，不被改写或拼接。
6. 回到 JavSP 榜单页会显示首页快照（标注「第1页（部分）」），并可切换查看上次完整榜单（显示条数与时间）。后续完整刷新或完整导入会写入完整快照并移除首页快照。
7. 验证未完成、回传失败、令牌过期、重复使用、周期不符或权限不足时，JavSP 保留首页快照和上次完整快照，不清空缓存；面板会显示具体失败原因。

月榜与总榜、`高评价` 与 `最想要` 使用独立缓存键，互不覆盖。首页快照与完整快照也独立存储，不混合排名。导入条目沿用现有已入库匹配、封面和影片跳转逻辑。

## 限制

- 真实 JavLibrary 站点的人机验证必须由用户在浏览器中完成；本扩展不自动验证，也不读取验证码。
- 导入请求保存在 JavSP 进程内存与扩展 `storage.session` 中；JavSP 页面刷新/关闭或扩展重启后需要重新点击「浏览器刷新」。
- 扩展只允许在已配置并授权的 JavSP 页面发起浏览器刷新；来源站标签页和页面脚本无法读取导入 token。
- 建议通过 HTTPS 使用扩展。自签名证书需要先在浏览器中建立信任。

JavBoss 上游公开仓库标注 GPL-3.0。本扩展仅参考该项目 README 描述的交互，代码、样式和资源独立实现。[JavBoss 上游](https://github.com/Solr159/JavBoss)
