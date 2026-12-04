import { QueryClientProvider } from '@tanstack/react-query';
import { createRoot } from 'react-dom/client';
import { HashRouter, Link, Route, Routes } from 'react-router-dom';
import { client, useApi } from '../../src/query';
import type { User } from '../../src/types';
import Workbench from '../../src/pages/Workbench';
import '../../src/style.css';

function Preview() {
  const session = useApi<User>('/api/auth/me');
  if (!session.data) return <p>正在读取预览会话</p>;
  const canManage = session.data.role === 'admin';
  return <>
    <aside className="sidebar"><strong className="brand">JavSP WEB</strong><nav aria-label="预览导航">
      <Link to="/scrape">整理与刮削</Link>{canManage && <Link to="/settings">系统设置</Link>}
    </nav></aside>
    <header className="mobile-header"><strong className="brand">JavSP WEB</strong></header>
    <main id="main-content"><Routes>
      <Route path="/scrape" element={<Workbench canManage={canManage} />} />
      <Route path="/settings" element={<h1>系统设置</h1>} />
    </Routes></main>
  </>;
}

createRoot(document.getElementById('app')!).render(
  <HashRouter><QueryClientProvider client={client}><Preview /></QueryClientProvider></HashRouter>,
);
