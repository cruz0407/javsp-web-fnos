(() => {
  const host = location.hostname;
  const javdb = /(^|\.)javdb\.com$/.test(host);
  const javlibrary = /(^|\.)(f101w\.com|javlibrary\.com)$/.test(host);
  if (!javdb && !javlibrary) return;

  async function request(message) {
    try {
      return await chrome.runtime.sendMessage(message) || {error: '扩展未响应，请刷新后重试'};
    } catch {
      return {error: '扩展未响应，请刷新后重试'};
    }
  }

  const sourceNames = {javlibrary_top: 'JavLibrary 高评价', javlibrary_wanted: 'JavLibrary 最想要'};
  const periodNames = {monthly: '月榜', all: '总榜'};
  const boards = {'vl_bestrated.php': 'javlibrary_top', 'vl_mostwanted.php': 'javlibrary_wanted'};
  const modes = {1: 'monthly', 2: 'all'};

  function importToken() {
    const params = new URLSearchParams(location.hash.replace(/^#/, ''));
    return params.get('javsp_import') || '';
  }

  function rankingIdentity() {
    const file = location.pathname.replace(/\/+$/, '').split('/').pop();
    const source = boards[file];
    if (!source) return {error: '当前页面不是受支持的 JavLibrary 榜单（高评价 / 最想要）。'};
    const params = new URLSearchParams(location.search);
    const period = modes[params.get('mode') || ''];
    if (!period) {
      return {source, error: '无法从地址识别月榜或总榜（需要 mode=1 或 mode=2）。请从 JavSP「发现 → 榜单」点击「浏览器刷新」打开对应页面。'};
    }
    const page = params.get('page');
    if (page && page !== '1') {
      return {source, period, error: '当前不是榜单第一页。请在原站返回第一页后再回传，避免只导入部分排名。'};
    }
    return {source, period, page_url: location.origin + location.pathname + location.search};
  }

  function rankingCards() {
    return [...document.querySelectorAll('.videothumblist .video, .videos .video, .videothumbnails .video')];
  }

  function scanRanking() {
    const identity = rankingIdentity();
    if (identity.error) return {...identity, token: importToken(), items: []};
    const items = rankingCards().map((card, index) => {
      const image = card.querySelector('img');
      const link = card.querySelector('a[href]');
      return {
        rank: index + 1,
        code: card.querySelector('.id')?.textContent?.trim() || '',
        title: card.querySelector('.title')?.textContent?.trim() || '',
        source_url: link?.href || '',
        cover: image?.currentSrc || image?.src || '',
      };
    });
    if (items.length < 20) {
      return {...identity, token: importToken(), items, error: `当前页仅识别到 ${items.length} 条榜单，少于 20 条；请确认页面已完整加载。`};
    }
    const missing = items.findIndex(item => !item.code);
    if (missing !== -1) {
      return {...identity, token: importToken(), items, error: `第 ${missing + 1} 条缺少番号，可能页面结构变化；为避免导入错误榜单，已停止回传。`};
    }
    return {...identity, token: importToken(), items};
  }

  function addRankingPanel() {
    const token = importToken();
    if (!token) return;
    const panel = document.createElement('section');
    panel.className = 'javsp-ranking';
    panel.setAttribute('role', 'dialog');
    panel.setAttribute('aria-label', 'JavSP 榜单回传');
    const title = document.createElement('h3');
    title.textContent = 'JavSP 榜单回传';
    const meta = document.createElement('p');
    const feedback = document.createElement('p');
    feedback.className = 'javsp-ranking-feedback';
    feedback.setAttribute('role', 'status');
    const button = document.createElement('button');
    button.type = 'button';
    button.textContent = '回传当前榜单到 JavSP';
    panel.append(title, meta, button, feedback);
    document.body.append(panel);

    let sending = false;
    function refresh() {
      if (sending) return;
      const data = scanRanking();
      const label = data.source ? `${sourceNames[data.source] || data.source}${data.period ? ' · ' + periodNames[data.period] : ''}` : '榜单页面';
      if (data.error) {
        meta.textContent = `${label}：${data.error}`;
        button.disabled = true;
        feedback.textContent = '未回传，JavSP 现有榜单不会被修改。';
        return;
      }
      meta.textContent = `${label} · 第 1 页 ${data.items.length} 条。核对后在原站完成人机验证，再点击回传。`;
      button.disabled = false;
      feedback.textContent = '';
    }
    button.addEventListener('click', async () => {
      const current = scanRanking();
      if (current.error) {
        refresh();
        return;
      }
      sending = true;
      button.disabled = true;
      feedback.textContent = '正在回传当前页排名（不包含 Cookie）…';
      const result = await request({
        type: 'ranking-import',
        payload: {token, source: current.source, period: current.period, page_url: current.page_url, items: current.items},
      });
      if (result.error) {
        sending = false;
        feedback.textContent = `回传失败：${result.error}`;
        button.disabled = false;
        return;
      }
      button.textContent = '回传成功';
      feedback.textContent = `已回传 ${result.count} 条${periodNames[current.period] || ''}排名。回到 JavSP 榜单页即可看到更新。`;
    });
    let refreshTimer;
    new MutationObserver(() => {
      clearTimeout(refreshTimer);
      refreshTimer = setTimeout(refresh, 150);
    }).observe(document.body, {childList: true, subtree: true});
    refresh();
  }

  if (javlibrary) {
    chrome.runtime.onMessage.addListener((message, sender, reply) => {
      if (message?.type !== 'ranking-scan') return;
      reply(scanRanking());
    });
    addRankingPanel();
    return;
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
