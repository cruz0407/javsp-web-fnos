import { Component, Fragment, StrictMode, Suspense, lazy, useEffect, useLayoutEffect, useRef, useState } from 'react';
import type { FormEvent, ReactNode } from 'react';
import { createRoot } from 'react-dom/client';
import { HashRouter, Link, Navigate, Outlet, Route, Routes, useLocation, useMatch } from 'react-router-dom';
import { QueryClientProvider, useMutation, useQuery } from '@tanstack/react-query';
import { Clapperboard, Compass, Download, FolderInput, Image, LogOut, Menu, RefreshCw, Settings as SettingsIcon, Sparkles, Wrench, X } from 'lucide-react';
import { ApiError, errorMessage, request, sessionExpired } from './api';
import { client, useApi } from './query';
import { imageSearchNavigationVisible, imageSearchSettingsPath, navigationLinks, type ImageSearchSettings } from './image-search';
import { Button, Failure, State } from './ui';
import type { User } from './types';
import { PrivacyToggle } from './privacy';
import { ThemeToggle } from './theme';
import type { LibraryLocation } from './pages/Library';
import { ManualVerificationCenter } from './features/manual-verification';
import { clearChunkRetry, isChunkLoadError, markChunkRetry } from './chunk-recovery';
import './style.css';

// One table serves lazy routes and prefetching. Hashed chunks disappear on a
// deploy, so a failed import reloads once; a broken build shows a retry card.
const routeModules = {
  library: () => import('./pages/Library'),
  film: () => import('./pages/Film'),
  organize: () => import('./pages/Organize'),
  scrape: () => import('./pages/Workbench'),
  'scrape-chrome': () => import('./pages/ScrapeChrome'),
  presets: () => import('./pages/Presets'),
  crawlers: () => import('./pages/Sources'),
  task: () => import('./pages/Organize'),
  discover: () => import('./pages/Discover'),
  'image-search': () => import('./pages/ImageSearch'),
  downloads: () => import('./pages/Downloads'),
  'ai-scrape': () => import('./pages/Assistant'),
  settings: () => import('./pages/Settings'),
  'fnos-bridge': () => import('./pages/FnosBridge'),
  compatibility: () => import('./pages/Compatibility'),
  repairs: () => import('./pages/Repairs'),
};
type RouteName = keyof typeof routeModules;

function loadRoute<T>(name: RouteName, load: () => Promise<T>): Promise<T> {
  return load().then(module => { clearChunkRetry(sessionStorage, name); return module; }, error => {
    if (!isChunkLoadError(error) || !markChunkRetry(sessionStorage, name)) throw error;
    window.location.reload();
    return new Promise<T>(() => {});
  });
}

// Start the current route's chunk while /api/auth/me is still in flight, and
// warm a chunk on link intent instead of waiting for its first render.
function prefetchRoute(path: string) {
  const name = path.replace(/^#?\/?/, '').split(/[?/]/)[0] || 'library';
  const load = (routeModules as Record<string, (() => Promise<unknown>) | undefined>)[name];
  if (load) void load().then(() => clearChunkRetry(sessionStorage, name as RouteName), () => {});
  // The film detail covers the library list, so its chunk must already be
  // available when a poster opens; otherwise the first open suspends.
  if (name === 'library') void routeModules.film().then(() => clearChunkRetry(sessionStorage, 'film'), () => {});
}

const Library = lazy(() => loadRoute('library', routeModules.library));
const Film = lazy(() => loadRoute('film', routeModules.film));
const Organize = lazy(() => loadRoute('organize', routeModules.organize));
const Workbench = lazy(() => loadRoute('scrape', routeModules.scrape));
const ScrapeChrome = lazy(() => loadRoute('scrape-chrome', routeModules['scrape-chrome']));
const Presets = lazy(() => loadRoute('presets', routeModules.presets));
const Sources = lazy(() => loadRoute('crawlers', routeModules.crawlers));
const Discover = lazy(() => loadRoute('discover', routeModules.discover));
const ImageSearch = lazy(() => loadRoute('image-search', routeModules['image-search']));
const Downloads = lazy(() => loadRoute('downloads', routeModules.downloads));
const Assistant = lazy(() => loadRoute('ai-scrape', routeModules['ai-scrape']));
const Settings = lazy(() => loadRoute('settings', routeModules.settings));
const FnosBridge = lazy(() => loadRoute('fnos-bridge', routeModules['fnos-bridge']));
const Compatibility = lazy(() => loadRoute('compatibility', routeModules.compatibility));
const Repairs = lazy(() => loadRoute('repairs', routeModules.repairs));
const sessionKey = ['session'];

/**
 * Keeps the library list mounted while a film detail covers it. The list owns
 * a pinned router location (its own filters, history key and scroll) so the
 * detail URL can change without the list unmounting or refetching; leaving the
 * library/film pair unmounts it and the next entry behaves like a fresh page.
 */
function LibraryStack({ admin }: { admin: boolean }) {
  const location = useLocation();
  const filmDetail = Boolean(useMatch('/film/:id'));
  const libraryPath = location.pathname === '/library';
  const pinned = useRef<{ entry: string; generation: number; location: LibraryLocation } | null>(null);
  const generation = useRef(0);
  if (libraryPath) {
    const entry = `${location.key}\u0000${location.search}`;
    if (!pinned.current || pinned.current.entry !== entry) {
      // A different history entry or filter set starts a fresh list, matching
      // the previous route mount; the same entry after a film keeps its DOM.
      if (pinned.current) generation.current += 1;
      pinned.current = {
        entry, generation: generation.current,
        location: { pathname: location.pathname, search: location.search, key: location.key },
      };
    }
  }
  const list = pinned.current;
  return <>
    {list && <div className="library-view" data-paused={filmDetail ? 'true' : undefined}
      inert={filmDetail} aria-hidden={filmDetail || undefined}>
      <Suspense fallback={<State title="正在加载页面" mode="loading" />}>
        <Library key={list.generation} location={list.location} active={!filmDetail} admin={admin} />
      </Suspense>
    </div>}
    <Suspense fallback={<State title="正在加载页面" mode="loading" />}><Outlet /></Suspense>
  </>;
}
const navigationSections: Record<string, string> = { '/library': '浏览', '/repairs': '浏览', '/scrape': '媒体管理', '/ai-scrape': '工具与设置' };
const links = [
  { to: '/library', name: '影片库', Icon: Clapperboard, primary: true },
  { to: '/repairs', name: '转换与修复', Icon: Wrench, admin: true },
  { to: '/discover', name: '发现', Icon: Compass, primary: true },
  { to: '/image-search', name: '图搜', Icon: Image },
  { to: '/scrape', name: '整理与刮削', Icon: FolderInput, primary: true },
  { to: '/fnos-bridge', name: '飞牛同步', Icon: RefreshCw },
  { to: '/downloads', name: '下载管理', Icon: Download, primary: true },
  { to: '/ai-scrape', name: 'AI 助手', Icon: Sparkles, admin: true },
  { to: '/settings', name: '系统设置', Icon: SettingsIcon, admin: true },
];

prefetchRoute(window.location.hash);

/** Catches a chunk that still fails after the one-shot reload, keeping the shell visible. */
class RouteBoundary extends Component<{ children: ReactNode; resetKey: string }, { failed: boolean }> {
  state = { failed: false };
  static getDerivedStateFromError() { return { failed: true }; }
  componentDidUpdate(previous: { resetKey: string }) {
    if (this.state.failed && previous.resetKey !== this.props.resetKey) this.setState({ failed: false });
  }
  render() {
    return this.state.failed
      ? <State mode="error" title="页面加载失败" detail="页面资源可能已更新，请刷新后重试。"><Button onClick={() => window.location.reload()}>刷新页面</Button></State>
      : this.props.children;
  }
}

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
  const active = isFilm || location.pathname === '/compatibility' ? '/library'
    : location.pathname === '/repairs' ? '/repairs'
    : isTask || location.pathname.startsWith('/organize') || location.pathname === '/presets'
      || location.pathname === '/crawlers' || location.pathname === '/health' ? '/scrape'
      : location.pathname === '/rankings' || location.pathname === '/subscriptions' ? '/discover'
        : location.pathname.split('/').slice(0, 2).join('/');
  const imageSearch = useApi<ImageSearchSettings>(imageSearchSettingsPath);
  const page = links.find(link => link.to === active)?.name;
  const pageTitle = location.pathname === '/compatibility' ? '播放兼容性' : page;
  const accessible = navigationLinks(links, user.role, imageSearchNavigationVisible(imageSearch.data, imageSearch.error));
  const lastPath = useRef(location.pathname);
  const logout = useMutation({
    mutationFn: () => request('/api/auth/logout', { method: 'POST', session: false }),
    onSuccess: signOut,
  });

  useEffect(() => {
    document.title = `${isFilm ? '影片详情' : isTask ? '整理任务' : pageTitle ?? '影片库'} · JavSP WEB`;
  }, [isFilm, isTask, pageTitle]);

  useLayoutEffect(() => {
    if (lastPath.current === location.pathname) return;
    lastPath.current = location.pathname;
    // The library and film stack owns the scroll restoration between the list
    // and its detail; other pages (and a detail opened directly) start at top.
    if (location.pathname !== '/library') window.scrollTo(0, 0);
    content.current?.focus({ preventScroll: true });
  }, [location.pathname]);

  useEffect(() => {
    if (!menu || !drawer.current) return;
    const element = drawer.current;
    element.showModal();
    return () => { element.close(); };
  }, [menu]);

  function navigation(className?: string, onlyPrimary = false) {
    return <nav className={className} aria-label="主导航">{(onlyPrimary ? accessible.filter(link => link.primary) : accessible).map(({ to, name, Icon }) =>
      <Fragment key={to}>
        {!onlyPrimary && navigationSections[to] && <span className="navigation-section">{navigationSections[to]}</span>}
        <Link to={to} aria-current={active === to ? 'page' : undefined} className={active === to ? 'current' : ''}
        onMouseEnter={() => prefetchRoute(to)} onFocus={() => prefetchRoute(to)} onClick={() => setMenu(false)}><Icon size={18} aria-hidden /><span>{name}</span></Link>
      </Fragment>)}</nav>;
  }

  const account = <div className="account">
    {logout.isError && <p className="error-text" role="alert">{errorMessage(logout.error)}</p>}
    <div className="account-name"><span aria-hidden="true">{(user.display_name || user.username).slice(0, 1).toUpperCase()}</span>{user.display_name || user.username}</div>
    <PrivacyToggle />
    <ThemeToggle />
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
      <RouteBoundary resetKey={location.key}><Suspense fallback={<State title="正在加载页面" mode="loading" />}><Outlet /></Suspense></RouteBoundary>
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
      <Route element={<LibraryStack admin={session.data.role === 'admin'} />}>
        <Route path="library" element={null} />
        <Route path="film/:id" element={<Film admin={session.data.role === 'admin'} />} />
      </Route>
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
      <Route path="compatibility" element={<Compatibility admin={session.data.role === 'admin'} />} />
      <Route path="repairs" element={<Repairs admin={session.data.role === 'admin'} />} />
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
