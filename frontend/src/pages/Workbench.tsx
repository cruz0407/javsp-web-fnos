import { Link, useParams, useSearchParams } from 'react-router-dom';
import { FolderInput, Link2, RefreshCw, ScanSearch, SlidersHorizontal, Workflow } from 'lucide-react';
import { Header, State, SyncPanel } from '../ui';
import { OrganizeForm } from '../organize/OrganizeForm';
import { ScrapeQueue } from './Scrape';
import { Presets } from '../features/presets/Presets';
import { Crawlers } from '../features/presets/Crawlers';
import { Automation } from '../features/presets/Automation';
import '../features/scrape/scrape.css';

const tabs = [
  { id: 'new', name: '新建与检查', Icon: FolderInput, admin: false },
  { id: 'tasks', name: '任务与进度', Icon: Workflow, admin: false },
  { id: 'presets', name: '刮削预设', Icon: SlidersHorizontal, admin: false },
  { id: 'automation', name: '自动化规则', Icon: RefreshCw, admin: true },
  { id: 'crawlers', name: '资料来源', Icon: ScanSearch, admin: true },
] as const;

export default function Workbench({ defaultTab = 'new', canManage = false }: { defaultTab?: string; canManage?: boolean }) {
  const { id } = useParams();
  const [params, setParams] = useSearchParams();
  const requested = params.get('tab') || defaultTab;
  const requestedTab = tabs.find(item => item.id === requested);
  const forbidden = Boolean(requestedTab?.admin && !canManage);
  const tab = forbidden ? defaultTab : requestedTab?.id ?? defaultTab;
  const code = params.get('code');
  return <>
    <Header title="整理与刮削" description="检查路径与预设、提交扫描，并在同一工作台跟踪任务、规则和资料来源。">
      <div className="actions"><Link className="button" to="/fnos-bridge"><Link2 size={16} aria-hidden />飞牛同步</Link></div>
    </Header>
    {code && <p className="notice">待整理影片：<strong>{code}</strong>。请填写对应的源文件路径。</p>}
    <nav className="workspace-tabs" aria-label="整理与刮削模块">{tabs.filter(item => !item.admin || canManage).map(({ id: value, name, Icon }) =>
      <button type="button" key={value} className="button" aria-current={value === tab ? 'page' : undefined}
        onClick={() => setParams(value === defaultTab ? {} : { tab: value })}><Icon size={16} aria-hidden />{name}</button>)}</nav>
    {forbidden ? <State title="权限不足" detail="只有管理员可以维护自动化规则和资料来源。" />
      : tab === 'new' ? <div className="organize-layout"><div><OrganizeForm id={id} /></div><aside><SyncPanel /></aside></div>
      : tab === 'tasks' ? <ScrapeQueue />
      : tab === 'presets' ? <Presets canManage={canManage} />
      : tab === 'automation' ? <Automation />
      : <Crawlers canManage={canManage} />}
  </>;
}
