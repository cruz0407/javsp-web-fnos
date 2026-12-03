import { useEffect } from 'react';
import { Database, FileCog } from 'lucide-react';
import { Link, Navigate, useParams, useSearchParams } from 'react-router-dom';
import { Header, State } from '../ui';
import { OrganizeForm } from '../organize/OrganizeForm';
import { ScrapeQueue } from './Scrape';
import { ScheduleSync } from '../features/presets/ScheduleSync';
import '../features/scrape/scrape.css';
import '../features/scrape/workbench.css';

const anchors: Record<string, string> = {
  new: 'workbench-new', tasks: 'workbench-tasks', automation: 'workbench-schedule',
};
const adminOnly: Record<string, true> = { automation: true };

export default function Workbench({ defaultTab: _defaultTab = 'new', canManage = false }: { defaultTab?: string; canManage?: boolean }) {
  const { id } = useParams();
  const [params] = useSearchParams();
  const requested = params.get('tab');
  const code = params.get('code');
  const forbidden = Boolean(requested && adminOnly[requested] && !canManage);
  const target = requested ? anchors[requested] : undefined;

  useEffect(() => {
    if (!target || forbidden) return;
    const scroll = () => document.getElementById(target)?.scrollIntoView({ block: 'start' });
    const frame = requestAnimationFrame(scroll);
    const timer = window.setTimeout(scroll, 250);
    return () => { cancelAnimationFrame(frame); window.clearTimeout(timer); };
  }, [target, forbidden]);

  if (requested === 'presets') return <Navigate to="/presets" replace />;
  if (requested === 'crawlers') return <Navigate to="/crawlers" replace />;

  return <>
    <Header title="整理与刮削" description="按顺序完成新建检查、定时同步与任务跟踪；刮削预设和资料来源各自独立管理。">
      <div className="workbench-links">
        <Link className="button" to="/presets"><FileCog size={16} aria-hidden />刮削预设</Link>
        {canManage && <Link className="button" to="/crawlers"><Database size={16} aria-hidden />资料来源</Link>}
      </div>
    </Header>
    {code && <p className="notice">待整理影片：<strong>{code}</strong>。请填写对应的源文件路径。</p>}
    {forbidden ? <State title="权限不足" detail="只有管理员可以维护定时同步。" />
      : <div className="workbench-page">
        <section className="workbench-section" id="workbench-new" aria-labelledby="workbench-new-title">
          <header className="workbench-section-head"><span className="workbench-step" aria-hidden="true">1</span>
            <div><h2 id="workbench-new-title">新建与检查</h2><p>选择源路径与预设，先检查文件判断，再提交扫描。智能增量会保留已有资料。</p></div></header>
          <div className="workbench-form"><OrganizeForm id={id} /></div>
        </section>
        {canManage && <section className="workbench-section" id="workbench-schedule" aria-labelledby="workbench-schedule-title">
          <header className="workbench-section-head"><span className="workbench-step" aria-hidden="true">2</span>
            <div><h2 id="workbench-schedule-title">定时同步</h2><p>用 Cron 定时扫描目录并提交同一套刮削任务；规则可随时启停或立即运行。</p></div></header>
          <ScheduleSync />
        </section>}
        <section className="workbench-section" id="workbench-tasks" aria-labelledby="workbench-tasks-title">
          <header className="workbench-section-head"><span className="workbench-step" aria-hidden="true">{canManage ? 3 : 2}</span>
            <div><h2 id="workbench-tasks-title">任务与进度</h2><p>查看手动、定时和下载联动任务，展开逐张图片进度与失败原因，并直接重试、取消或清理。</p></div></header>
          <ScrapeQueue />
        </section>
      </div>}
  </>;
}
