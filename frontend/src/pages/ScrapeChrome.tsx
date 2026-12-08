import { Link, Outlet, useLocation } from 'react-router-dom';
import { Header } from '../ui';

const tabs: { to: string; label: string; admin?: boolean }[] = [
  { to: '/scrape', label: '工作台' },
  { to: '/scrape?tab=health', label: '渠道健康' },
  { to: '/presets', label: '刮削预设' },
  { to: '/crawlers', label: '资料来源', admin: true },
];

export default function ScrapeChrome({ canManage = false }: { canManage?: boolean }) {
  const { pathname, search } = useLocation();
  const tab = new URLSearchParams(search).get('tab');
  const active = pathname === '/presets' ? '/presets'
    : pathname === '/crawlers' ? '/crawlers'
      : pathname === '/scrape' && tab === 'health' ? '/scrape?tab=health'
        : '/scrape';
  return <>
    <Header title="整理与刮削" description="新建刮削、定时同步和任务进度在同一工作台；渠道健康、刮削预设与资料来源在下方切换。" />
    <nav className="workspace-tabs scrape-tabs" aria-label="刮削模块">
      {tabs.filter(tab => !tab.admin || canManage).map(({ to, label }) =>
        <Link key={to} to={to} className="button" aria-current={active === to ? 'page' : undefined}>{label}</Link>)}
    </nav>
    <Outlet />
  </>;
}
