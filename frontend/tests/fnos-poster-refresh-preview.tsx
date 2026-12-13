import { createRoot } from 'react-dom/client';
import { QueryClientProvider } from '@tanstack/react-query';
import { PosterRefresh } from '../src/features/fnos/PosterRefresh';
import { client } from '../src/query';
import '../src/style.css';
import '../src/features/film/film-detail.css';

// Same JSON contract as the API; POSTs and the status GET stay requestable so the
// browser test can assert the real component flow without a backend process.
declare global {
  interface Window { __requests?: { url: string; method: string; body?: unknown }[] }
}

const status = {
  task_id: 'demo-001', film: '合成影片 · DEMO-001', guid: 'a'.repeat(32), source: 'poster.jpg',
  manual: false,
  poster: { rel: '/5e/ca/poster-' + 'a'.repeat(32) + '.webp', version: 0, bytes: 18432 },
  pin: { rel: '', version: 0, file_exists: false },
  reverted: false,
  cache: { mounted: false, invalidated: 0, supported: false,
    note: '未挂载飞牛缩略图缓存目录（/trim/cache），没有读取或删除任何缓存；本次通过版本化文件名更换图片 URL，不声称缓存已失效。' },
  can_refresh: true,
};

const refreshed = {
  ok: true, film: '合成影片 · DEMO-001', mechanism: 'versioned_path',
  poster: { rel: '/5e/ca/poster-' + 'a'.repeat(32) + '-v1.webp', version: 1,
    width: 60, height: 90, bytes: 18432, sha256: '9f2c1d4e8a7b6c5d4e3f2a1b0c9d8e7f6a5b4c3d2e1f0a9b8c7d6e5f4a3b2c1d',
    url_changed: true },
  previous: { rel: '/5e/ca/poster-' + 'a'.repeat(32) + '.webp', bytes: 18432 },
  references: ['a'.repeat(32), 'b'.repeat(32)],
  skipped: {}, manual: false, old_file_removed: true,
  cache: { mounted: false, invalidated: 0, supported: false, note: '未挂载飞牛缩略图缓存目录' },
  boundary: ['只改这部影片引用的飞牛封面路径；本地 poster/cover 与人工封面标记未改动。',
    '提交后旧图片仅在没有任何 item 行引用时删除。',
    '未挂载飞牛缩略图缓存目录：本次没有读取或删除缓存，无法证明 400px 派生图已失效。'],
};

window.__requests = [];
const realFetch = window.fetch.bind(window);
window.fetch = async (input, init) => {
  const url = typeof input === 'string' ? input : input instanceof URL ? input.href : input.url;
  const method = (init?.method ?? 'GET').toUpperCase();
  window.__requests!.push({ url, method, body: init?.body ? JSON.parse(String(init.body)) : undefined });
  if (url.startsWith('/api/fnos-bridge/poster/status')) return json(status);
  if (url === '/api/fnos-bridge/poster/refresh' && method === 'POST') return json(refreshed);
  return realFetch(input as RequestInfo, init);
};
function json(body: unknown, code = 200) {
  return new Response(JSON.stringify(body), { status: code, headers: { 'Content-Type': 'application/json' } });
}

function Preview() {
  return <main id="main-content"><div className="film-detail"><div className="film-detail-shell">
    <div className="film-management-body"><PosterRefresh taskId="demo-001" /></div>
  </div></div></main>;
}

createRoot(document.getElementById('app')!).render(
  <QueryClientProvider client={client}><Preview /></QueryClientProvider>);