const JAVDB = /^https:\/\/(www\.)?javdb\.com\//;
const JAVLIBRARY = /^https:\/\/(?:[^/]+\.)?(?:f101w\.com|javlibrary\.com)\//;

function permission(url) {
  return `${url.protocol}//${url.hostname}/*`;
}

async function nasAddress() {
  const {nas} = await chrome.storage.local.get('nas');
  if (!nas || !await chrome.permissions.contains({origins: [permission(new URL(nas))]})) return '';
  return nas;
}

async function detail(response, fallback) {
  try {
    const data = await response.json();
    return typeof data?.detail === 'string' && data.detail ? data.detail : fallback;
  } catch {
    return fallback;
  }
}

async function importRanking(message, sender) {
  if (!JAVLIBRARY.test(sender.url || '')) return {error: '当前标签页不是受支持的 JavLibrary 来源站点'};
  const payload = message.payload;
  if (!payload || typeof payload.token !== 'string' || !payload.token.length
      || typeof payload.source !== 'string' || typeof payload.period !== 'string'
      || typeof payload.page_url !== 'string' || !Array.isArray(payload.items)) {
    return {error: '榜单数据不完整，请刷新页面后重试'};
  }
  try {
    if (new URL(payload.page_url).origin !== new URL(sender.url).origin) {
      return {error: '回传页面与当前标签页不一致'};
    }
  } catch {
    return {error: '回传页面地址无效'};
  }
  const nas = await nasAddress();
  if (!nas) return {error: '请在扩展选项中配置 NAS 地址并授权'};
  let response;
  try {
    response = await fetch(nas + '/api/discovery/rankings/import', {
      method: 'POST', credentials: 'include', redirect: 'error', cache: 'no-store',
      headers: {'Content-Type': 'application/json'},
      body: JSON.stringify(payload),
      signal: AbortSignal.timeout(20000),
    });
  } catch {
    return {error: 'NAS 无法访问、响应异常或请求超时，请检查地址与连接后重试'};
  }
  if (response.status === 401) return {error: '请打开配置的 NAS 地址并登录 JavSP 后重试'};
  if (response.status === 403) return {error: '当前 JavSP 账号没有管理员或编辑权限'};
  if (response.status === 410) return {error: '导入请求已过期或已使用，请回到 JavSP 重新点击「浏览器刷新」'};
  if (response.status === 422) return {error: await detail(response, '榜单来源、周期、页面或条目校验未通过，请核对后重试')};
  if (!response.ok) return {error: 'NAS 导入失败，请检查连接及 JavSP 版本'};
  const data = await response.json();
  if (data?.ok !== true || !Number.isInteger(data.count) || !data.imported_at) {
    return {error: 'NAS 响应格式异常，请检查 JavSP 版本'};
  }
  return {ok: true, count: data.count, imported_at: data.imported_at,
    source: data.source, period: data.period, source_url: data.source_url};
}

async function handle(message, sender) {
  if (sender.frameId !== 0) return;
  if (message.type === 'ranking-import') return importRanking(message, sender);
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

chrome.runtime.onMessage.addListener((message, sender, reply) => {
  handle(message, sender).then(reply, () => reply({error: 'NAS 无法访问、响应异常或请求超时，请检查地址与连接后重试'}));
  return true;
});
