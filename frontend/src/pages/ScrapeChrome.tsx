import { Link, Outlet, useLocation } from 'react-router-dom';
import { Header } from '../ui';

const tabs: { to: string; label: string; admin?: boolean }[] = [
  { to: '/scrape', label: '工作台' },
  { to: '/presets', label: '刮削预设' },
  { to: '/crawlers', label: '资料来源', admin: true },
];

export default function ScrapeChrome({ canManage = false }: { canManage?: boolean }) {
  const { pathname } = useLocation();
  const active = pathname === '/presets' ? '/presets' : pathname === '/crawlers' ? '/crawlers' : '/scrape';
  return <>
    <Header title="整理与刮削" description="新建与检查、定时同步和任务进度在同一工作台；刮削预设与资料来源在下方切换。" />
    <nav className="workspace-tabs scrape-tabs" aria-label="刮削模块">
      {tabs.filter(tab => !tab.admin || canManage).map(({ to, label }) =>
        <Link key={to} to={to} className="button" aria-current={active === to ? 'page' : undefined}>{label}</Link>)}
    </nav>
    <Outlet />
  </>;
}
