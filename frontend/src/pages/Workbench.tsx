import { useEffect } from 'react';
import { useParams, useSearchParams } from 'react-router-dom';
import { Header, State } from '../ui';
import { OrganizeForm } from '../organize/OrganizeForm';
import { ScrapeQueue } from './Scrape';
import { Presets } from '../features/presets/Presets';
import { Crawlers } from '../features/presets/Crawlers';
import { ScheduleSync } from '../features/presets/ScheduleSync';
import '../features/scrape/scrape.css';
import '../features/scrape/workbench.css';

const anchors: Record<string, string> = {
  new: 'workbench-new', tasks: 'workbench-tasks', automation: 'workbench-schedule',
  presets: 'workbench-presets', crawlers: 'workbench-crawlers',
};
const adminOnly: Record<string, true> = { automation: true, crawlers: true };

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

  return <>
    <Header title="整理与刮削" description="按顺序完成新建检查、定时同步与任务跟踪，所有操作在同一页面完成。" />
    {code && <p className="notice">待整理影片：<strong>{code}</strong>。请填写对应的源文件路径。</p>}
    {forbidden ? <State title="权限不足" detail="只有管理员可以维护定时同步和资料来源。" />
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
        <div className="workbench-settings">
          <h2 className="workbench-settings-title">工作台设置</h2>
          <div className="workbench-anchor" id="workbench-presets"><Presets canManage={canManage} /></div>
          {canManage && <div className="workbench-anchor" id="workbench-crawlers"><Crawlers canManage={canManage} /></div>}
        </div>
      </div>}
  </>;
}
