const JAVDB = /^https:\/\/(www\.)?javdb\.com\//;
const JAVLIBRARY = /^https:\/\/(?:[^/]+\.)?(?:f101w\.com|javlibrary\.com)\//;
const IMPORT_KEY = 'javspRankingImport';
const BRIDGE_ID = 'javsp-ranking-bridge';
const BOARDS = {'vl_bestrated.php': 'javlibrary_top', 'vl_mostwanted.php': 'javlibrary_wanted'};
const MODES = {1: 'monthly', 2: 'all'};
const SOURCE_PAGES = {
  javlibrary_top: {
    monthly: 'https://www.f101w.com/cn/vl_bestrated.php?&mode=1&page=1',
    all: 'https://www.f101w.com/cn/vl_bestrated.php?&mode=2&page=1',
  },
  javlibrary_wanted: {
    monthly: 'https://www.f101w.com/cn/vl_mostwanted.php?&mode=1&page=1',
    all: 'https://www.f101w.com/cn/vl_mostwanted.php?&mode=2&page=1',
  },
};

function permission(url) {
  return `${url.protocol}//${url.hostname}/*`;
}

async function nasAddress() {
  const {nas} = await chrome.storage.local.get('nas');
  if (!nas || !await chrome.permissions.contains({origins: [permission(new URL(nas))]})) return '';
  return nas;
}

function sameOrigin(left, right) {
  try {
    return new URL(left).origin === new URL(right).origin;
  } catch {
    return false;
  }
}

function identify(url) {
  try {
    const parsed = new URL(url);
    const host = parsed.hostname.toLowerCase();
    if (!['f101w.com', 'javlibrary.com'].some(domain => host === domain || host.endsWith('.' + domain))) return null;
    const source = BOARDS[parsed.pathname.replace(/\/+$/, '').split('/').pop()];
    if (!source) return null;
    const params = new URLSearchParams(parsed.search);
    const period = MODES[params.get('mode') || ''];
    if (!period) return null;
    const page = params.get('page');
    if (page && page !== '1') return null;
    return {source, period, page_url: parsed.origin + parsed.pathname + parsed.search};
  } catch {
    return null;
  }
}

async function detail(response, fallback) {
  try {
    const data = await response.json();
    return typeof data?.detail === 'string' && data.detail ? data.detail : fallback;
  } catch {
    return fallback;
  }
}

async function readImport() {
  const data = await chrome.storage.session.get(IMPORT_KEY);
  const record = data[IMPORT_KEY];
  if (!record) return {record: null, expired: false};
  if (!Number.isFinite(record.expiresAt) || record.expiresAt <= Date.now()) {
    await chrome.storage.session.remove(IMPORT_KEY);
    return {record, expired: true};
  }
  return {record, expired: false};
}

async function clearImport() {
  await chrome.storage.session.remove(IMPORT_KEY);
}

async function cancelServerImport(record) {
  if (!record?.nas || !record.token) return;
  try {
    await fetch(`${record.nas}/api/discovery/rankings/import-cancel`, {
      method: 'POST', credentials: 'include', redirect: 'error', cache: 'no-store',
      headers: {'Content-Type': 'application/json'}, body: JSON.stringify({token: record.token}),
      signal: AbortSignal.timeout(5000),
    });
  } catch { /* The server token still expires on its own. */ }
}

async function bridgeMatch() {
  const {nas} = await chrome.storage.local.get('nas');
  if (!nas) return '';
  const url = new URL(nas);
  return `${url.protocol}//${url.hostname}/*`;
}

async function syncBridge() {
  try {
    const registered = await chrome.scripting.getRegisteredContentScripts({ids: [BRIDGE_ID]});
    if (registered.length) await chrome.scripting.unregisterContentScripts({ids: [BRIDGE_ID]});
  } catch { /* No previous registration. */ }
  const match = await bridgeMatch();
  if (!match) return;
  try {
    await chrome.scripting.registerContentScripts([{
      id: BRIDGE_ID, matches: [match], js: ['bridge.js'], runAt: 'document_start',
      persistAcrossSessions: true,
    }]);
    const tabs = await chrome.tabs.query({url: match});
    for (const tab of tabs) {
      if (tab.id) chrome.scripting.executeScript({target: {tabId: tab.id}, files: ['bridge.js']}).catch(() => {});
    }
  } catch (error) {
    console.warn('JavSP bridge registration failed', error);
  }
}

async function registerRankingImport(message, sender) {
  const nas = await nasAddress();
  if (!nas) return {error: '请在扩展选项中配置 NAS 地址并授权'};
  if (!sender.tab || !sameOrigin(sender.url || '', nas)) {
    return {error: '只允许在已配置的 JavSP 页面发起浏览器刷新'};
  }
  const request = message.request || {};
  const token = typeof request.token === 'string' ? request.token : '';
  const source = request.source;
  const period = request.period;
  if (!/^[A-Za-z0-9_-]{20,200}$/.test(token) || !SOURCE_PAGES[source]?.[period]) {
    return {error: '导入请求数据不完整，请回到 JavSP 重新发起'};
  }
  const expires = Date.parse(request.expires_at);
  if (!Number.isFinite(expires) || expires <= Date.now()) {
    return {error: '导入请求已过期，请回到 JavSP 重新发起'};
  }
  const previous = await readImport();
  if (previous.record) {
    if (!previous.expired) await cancelServerImport(previous.record);
    await clearImport();
  }
  let tab;
  try {
    tab = await chrome.tabs.create({url: 'about:blank', active: true});
  } catch {
    return {error: '无法打开来源站榜单页，请检查浏览器标签页权限'};
  }
  await chrome.storage.session.set({[IMPORT_KEY]: {
    token, source, period, nas, pageUrl: SOURCE_PAGES[source][period],
    expiresAt: Math.min(expires, Date.now() + 10 * 60 * 1000),
    createdAt: Date.now(), tabId: tab.id, bridgeTabId: sender.tab.id,
  }});
  try {
    await chrome.tabs.update(tab.id, {url: SOURCE_PAGES[source][period]});
  } catch {
    await clearImport();
    return {error: '无法打开来源站榜单页，请检查浏览器标签页权限'};
  }
  return {ok: true};
}

async function rankingState(message, sender) {
  const {record, expired} = await readImport();
  if (!record || !sender.tab || sender.tab.id !== record.tabId) return {pending: false};
  if (expired) {
    return {pending: false, expired: true, expected_source: record.source, expected_period: record.period};
  }
  const identity = identify(sender.url || '');
  if (!identity) return {pending: false};
  if (identity.source !== record.source || identity.period !== record.period) {
    return {pending: false, mismatch: true, expected_source: record.source,
      expected_period: record.period, actual_source: identity.source, actual_period: identity.period};
  }
  return {pending: true, source: record.source, period: record.period,
    expires_at: new Date(record.expiresAt).toISOString()};
}

async function uploadRanking(message, sender) {
  const {record, expired} = await readImport();
  if (!record) return {error: '没有待回传的浏览器刷新请求，请回到 JavSP 重新发起'};
  if (!sender.tab || sender.tab.id !== record.tabId) return {error: '回传标签页与导入请求不一致'};
  if (expired) return {error: '导入请求已过期，请回到 JavSP 重新点击「浏览器刷新」'};
  const identity = identify(sender.url || '');
  if (!identity || identity.source !== record.source || identity.period !== record.period) {
    return {error: '当前页面周期与导入请求不一致，旧榜单保持不变'};
  }
  if (!Array.isArray(message.items) || message.items.length < 1 || message.items.length > 200) {
    return {error: '榜单条目数量异常，旧榜单保持不变'};
  }
  let response;
  try {
    response = await fetch(`${record.nas}/api/discovery/rankings/import`, {
      method: 'POST', credentials: 'include', redirect: 'error', cache: 'no-store',
      headers: {'Content-Type': 'application/json'},
      body: JSON.stringify({
        token: record.token, source: record.source, period: record.period,
        page_url: identity.page_url, import_scope: 'first_page', page: 1, items: message.items,
      }),
      signal: AbortSignal.timeout(20000),
    });
  } catch {
    return {error: 'NAS 无法访问、响应异常或请求超时，请检查地址与连接后重试'};
  }
  if ([404, 410].includes(response.status)) {
    await clearImport();
    return {error: '导入请求已过期、已使用或已取消，请回到 JavSP 重新点击「浏览器刷新」'};
  }
  if (response.status === 401) return {error: '请打开配置的 NAS 地址并登录 JavSP 后重试'};
  if (response.status === 403) return {error: '当前 JavSP 账号没有管理员或编辑权限'};
  if (response.status === 422) {
    return {error: await detail(response, '榜单来源、周期、页面或条目校验未通过，请核对后重试')};
  }
  if (!response.ok) return {error: 'NAS 导入失败，请检查连接及 JavSP 版本'};
  const data = await response.json();
  if (data?.ok !== true || !Number.isInteger(data.count) || !data.imported_at) {
    return {error: 'NAS 响应格式异常，请检查 JavSP 版本'};
  }
  await clearImport();
  return {ok: true, count: data.count, imported_at: data.imported_at,
    source: data.source, period: data.period, source_url: data.source_url};
}

async function pagehideRanking(message, sender) {
  const {record, expired} = await readImport();
  if (!record || !sender.tab || sender.tab.id !== record.bridgeTabId) return {ok: true};
  await clearImport();
  if (!expired) await cancelServerImport(record);
  return {ok: true};
}

async function handle(message, sender) {
  if (sender.frameId !== 0) return;
  switch (message?.type) {
    case 'javsp-ranking-register': return registerRankingImport(message, sender);
    case 'javsp-ranking-state': return rankingState(message, sender);
    case 'javsp-ranking-upload': return uploadRanking(message, sender);
    case 'javsp-ranking-pagehide': return pagehideRanking(message, sender);
    default: break;
  }
  if (!JAVDB.test(sender.url || '')) return;
  const detailPage = /^https:\/\/(www\.)?javdb\.com\/v\/[^/?#]+/.test(sender.url);
  const owns = message.type === 'owned';
  if (!owns && !(detailPage && message.type === 'backfill')) return;
  const nas = await nasAddress();
  if (!nas) return {error: '请在扩展选项中配置 NAS 地址并授权'};
  const response = await fetch(nas + (owns ? '/api/extension/owned' : '/api/extension/drafts'), {
    method: 'POST', credentials: 'include', redirect: 'error', cache: 'no-store',
    headers: {'Content-Type': 'application/json'},
    body: JSON.stringify(owns ? {ids: message.ids} : message.metadata),
    signal: AbortSignal.timeout(8000),
  });
  if ([401, 403].includes(response.status)) return {error: '请打开配置的 NAS 地址并登录 JavSP 后重试'};
  if (response.status === 422) return {error: '请核对番号、字段长度及封面格式后重试'};
  if (!response.ok) return {error: 'NAS 查询失败，请检查连接及 JavSP 版本'};
  const data = await response.json();
  if (owns) {
    if (!Array.isArray(data.owned) || data.owned.some(id => !message.ids.includes(id))) {
      return {error: 'NAS 响应格式异常，请检查 JavSP 版本'};
    }
    return {owned: data.owned};
  }
  if (!/^[\w-]{43}$/.test(data.draft ?? '')) return {error: 'NAS 响应格式异常，请检查 JavSP 版本'};
  await chrome.tabs.create({url: `${nas}/#scrape?draft=${data.draft}`});
  return {ok: true};
}

chrome.storage.session.setAccessLevel({accessLevel: 'TRUSTED_CONTEXTS'}).catch(() => {});
chrome.runtime.onInstalled.addListener(syncBridge);
chrome.runtime.onStartup.addListener(syncBridge);
chrome.storage.onChanged.addListener((changes, area) => {
  if (area !== 'local' || !changes.nas) return;
  clearImport().catch(() => {});
  syncBridge();
});
chrome.runtime.onMessage.addListener((message, sender, reply) => {
  handle(message, sender).then(reply, () => reply({error: 'NAS 无法访问、响应异常或请求超时，请检查地址与连接后重试'}));
  return true;
});
syncBridge();
