import { StrictMode, Suspense, lazy, useEffect, useRef, useState } from 'react';
import type { FormEvent } from 'react';
import { createRoot } from 'react-dom/client';
import { HashRouter, Link, Navigate, Outlet, Route, Routes, useLocation, useMatch } from 'react-router-dom';
import { QueryClientProvider, useMutation, useQuery } from '@tanstack/react-query';
import { Clapperboard, Compass, Download, FolderInput, Image, LogOut, Menu, RefreshCw, Settings as SettingsIcon, Sparkles, X } from 'lucide-react';
import { ApiError, errorMessage, request, sessionExpired } from './api';
import { client } from './query';
import { Button, Failure, State } from './ui';
import type { User } from './types';
import { PrivacyToggle } from './privacy';
import { ManualVerificationCenter } from './features/manual-verification';
import './style.css';

const Library = lazy(() => import('./pages/Library'));
const Film = lazy(() => import('./pages/Film'));
const Organize = lazy(() => import('./pages/Organize'));
const Workbench = lazy(() => import('./pages/Workbench'));
const ScrapeChrome = lazy(() => import('./pages/ScrapeChrome'));
const Presets = lazy(() => import('./pages/Presets'));
const Sources = lazy(() => import('./pages/Sources'));
const Discover = lazy(() => import('./pages/Discover'));
const ImageSearch = lazy(() => import('./pages/ImageSearch'));
const Downloads = lazy(() => import('./pages/Downloads'));
const Assistant = lazy(() => import('./pages/Assistant'));
const Settings = lazy(() => import('./pages/Settings'));
const FnosBridge = lazy(() => import('./pages/FnosBridge'));
const sessionKey = ['session'];
const links = [
  { to: '/library', name: '影片库', Icon: Clapperboard, primary: true },
  { to: '/discover', name: '发现', Icon: Compass, primary: true },
  { to: '/image-search', name: '图搜', Icon: Image },
  { to: '/scrape', name: '整理与刮削', Icon: FolderInput, primary: true },
  { to: '/fnos-bridge', name: '飞牛同步', Icon: RefreshCw },
  { to: '/downloads', name: '下载管理', Icon: Download, primary: true },
  { to: '/ai-scrape', name: 'AI 助手', Icon: Sparkles, admin: true },
  { to: '/settings', name: '系统设置', Icon: SettingsIcon, admin: true },
];

function LegacyDiscovery({ tab }: { tab: 'rankings' | 'subscriptions' }) {
  const { search } = useLocation();
  const params = new URLSearchParams(search);
  params.set('tab', tab);
  return <Navigate replace to={`/discover?${params}`} />;
}

function Brand() {
  return <Link to="/library" className="brand"><img src="/assets/javsp-logo.png" alt="" width={30} height={30} />JavSP WEB</Link>;
}

function Login({ expired }: { expired: boolean }) {
  const login = useMutation({
    mutationFn: (data: { username: string; password: string }) => request<User>('/api/auth/login', { method: 'POST', data, session: false }),
    onSuccess: user => client.setQueryData(sessionKey, user),
  });
  function submit(event: FormEvent<HTMLFormElement>) {
    event.preventDefault();
    const data = new FormData(event.currentTarget);
    login.mutate({ username: String(data.get('username')).trim(), password: String(data.get('password')) });
  }
  return <main className="login-layout"><section className="panel login-card"><Brand /><h1>登录 JavSP WEB</h1>
    {expired && <p role="status">会话已过期，请重新登录。</p>}
    <form onSubmit={submit}><label>用户名<input name="username" autoComplete="username" required /></label>
      <label>密码<input name="password" type="password" autoComplete="current-password" required /></label>
      {login.isError && <p role="alert" className="error-text">{errorMessage(login.error)}</p>}
      <Button className="primary" type="submit" disabled={login.isPending}>{login.isPending ? '正在登录…' : '登录'}</Button>
    </form>
  </section></main>;
}

function Layout({ user, signOut }: { user: User; signOut: () => void }) {
  const [menu, setMenu] = useState(false);
  const location = useLocation();
  const content = useRef<HTMLElement>(null);
  const drawer = useRef<HTMLDialogElement>(null);
  const isFilm = Boolean(useMatch('/film/:id'));
  const isTask = Boolean(useMatch('/task/:id'));
  const active = isFilm ? '/library'
    : isTask || location.pathname.startsWith('/organize') || location.pathname === '/presets'
      || location.pathname === '/crawlers' || location.pathname === '/health' ? '/scrape'
      : location.pathname === '/rankings' || location.pathname === '/subscriptions' ? '/discover'
        : location.pathname.split('/').slice(0, 2).join('/');
  const page = links.find(link => link.to === active)?.name;
  const accessible = links.filter(link => !link.admin || user.role === 'admin');
  const lastPath = useRef(location.pathname);
  const logout = useMutation({
    mutationFn: () => request('/api/auth/logout', { method: 'POST', session: false }),
    onSuccess: signOut,
  });

  useEffect(() => {
    document.title = `${isFilm ? '影片详情' : isTask ? '整理任务' : page ?? '影片库'} · JavSP WEB`;
    if (lastPath.current !== location.pathname) {
      lastPath.current = location.pathname;
      window.scrollTo(0, 0);
      content.current?.focus({ preventScroll: true });
    }
  }, [isFilm, isTask, location.pathname, page]);

  useEffect(() => {
    if (!menu || !drawer.current) return;
    const element = drawer.current;
    element.showModal();
    return () => { element.close(); };
  }, [menu]);

  function navigation(className?: string, onlyPrimary = false) {
    return <nav className={className} aria-label="主导航">{(onlyPrimary ? accessible.filter(link => link.primary) : accessible).map(({ to, name, Icon }) =>
      <Link key={to} to={to} aria-current={active === to ? 'page' : undefined} className={active === to ? 'current' : ''}
        onClick={() => setMenu(false)}><Icon size={18} aria-hidden /><span>{name}</span></Link>)}</nav>;
  }

  const account = <div className="account">
    {logout.isError && <p className="error-text" role="alert">{errorMessage(logout.error)}</p>}
    <div className="account-name"><span aria-hidden="true">{(user.display_name || user.username).slice(0, 1).toUpperCase()}</span>{user.display_name || user.username}</div>
    <PrivacyToggle />
    <Button onClick={() => logout.mutate()} disabled={logout.isPending}><LogOut size={16} aria-hidden />退出</Button>
  </div>;
  return <>
    <a className="skip" href="#main-content" onClick={event => { event.preventDefault(); content.current?.focus(); }}>跳到内容</a>
    <aside className="sidebar"><Brand />{navigation()}{account}</aside>
    <header className="mobile-header"><Button aria-label="菜单" aria-expanded={menu} onClick={() => setMenu(true)}><Menu size={20} aria-hidden /></Button><Brand /><PrivacyToggle compact /></header>
    {menu && <dialog ref={drawer} className="nav-drawer" aria-label="全部导航"
      onCancel={event => { event.preventDefault(); setMenu(false); }} onClick={event => { if (event.target === event.currentTarget) setMenu(false); }}>
      <div className="drawer-content"><div className="section-heading"><Brand /><Button aria-label="关闭菜单" onClick={() => setMenu(false)}><X size={18} /></Button></div>
        {navigation()}{account}</div>
    </dialog>}
    <main id="main-content" ref={content} tabIndex={-1}>
      <Suspense fallback={<State title="正在加载页面" mode="loading" />}><Outlet /></Suspense>
    </main>
    <footer className="bottom-nav" inert={menu}>{navigation(undefined, true)}</footer>
    <div className="manual-verification-mount"><ManualVerificationCenter /></div>
  </>;
}

function App() {
  const [expired, setExpired] = useState(false);
  const session = useQuery({ queryKey: sessionKey, queryFn: async ({ signal }) => {
    try { return await request<User>('/api/auth/me', { signal, session: false }); }
    catch (error) { if (error instanceof ApiError && error.status === 401) return null; throw error; }
  }, staleTime: Infinity });
  useEffect(() => {
    function expire() { setExpired(true); signOut(); }
    sessionExpired.addEventListener('expired', expire);
    return () => sessionExpired.removeEventListener('expired', expire);
  }, []);
  function signOut() {
    void client.cancelQueries();
    client.removeQueries({ predicate: query => query.queryKey[0] !== sessionKey[0] });
    client.setQueryData(sessionKey, null);
  }
  if (session.isPending) return <State mode="loading" title="正在连接 JavSP WEB" />;
  if (session.isError) return <Failure title="连接失败" error={session.error} retry={session.refetch} />;
  if (!session.data) return <Login expired={expired} />;
  return <Routes>
    <Route element={<Layout user={session.data} signOut={() => { setExpired(false); signOut(); }} />}>
      <Route index element={<Navigate to="/library" replace />} />
      <Route path="library" element={<Library />} />
      <Route path="film/:id" element={<Film />} />
      <Route element={<ScrapeChrome canManage={session.data.role === 'admin'} />}>
        <Route path="organize/:id?" element={<Workbench canManage={session.data.role === 'admin'} />} />
        <Route path="scrape" element={<Workbench canManage={session.data.role === 'admin'} />} />
        <Route path="presets" element={<Presets canManage={session.data.role === 'admin'} />} />
        <Route path="crawlers" element={<Sources canManage={session.data.role === 'admin'} />} />
      </Route>
      <Route path="task/:id" element={<Organize />} />
      <Route path="discover" element={<Discover />} />
      <Route path="rankings" element={<LegacyDiscovery tab="rankings" />} />
      <Route path="subscriptions" element={<LegacyDiscovery tab="subscriptions" />} />
      <Route path="image-search" element={<ImageSearch canManage={session.data.role === 'admin'} />} />
      <Route path="downloads" element={<Downloads canManage={session.data.role === 'admin'} />} />
      <Route path="health" element={<Navigate to="/scrape?tab=health" replace />} />
      <Route path="ai-scrape" element={<Assistant canManage={session.data.role === 'admin'} />} />
      <Route path="settings" element={<Settings user={session.data} />} />
      <Route path="fnos-bridge" element={<FnosBridge canManage={session.data.role === 'admin'} />} />
      <Route path="automation" element={<Navigate to="/scrape?tab=automation" replace />} />
      <Route path="crawler-config" element={<Navigate to="/crawlers" replace />} />
      <Route path="maintenance" element={<Navigate to="/settings?tab=maintenance" replace />} />
      <Route path="auto-scrape" element={<Navigate to="/scrape?tab=automation" replace />} />
      <Route path="overview" element={<Navigate to="/library" replace />} />
      <Route path="dashboard" element={<Navigate to="/scrape?tab=tasks" replace />} />
      <Route path="tasks" element={<Navigate to="/scrape?tab=tasks" replace />} />
      <Route path="*" element={<Navigate to="/library" replace />} />
    </Route>
  </Routes>;
}

createRoot(document.getElementById('app')!).render(<StrictMode><QueryClientProvider client={client}>
  <HashRouter><App /></HashRouter>
</QueryClientProvider></StrictMode>);
