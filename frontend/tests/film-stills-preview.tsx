import { createRoot } from 'react-dom/client';
import { QueryClient, QueryClientProvider } from '@tanstack/react-query';
import { FilmStills } from '../src/features/film/FilmStills';
import type { Task } from '../src/types';
import '../src/style.css';
import '../src/features/film/film-detail.css';

const params = new URLSearchParams(location.search);
const count = Number(params.get('count') ?? 3);
const limit = Number(params.get('limit') ?? 6);
const showAll = params.get('showAll') === '1';
const filmLayout = params.get('layout') === 'film';
const task: Task = {
  id: 'stills-test', status: 'succeeded', updated_at: '2026-12-05T00:00:00+08:00',
  fanart_count: count, image_retry_available: params.get('retry') === '1',
};
document.documentElement.dataset.privacyMode = params.get('privacy') === '1' ? '1' : '0';

createRoot(document.getElementById('app')!).render(<QueryClientProvider client={new QueryClient()}>
  <aside className="sidebar"><span className="brand">JavSP WEB</span></aside>
  <main id="main-content"><div className={filmLayout ? 'film-detail-stills' : undefined}>
    <FilmStills task={task} previewLimit={limit} showAll={showAll} />
  </div></main>
</QueryClientProvider>);
