import { useEffect } from 'react';
import { createRoot } from 'react-dom/client';
import { QueryClientProvider } from '@tanstack/react-query';
import { FolderInput, RefreshCw, ScanSearch } from 'lucide-react';
import { HashRouter, Link, NavLink, Route, Routes, useLocation } from 'react-router-dom';
import FnosBridge from '../src/pages/FnosBridge';
import Organize from '../src/pages/Organize';
import Workbench from '../src/pages/Workbench';
import ScrapeChrome from '../src/pages/ScrapeChrome';
import { client, useApi } from '../src/query';
import type { User } from '../src/types';
import '../src/style.css';

const links = [
  { to: '/organize', name: '整理', Icon: FolderInput },
  { to: '/scrape', name: '刮削', Icon: ScanSearch },
  { to: '/fnos-bridge', name: '飞牛同步', Icon: RefreshCw },
];

function Preview() {
  const session = useApi<User>('/api/auth/me');
  const { pathname } = useLocation();
  useEffect(() => { window.scrollTo(0, 0); }, [pathname]);
  if (!session.data) return <p role="status">{session.isError ? '预览会话无效' : '正在读取预览会话…'}</p>;
  const canManage = session.data.role === 'admin';
  const nav = <nav aria-label="预览导航">{links.map(({ to, name, Icon }) => <NavLink key={to} to={to} className={({ isActive }) => isActive ? 'current' : ''}>
    <Icon size={18} aria-hidden /><span>{name}</span>
  </NavLink>)}</nav>;
  const brand = <Link to="/scrape" className="brand">JavSP WEB</Link>;
  return <>
    <aside className="sidebar">{brand}{nav}</aside><header className="mobile-header">{brand}</header>
    <main id="main-content" tabIndex={-1}><Routes>
      <Route path="/fnos-bridge" element={<FnosBridge canManage={canManage} />} />
      <Route element={<ScrapeChrome canManage={canManage} />}>
        <Route path="/scrape" element={<Workbench canManage={canManage} />} />
        <Route path="/organize/:id?" element={<Workbench canManage={canManage} />} />
      </Route>
      <Route path="/task/:id" element={<Organize taskView />} />
    </Routes></main>
    <footer className="bottom-nav">{nav}</footer>
  </>;
}

createRoot(document.getElementById('app')!).render(<QueryClientProvider client={client}><HashRouter><Preview /></HashRouter></QueryClientProvider>);
