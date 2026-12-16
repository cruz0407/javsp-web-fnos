(() => {
  const host = location.hostname;
  const javdb = /(^|\.)javdb\.com$/.test(host);
  if (!javdb) return;

  async function request(message) {
    try {
      return await chrome.runtime.sendMessage(message) || {error: '扩展未响应，请刷新后重试'};
    } catch {
      return {error: '扩展未响应，请刷新后重试'};
    }
  }

  const text = node => node?.textContent.trim() || '';
  function identifier(value) {
    const code = value.trim().toUpperCase().replace(/^FC2[-_ ]*(?:PPV[-_ ]*)?(\d+)$/, 'FC2-$1');
    return /^(?:[A-Z0-9]+[-_])+[A-Z0-9]*\d[A-Z0-9]*$/.test(code) && code.length <= 80 ? code : '';
  }
  function status(parent) {
    const node = document.createElement('span');
    node.className = 'javsp-status';
    node.setAttribute('role', 'status');
    parent.append(node);
    return node;
  }
  const detail = /^\/v\/[^/]+/.test(location.pathname);
  let detailPanel;
  function setupDetail() {
    const panel = document.querySelector('.movie-panel-info') || document.querySelector('.video-detail');
    if (!panel) return [];
    const row = pattern => [...panel.querySelectorAll('.panel-block, div')].find(node => pattern.test(text(node.querySelector(':scope > strong'))));
    const code = () => identifier(text(row(/番号|番號|識別碼|识别码|^ID\b/i)?.querySelector('span')) || text(panel.querySelector(':scope > div > span.value')));
    if (detailPanel?.panel !== panel) {
      const wrapper = document.createElement('div');
      wrapper.className = 'javsp-detail';
      const button = document.createElement('button');
      button.type = 'button';
      button.textContent = '回填到 JavSP';
      wrapper.append(button);
      const feedback = status(wrapper);
      const badge = status(wrapper);
      panel.append(wrapper);
      detailPanel = {panel, badge};
      button.addEventListener('click', async () => {
        const dvdid = code();
        if (!dvdid) {
          feedback.textContent = '番号缺失或格式错误。请核对详情页，或在 JavSP 手动填写番号。';
          return;
        }
        const links = matching => [...(row(matching)?.querySelectorAll('span a') || [])].map(text).filter(Boolean);
        const title = text(document.querySelector('.video-detail .current-title'));
        const image = document.querySelector('.video-detail img.video-cover');
        const cover = image?.currentSrc || image?.src || '';
        const metadata = {
          dvdid, title, actress: [...new Set(links(/演員|演员|Actor/i))], genre: [...new Set(links(/類別|类别|Tags/i))],
          cover: /^https:\/\/c0[12]\.javdb\.com\/[A-Za-z0-9/_.-]+$/.test(cover) ? cover : '',
        };
        button.disabled = true;
        feedback.textContent = '正在打开 JavSP…';
        try {
          const result = await request({type: 'backfill', metadata});
          feedback.textContent = result.error || (title ? '已打开 JavSP 预览' : '已打开预览，请在 JavSP 补全标题');
        } finally { button.disabled = false; }
      });
    }
    return [[detailPanel.badge, code()]];
  }
  const cards = new WeakMap();
  function listEntries() {
    return [...document.querySelectorAll('.movie-list .item .video-title')].map(title => {
      if (!cards.has(title)) cards.set(title, status(title));
      return [cards.get(title), identifier(text(title.querySelector('strong')))];
    });
  }
  let last, revision = 0;
  const results = new Map();
  const inFlight = new Set();
  function paint(entries) {
    for (const [badge, code] of entries) {
      const state = results.get(code);
      const label = !code ? '状态未知 · 请核对番号' : state ?? '正在查询';
      if (badge.textContent !== label) badge.textContent = label;
    }
  }
  function scan() {
    if (last !== location.href) {
      last = location.href;
      revision += 1;
      results.clear();
      inFlight.clear();
    }
    const entries = detail ? setupDetail() : listEntries();
    paint(entries);
    const ids = [...new Set(entries.map(([, code]) => code).filter(code => code && !results.has(code) && !inFlight.has(code)))];
    const generation = revision;
    for (let i = 0; i < ids.length; i += 200) {
      const group = ids.slice(i, i + 200);
      group.forEach(id => inFlight.add(id));
      request({type: 'owned', ids: group}).then(data => {
        if (generation !== revision) return;
        for (const id of group) {
          inFlight.delete(id);
          results.set(id, data.error ? `状态未知 · ${data.error}` : data.owned.includes(id) ? '已拥有' : '未拥有');
        }
        paint(entries);
        schedule();
      });
    }
  }
  let timer;
  function schedule() {
    clearTimeout(timer);
    timer = setTimeout(scan, 110);
  }
  new MutationObserver(schedule).observe(document.body, {childList: true, subtree: true, characterData: true});
  addEventListener('popstate', schedule);
  schedule();
})();
