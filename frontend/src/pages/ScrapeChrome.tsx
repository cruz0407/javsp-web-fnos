import { Link, Outlet, useLocation } from 'react-router-dom';
import { Header } from '../ui';
import { activeTab, navTabs, tabHref } from './scrape-tabs';

export default function ScrapeChrome({ canManage = false }: { canManage?: boolean }) {
  const { pathname, search } = useLocation();
  const current = activeTab(pathname, search);
  return <>
    <Header title="整理与刮削" description="新建刮削、定时同步和任务进度在同一工作台；渠道健康、刮削预设与资料来源在下方切换。" />
    <nav className="workspace-tabs scrape-tabs" aria-label="刮削模块">
      {navTabs(canManage).map(tab =>
        <Link key={tab.key} to={tabHref(tab)} className="button" aria-current={current === tab ? 'page' : undefined}>{tab.label}</Link>)}
    </nav>
    <Outlet />
  </>;
}