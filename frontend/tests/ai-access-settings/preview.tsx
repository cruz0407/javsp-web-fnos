import { QueryClientProvider } from '@tanstack/react-query';
import { createRoot } from 'react-dom/client';
import { HashRouter, Link, Route, Routes } from 'react-router-dom';
import { client, useApi } from '../../src/query';
import type { User } from '../../src/types';
import Assistant from '../../src/pages/Assistant';
import Settings from '../../src/pages/Settings';
import '../../src/style.css';

function Preview() {
  const session = useApi<User>('/api/auth/me');
  if (!session.data) return <p>正在读取预览会话</p>;
  const user = session.data;
  const canManage = user.role === 'admin';
  return <>
    <aside className="sidebar"><strong className="brand">JavSP WEB</strong><nav aria-label="预览导航">
      <Link to="/ai-scrape">AI 助手</Link>{canManage && <Link to="/settings">系统设置</Link>}
    </nav></aside>
    <header className="mobile-header"><strong className="brand">JavSP WEB</strong></header>
    <main id="main-content"><Routes>
      <Route path="/ai-scrape" element={<Assistant canManage={canManage} />} />
      <Route path="/settings" element={<Settings user={user} />} />
    </Routes></main>
  </>;
}

createRoot(document.getElementById('app')!).render(<HashRouter><QueryClientProvider client={client}><Preview /></QueryClientProvider></HashRouter>);
