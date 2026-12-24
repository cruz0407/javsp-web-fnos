import { createRoot } from 'react-dom/client';
import { QueryClient, QueryClientProvider } from '@tanstack/react-query';
import { HashRouter, Route, Routes, useNavigate, useParams } from 'react-router-dom';
import Film from '../src/pages/Film';
import { TaskInspector } from '../src/organize/TaskInspector';
import type { Task } from '../src/types';
import '../src/style.css';

// Standalone browser harness for the artwork-version regression: the Film route
// paints the library summary first and then swaps to the detail response, and
// the task route opens a linked auxiliary task of the same film. API responses
// are mocked by the Playwright script so both views carry canonical
// artwork_version values while their own updated_at values differ.
const canonical = '2026-12-09T20:53:00.895550+08:00';
const snapshot: Task = {
  id: 'film-66', status: 'succeeded', task_type: 'scrape',
  name: '版本测试影片', title: '版本测试影片',
  updated_at: '2026-12-12T16:49:11.084601+08:00',
  finished_at: '2026-12-09T20:53:00.639941+08:00',
  artwork_version: canonical,
  cover_count: 1, fanart_count: 10, preview_status: 'done',
  frames_done: 40, frames_total: 40, preview_columns: 4,
  progress: {
    metadata: { dvdid: 'VER-066', title: '版本测试影片' },
    output: { save_dir: '/media/VER-066' },
    images: { cover_status: 'completed', fanart_done: 10, fanart_total: 10 },
    image_sources: { fanart_source: { width: 1280, height: 720, ratio: 1.78, kind: 'dmm', standard: true } },
  },
};


function OpenFilm() {
  const navigate = useNavigate();
  return <button type="button" onClick={() => navigate('/film/film-66', { state: { film: snapshot } })}>打开影片</button>;
}

function OpenTask() {
  const navigate = useNavigate();
  return <button type="button" onClick={() => navigate('/task/copy-1')}>打开关联任务</button>;
}

function TaskRoute() {
  const { id } = useParams();
  return <main id="main-content"><TaskInspector id={id || ''} /></main>;
}

const client = new QueryClient({ defaultOptions: { queries: { retry: false, staleTime: 0, refetchOnWindowFocus: false } } });

createRoot(document.getElementById('app')!).render(
  <QueryClientProvider client={client}>
    <HashRouter>
      <main id="main-content">
        <nav style={{ position: 'fixed', top: 8, right: 8, zIndex: 9999, display: 'flex', gap: 8 }}>
          <OpenFilm />
          <OpenTask />
        </nav>
        <Routes>
          <Route path="/film/:id" element={<Film />} />
          <Route path="/task/:id" element={<TaskRoute />} />
        </Routes>
      </main>
    </HashRouter>
  </QueryClientProvider>,
);
