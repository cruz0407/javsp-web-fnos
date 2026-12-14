import { createRoot } from 'react-dom/client';
import { QueryClientProvider } from '@tanstack/react-query';
import { RefreshCw } from 'lucide-react';
import { HashRouter, Link, NavLink, Route, Routes } from 'react-router-dom';
import FnosBridge from '../src/pages/FnosBridge';
import { PrivacyToggle } from '../src/privacy';
import { client, useApi } from '../src/query';
import type { User } from '../src/types';
import '../src/style.css';

function Preview() {
  const session = useApi<User>('/api/auth/me');
  if (!session.data) return <p role="status">{session.isError ? '预览会话无效' : '正在读取预览会话…'}</p>;
  const canManage = session.data.role === 'admin';
  const nav = <nav aria-label="预览导航">
    <NavLink to="/fnos-bridge" className={({ isActive }) => isActive ? 'current' : ''}>
      <RefreshCw size={18} aria-hidden /><span>飞牛同步</span>
    </NavLink>
  </nav>;
  const brand = <Link to="/fnos-bridge" className="brand">JavSP WEB</Link>;
  return <>
    <aside className="sidebar">{brand}<PrivacyToggle />{nav}</aside>
    <header className="mobile-header">{brand}<PrivacyToggle compact /></header>
    <main id="main-content" tabIndex={-1}><Routes>
      <Route path="/fnos-bridge" element={<FnosBridge canManage={canManage} />} />
    </Routes></main>
    <footer className="bottom-nav">{nav}</footer>
  </>;
}

createRoot(document.getElementById('app')!).render(
  <QueryClientProvider client={client}><HashRouter><Preview /></HashRouter></QueryClientProvider>,
);
