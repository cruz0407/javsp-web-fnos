# 演员按姓名订阅失败修复（2026-12-05）

## 结论

根因在 JavDB 演员搜索结果解析：JavDB 把 `actor-box` 类放在结果卡片的外层 `div`，链接在内部；现有代码只匹配带 `actor-box` 类的 `<a>`，所以任何真实演员的搜索结果都被判定为 0 条。随后 `WebCatalog.actors()` 抛出 `SourceError('JavDB 演员搜索页面缺少可识别的结果')`，接口返回 502，前端表现为“姓名不存在/未找到演员”。

修复后使用真实的 JavDB 页面结构，按外层 `.actor-box` 查找内部 `/actors/<id>` 链接，并区分“确实无候选”和“来源页面异常”。

## 生产版本差异

- 开发基线：`origin/main` = `9e85b62`。
- 生产当前：`46b43c2`（`9e85b62` 的祖先）。
- `javsp_web/discovery.py`、`javsp_web/discovery_api.py`、`javsp_web/subscriptions.py` 在 `46b43c2..9e85b62` 之间没有差异；仅 `frontend/src/pages/Subscriptions.tsx` 有 7 行新增、5 行删除的页头/布局差异。因此本修复对生产 `46b43c2` 同样适用。

## 复现与证据

从 JavDB 公开演员搜索页取得的真实结构（脱敏后）：

```html
<div id="actors" class="actors">
  <div class="box actor-box">
    <a href="/actors/Av2e" title="三上悠亜, 三上悠亞, 鬼头桃菜">
      <figure class="image"><img class="avatar" src="..."></figure>
      <strong>三上悠亜</strong>
    </a>
  </div>
</div>
```

旧代码选择器：

```python
//a[contains(@class, "actor-box")][starts-with(@href, "/actors/")]
```

该页面中 `<a>` 没有 `actor-box` 类，选择结果为 0；页面同时没有 `empty-message`，所以旧代码抛出“缺少可识别的结果”，接口返回 502。用同一份真实页面直接调用旧 `WebCatalog.actors('三上悠亞')` 可稳定复现该错误。

无候选时 JavDB 的真实结构是：

```html
<div id="actors" class="actors"><div class="empty-message">暫無內容</div></div>
```

旧代码虽然能识别 `empty-message`，但无法走到该分支，因为真实结果页没有 `empty-message` 且链接匹配失败。现在该页面返回 `[]`，前端显示“未找到演员”，不再误报来源故障。

## 修复内容

- 新增 `parse_javdb_actors()`：以 `#actors` 为页面有效性依据，兼容 `actor-box` 在外层 `div` 或直接位于 `<a>` 两种结构；优先取 `<strong>` 文本，回退到链接文本；按演员 ID 去重。
- `WebCatalog.actors()`：查询名做 NFKC 全半角归一和首尾空白清理；别名映射同样归一后比较；演员搜索使用 `locale=zh` 与详情页名称保持一致。
- `WebCatalog.actor()`：JavDB 详情页 `actor-section-name` 可能是“主名, 别名”逗号列表，保存时只取第一个非空名称，避免订阅名和 SakuraMedia 演员身份带整串别名。
- `Subscriptions._actor_plugins()`：兼容已存在的逗号名单（旧记录不迁移、不删除），插件仍收到单一稳定姓名，并可继续从本地别名表生成 `alias_names`。
- 未改动鉴权、订阅去重规则（仍按 `kind + value` 去重）和外部来源语义；已有 `subscriptions.json` 原样保留。

## 验证

在修复后的最后版本上执行：

- `python -m pytest -q tests/test_discovery_subscriptions.py tests/test_sakura_plugins.py`：20 passed，4 skipped。
- 更早同一工作树执行包含 `tests/test_flaresolverr.py` 的组合：35 passed，4 skipped，4 subtests passed。
- 真实 JavDB 演员搜索页（脱敏 HTML）：
  - 旧代码：`SourceError: JavDB 演员搜索页面缺少可识别的结果`。
  - 新代码：`[{'id': 'Av2e', 'name': '三上悠亜', 'url': 'https://javdb.com/actors/Av2e'}]`。
  - 无候选页：`[]`。
  - 详情页 `三上悠亜, 三上悠亞`：保存名为 `三上悠亜`，影片列表解析 40 条。
- 前端 `npm run typecheck`：通过。
- 前端 `npm test`：39 passed。
- 前端 `npm run build`：通过（构建产物未纳入追踪）。
- 测试覆盖：别名/本名搜索、全角字母与首尾空白、同一别名多候选、无候选、来源页面异常 502、演员详情逗号别名、保存后刷新、重复订阅 409、暂停/删除、未登录 401。

## 未验证项与限制

- 本机没有 `docker` 命令，未构建同 SHA 镜像，也未做容器内复测。
- 本机直连 `https://javdb.com/search` 会被重定向到登录页（302 → `/login`），因此未做直连实时端到端；解析证据来自 JavDB 真实公开页面 HTML（经只读阅读器获取并脱敏）。该路径在无法匿名访问 JavDB 的网络中仍会按既有逻辑返回“要求登录”的 502，而不是误报“无此姓名”。
- 未在真实浏览器中操作订阅表单（仅做前端 typecheck、单元测试与构建）；未验证移动端视觉。
- 未部署、未写生产数据、未改密钥。
