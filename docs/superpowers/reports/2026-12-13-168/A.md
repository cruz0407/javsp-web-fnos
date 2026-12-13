# 168-A：首页快照开关独立测试与接线计划

基线：`cc4b3a6d`（origin/main）。分支：`feat/168-snapshot-toggle`。
本轮只新增测试和报告，未修改 `Explore.tsx`、`main.tsx`、任何 CSS，也未改 `javsp_web`。
`#167 B` 的月份选择尚未交付；本报告给出可 rebase 的精确接线 diff，等协调者提供 tip 后再应用。

## 1. 只读核对（cc4b3a6d）

| 点 | 位置 | 现状 |
|---|---|---|
| `firstPagePath` | `frontend/src/pages/Explore.tsx:100` | 每次榜单固定请求 `first-page?source=&period=`，返回 `{snapshot, complete}`。 |
| `snapshot → completePath=null` | `Explore.tsx:105-106` | 有 snapshot 或 first-page 正在加载时，完整榜单查询被禁用；切到「上次完整榜单」只能看 `firstPage.data.complete`，不会发实时请求。 |
| 视图状态 | `Explore.tsx:108`、`136-138` | `view` 只是组件内 state；snapshot 的 `imported_at/source/period` 一变化就强制回到 `first_page`，会抢回用户选择。 |
| 刷新 | `Explore.tsx:119-125` | `更新榜单` 成功后写 `path` 缓存、失效 first-page、`setView('complete')`；只对当前挂载有效，不持久。 |
| 导入轮询 | `Explore.tsx:140-151` | `used` 时同时失效 first-page 与完整榜单；新 snapshot 到达后仍会被 136-138 的 effect 拉回首页快照。 |
| 验证恢复 | `Explore.tsx:176-181` | `reloadAfterVerification()` 同时失效两条查询；验证结果属于当前 `source+period` 组件，其他周期不受影响。 |
| 首页快照写缓存 | `javsp_web/discovery.py:801-809` | `first_page()` 只读 `source:period:first_page`，不碰完整榜单。 |
| 浏览器首页导入 | `discovery.py:824-853` | `scope=first_page` 只写 `:first_page`；`scope=full` 才写完整榜单并删除首页快照。 |
| 验证恢复写缓存 | `discovery.py:760-784`、`771` | 多页来源（含 JavLibrary 四个榜单）只写首页快照，`import_origin='verification'`，完整榜单保持原字节内容。 |
| 部分/完整标记 | `discovery.py:869-881` | `is_complete=false`、`import_scope=first_page`、`total_items=25`；完整榜单单独返回。 |
| first-page API | `javsp_web/discovery_api.py:663-676` | 一次返回 `{snapshot, complete}`，两者互不合并。 |
| 权限 | `test_ranking_import.py` | 未登录 401、viewer 403、editor/admin 可导入；本轮不改变。 |
| 其他来源 | `RankingCache.get()` / 现有测试 | javdb、fc2、more_hot 走各自完整缓存；首页快照键只按 source+period 隔离。 |

结论：后端快照/完整榜单隔离、`import_origin=verification`、部分首页不覆盖完整榜单都已存在；缺口在 `Explore.tsx` 的「开关是否持久、关闭后是否立即拉实时完整榜、旧响应是否会把视图拉回」。

## 2. 新增测试

### 2.1 前端纯逻辑测试（先红）

`frontend/tests/ranking-snapshot-toggle.test.ts`

覆盖：
- JavLibrary 高评价/最想要 × 月榜/总榜四个 `source:period` 的开关互不影响。
- 有旧快照默认显示旧快照；无快照显示完整榜单。
- 开关快速连续切换，最后一次选择生效。
- `localStorage` 持久记忆；重新挂载仍读最后一次选择。
- 记忆损坏/非布尔值不改变默认。
- 关闭快照后立即允许完整榜单请求，即使旧快照还在、first-page 还在加载。
- 关闭后晚到的 first-page 响应只提供数据，不改变当前视图。
- 验证结果只属于自身的 `source+period`，不会跨周期显示。
- 清除一个榜单的开关不影响其他榜单。

红测命令与结果（模块尚未实现）：

```text
cd frontend
node --experimental-strip-types --disable-warning=ExperimentalWarning \
  --test tests/ranking-snapshot-toggle.test.ts
```

```text
Error [ERR_MODULE_NOT_FOUND]: Cannot find module
  .../frontend/src/features/discovery/snapshot-toggle.ts
✖ tests\ranking-snapshot-toggle.test.ts
ℹ tests 1
ℹ pass 0
ℹ fail 1
```

这是预期的先红：测试固定了模块契约，实现模块后再转绿。

### 2.2 后端回归锁（当前绿）

`tests/test_ranking_snapshot_toggle.py`

覆盖：
- 四个 JavLibrary 榜单同时存在完整榜单 + 首页快照，8 个键互不覆盖。
- 首页快照导入不重写完整榜单历史；第二次首页导入只替换快照。
- `import_verified()` 对四个榜单只写 `import_origin=verification` 的首页快照，完整榜单不变。
- javdb 完整缓存不受 JavLibrary 快照影响；非法周期仍被拒绝。

```text
python -m pytest tests/test_ranking_snapshot_toggle.py -q --disable-warnings
4 passed in 0.51s
```

回归（现有导入、验证、订阅）：

```text
python -m pytest tests/test_ranking_snapshot_toggle.py tests/test_ranking_import.py \
  tests/test_discovery_verification.py tests/test_discovery_subscriptions.py -q --disable-warnings
43 passed, 20 subtests passed in 9.13s
```

## 3. 实现计划

### 3.1 新增模块（非共享文件，可先独立完成）

`frontend/src/features/discovery/snapshot-toggle.ts`：

```ts
export type SnapshotView = 'first_page' | 'complete';
export type SnapshotStorage = Pick<Storage, 'getItem' | 'setItem' | 'removeItem'>;
export type SnapshotChoice = { view: SnapshotView; fetchComplete: boolean };

export const SNAPSHOT_STORAGE_KEY = 'javsp-web.ranking-snapshot';

export function snapshotKey(source: string, period: string) {
  return `${source}:${period}`;
}

function webStorage(): SnapshotStorage | null {
  if (typeof localStorage === 'undefined') return null;
  try { return localStorage; } catch { return null; }
}

function readAll(storage: SnapshotStorage | null) {
  if (!storage) return {};
  try {
    const raw: unknown = JSON.parse(storage.getItem(SNAPSHOT_STORAGE_KEY) || '{}');
    return typeof raw === 'object' && raw !== null && !Array.isArray(raw)
      ? raw as Record<string, unknown> : {};
  } catch { return {}; }
}

export function readSnapshotPreference(
  source: string, period: string, storage: SnapshotStorage | null = webStorage(),
): boolean | null {
  const value = readAll(storage)[snapshotKey(source, period)];
  return typeof value === 'boolean' ? value : null;
}

export function writeSnapshotPreference(
  source: string, period: string, prefer: boolean,
  storage: SnapshotStorage | null = webStorage(),
) {
  if (!storage) return;
  const all = readAll(storage);
  all[snapshotKey(source, period)] = prefer;
  try { storage.setItem(SNAPSHOT_STORAGE_KEY, JSON.stringify(all)); } catch { /* private mode */ }
}

export function clearSnapshotPreference(
  source: string, period: string, storage: SnapshotStorage | null = webStorage(),
) {
  if (!storage) return;
  const all = readAll(storage);
  delete all[snapshotKey(source, period)];
  try {
    if (Object.keys(all).length) storage.setItem(SNAPSHOT_STORAGE_KEY, JSON.stringify(all));
    else storage.removeItem(SNAPSHOT_STORAGE_KEY);
  } catch { /* private mode */ }
}

/** No stored choice means the existing behaviour: prefer the first-page snapshot. */
export function effectiveSnapshotPreference(stored: boolean | null): boolean {
  return stored ?? true;
}

export function snapshotView(preferSnapshot: boolean, hasSnapshot: boolean): SnapshotView {
  return preferSnapshot && hasSnapshot ? 'first_page' : 'complete';
}

export function snapshotChoice(input: {
  preferSnapshot: boolean; hasSnapshot: boolean; firstPageLoading: boolean;
}): SnapshotChoice {
  const view = snapshotView(input.preferSnapshot, input.hasSnapshot);
  return {
    view,
    // 关闭快照时立即请求实时完整榜；开启且无快照时等 first-page 探测结束再请求。
    fetchComplete: view === 'complete' && (!input.firstPageLoading || !input.preferSnapshot),
  };
}

export function sameBoard(
  aSource: string, aPeriod: string, bSource: string, bPeriod: string,
): boolean {
  return aSource === bSource && aPeriod === bPeriod;
}
```

### 3.2 接线顺序

1. 等 `#167 B` tip；在 `feat/168-snapshot-toggle` 上 rebase。
2. 新增上面的模块。
3. 按第 4 节 diff 修改 `Explore.tsx`；只替换视图选择与完整榜 gating，保留 `#167 B` 的月份选择控件与 URL 参数逻辑。
4. 跑 `frontend` 的红测转绿，再跑第 2.2 节后端回归和前端现有 `npm test`（需先装 `frontend/node_modules`）。
5. 真浏览器再补一次手工/Playwright 验证；本轮未做。

关键语义：
- 开关按 `source:period` 持久化，默认 `true`（有旧快照就继续显示旧快照）。
- 关闭后 `choice.fetchComplete=true`，完整榜单查询不再被 snapshot 阻塞；同时 `useEffect` 在从开→关的瞬间 `refetch()`，避免 15s staleTime 返回旧缓存。
- 视图由 `preference + snapshot + firstPage.isLoading` 推导，不再有独立 `view` state；晚到的 first-page 响应不会把 `complete` 拉回 `first_page`。
- 刷新/验证/导入仍失效现有两条 query；验证结果只在同一 `source+period` 出现，其他周期不受影响。
- 不新增删除逻辑；首页快照仍只由完整导入/完整刷新在服务端删除，符合现有协议。

## 4. 精确 Explore diff（相对 cc4b3a6d）

行号会因 `#167 B` 的月份选择改动而变化，按 `@@` 上下文和函数名应用。

```diff
diff --git a/frontend/src/pages/Explore.tsx b/frontend/src/pages/Explore.tsx
--- a/frontend/src/pages/Explore.tsx
+++ b/frontend/src/pages/Explore.tsx
@@ -1,6 +1,6 @@
 import { useMutation, useQueryClient } from '@tanstack/react-query';
 import { Download, Globe, RefreshCw } from 'lucide-react';
-import { useEffect, useState } from 'react';
+import { useEffect, useRef, useState } from 'react';
 import { useSearchParams } from 'react-router-dom';
 import { errorMessage, httpLink, post, request } from '../api';
 import { useApi } from '../query';
@@ -8,6 +8,7 @@ import type { CatalogFilm, Period, Ranking, RankingImportRequest, RankingImportS
 import { Button, CatalogCard, Failure, State } from '../ui';
 import VerificationNotice from '../features/discovery/VerificationNotice';
 import { rankingRecovered, settleRankingVerification, verificationBlocked, verificationInline } from '../features/discovery/recovery';
+import { effectiveSnapshotPreference, readSnapshotPreference, snapshotChoice, writeSnapshotPreference } from '../features/discovery/snapshot-toggle';
 import './Explore.css';
 
 const periods: Record<string, string> = { daily: '日榜', weekly: '周榜', monthly: '月榜', all: '总榜', '': '单期' };
@@ -102,10 +103,22 @@ function Rankings({ source, period, sourceName }: { source: RankSource; period:
   const firstPage = useApi<RankingSnapshots>(firstPagePath);
   const snapshot = firstPage.data?.snapshot ?? null;
   const cachedComplete = firstPage.data?.complete ?? null;
-  const completePath = snapshot || firstPage.isLoading ? null : path;
-  const query = useApi<Ranking>(completePath);
+  const [preference, setPreference] = useState<boolean | null>(() => readSnapshotPreference(source, period));
+  const snapshotPreferred = effectiveSnapshotPreference(preference);
+  const choice = snapshotChoice({
+    preferSnapshot: snapshotPreferred, hasSnapshot: Boolean(snapshot), firstPageLoading: firstPage.isLoading,
+  });
+  const query = useApi<Ranking>(choice.fetchComplete ? path : null);
   const cache = useQueryClient();
-  const [view, setView] = useState<'first_page' | 'complete'>('first_page');
+  const wantedComplete = useRef(snapshotPreferred);
+  useEffect(() => {
+    if (!snapshotPreferred && wantedComplete.current) void query.refetch();
+    wantedComplete.current = snapshotPreferred;
+  }, [query.refetch, snapshotPreferred]);
+  function chooseSnapshot(next: boolean) {
+    writeSnapshotPreference(source, period, next);
+    setPreference(next);
+  }
   async function reloadAfterVerification() {
     await Promise.all([
       cache.cancelQueries({ queryKey: [path] }),
@@ -121,7 +134,7 @@ function Rankings({ source, period, sourceName }: { source: RankSource; period:
     onSuccess: value => {
       cache.setQueryData([path], value);
       void cache.invalidateQueries({ queryKey: [firstPagePath] });
-      setView('complete');
+      setPreference(false);
     },
   });
   const [requestId, setRequestId] = useState('');
@@ -133,10 +146,6 @@ function Rankings({ source, period, sourceName }: { source: RankSource; period:
     value => value?.state === 'pending' ? 3000 : false,
   );
 
-  useEffect(() => {
-    setView(snapshot ? 'first_page' : 'complete');
-  }, [Boolean(snapshot), snapshot?.imported_at, snapshot?.source, snapshot?.period]);
-
   useEffect(() => {
     if (!requestId || !importStatus.data) return;
     if (importStatus.data.state === 'used') {
@@ -171,7 +180,7 @@ function Rankings({ source, period, sourceName }: { source: RankSource; period:
     }
   }
 
-  const active = snapshot && view === 'first_page' ? snapshot : query.data ?? (query.isError ? null : cachedComplete);
+  const active = choice.view === 'first_page' ? snapshot : query.data ?? (query.isError ? null : cachedComplete);
   const recovered = rankingRecovered(active);
   useEffect(() => {
     if (!recovered) return;
@@ -181,7 +190,7 @@ function Rankings({ source, period, sourceName }: { source: RankSource; period:
   }, [active, recovered]);
   const loading = firstPage.isLoading || (!active && query.isLoading);
   const failure = firstPage.isError ? firstPage.error : (!active && query.isError ? query.error : null);
-  const completeSnapshot = snapshot ? cachedComplete : null;
+  const completeBoard = query.data ?? cachedComplete;
   const update = <Button onClick={() => refresh.mutate()} disabled={refresh.isPending}><RefreshCw size={16} aria-hidden />{refresh.isPending ? '更新中…' : '更新榜单'}</Button>;
   return <>
     <div className="actions rank-actions">{update}
@@ -195,16 +204,16 @@ function Rankings({ source, period, sourceName }: { source: RankSource; period:
     {refresh.isError && <p className="error-text" role="alert">{errorMessage(refresh.error)}</p>}
     {notice && <div className="notice info" role="status"><span>{notice}</span></div>}
     {snapshot && <div className="segments" role="group" aria-label="榜单快照">
-      <Button aria-pressed={view === 'first_page'} onClick={() => setView('first_page')}>
+      <Button aria-pressed={choice.view === 'first_page'} onClick={() => chooseSnapshot(true)}>
         首页快照 · {snapshot.imported_count ?? snapshot.items.length} 条
       </Button>
-      <Button aria-pressed={view === 'complete'} disabled={!completeSnapshot} onClick={() => setView('complete')}>
-        上次完整榜单{completeSnapshot
-          ? ` · ${completeSnapshot.total_items ?? completeSnapshot.items.length} 条 · ${dateTime(completeSnapshot.imported_at ?? completeSnapshot.fetched_at)}`
-          : ' · 无缓存'}
+      <Button aria-pressed={choice.view === 'complete'} onClick={() => chooseSnapshot(false)}>
+        上次完整榜单{completeBoard
+          ? ` · ${completeBoard.total_items ?? completeBoard.items.length} 条 · ${dateTime(completeBoard.imported_at ?? completeBoard.fetched_at)}`
+          : ' · 实时读取'}
       </Button>
     </div>}
-    {snapshot && view === 'first_page' && <p className="rank-info">当前显示浏览器首页快照；上次完整榜单独立保存，可切换查看，不会混合排名。</p>}
+    {snapshot && choice.view === 'first_page' && <p className="rank-info">当前显示浏览器首页快照；上次完整榜单独立保存，可切换查看，不会混合排名。</p>}
     {!active ? (loading
       ? <State title="正在读取榜单" mode="loading" />
       : failure
@@ -214,7 +223,7 @@ function Rankings({ source, period, sourceName }: { source: RankSource; period:
         : <State title="暂无榜单" />)
       : <><RankInfo ranking={active} refresh={() => refresh.mutate()} refreshing={refresh.isPending}
         onVerified={reloadAfterVerification} />
-        <Section name={`${sourceName} · ${label}${view === 'first_page' && snapshot ? ' · 首页快照' : ''}`} items={active.items} />
+        <Section name={`${sourceName} · ${label}${choice.view === 'first_page' && snapshot ? ' · 首页快照' : ''}`} items={active.items} />
       </>}
   </>;
 }
```

## 5. 未完成 / 未验证

- 本轮未实现 `snapshot-toggle.ts`，前端测试保持红（预期 TDD 状态）。
- 未应用第 4 节 diff；未改 `Explore.tsx`，等待 `#167 B` tip 后 rebase。
- 未跑 `npm run typecheck` / `npm test` / `npm run build`（`frontend/node_modules` 不存在，且红测本应失败）。
- 未做真实浏览器 / Playwright 验证；开关持久化、快速切换、验证后同周期显示目前只有纯函数测试。
- 「不删历史」按现有协议锁定为：首页快照导入不重写完整榜单；完整导入/完整刷新仍按原设计删除首页快照。若产品要求完整刷新也保留旧首页快照，需另开变更。
- 未推送 main/latest，未部署。