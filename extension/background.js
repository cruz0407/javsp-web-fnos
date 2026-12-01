function permission(url) {
  return `${url.protocol}//${url.hostname}/*`;
}

async function handle(message, sender) {
  if (sender.frameId !== 0 || !/^https:\/\/(www\.)?javdb\.com\//.test(sender.url || '')) return;
  const detail = /^https:\/\/(www\.)?javdb\.com\/v\/[^/?#]+/.test(sender.url);
  const owned = message.type === 'owned';
  if (!owned && !(detail && message.type === 'backfill')) return;
  const {nas} = await chrome.storage.local.get('nas');
  if (!nas || !await chrome.permissions.contains({origins: [permission(new URL(nas))]})) {
    return {error: '请在扩展选项中配置 NAS 地址并授权'};
  }
  const response = await fetch(nas + (owned ? '/api/extension/owned' : '/api/extension/drafts'), {
    method: 'POST', credentials: 'include', redirect: 'error', cache: 'no-store',
    headers: {'Content-Type': 'application/json'},
    body: JSON.stringify(owned ? {ids: message.ids} : message.metadata),
    signal: AbortSignal.timeout(8000),
  });
  if ([401, 403].includes(response.status)) return {error: '请打开配置的 NAS 地址并登录 JavSP 后重试'};
  if (response.status === 422) return {error: '请核对番号、字段长度及封面格式后重试'};
  if (!response.ok) return {error: 'NAS 查询失败，请检查连接及 JavSP 版本'};
  const data = await response.json();
  if (owned) {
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
