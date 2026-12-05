import { useEffect, useState } from 'react';
import { Navigate, useParams, useSearchParams } from 'react-router-dom';
import { State } from '../ui';
import type { ScanSubmission } from '../types';
import { OrganizeForm } from '../organize/OrganizeForm';
import { ScanFeedback } from '../organize/ScanFeedback';
import { TaskInspector } from '../organize/TaskInspector';
import { ScrapeQueue } from './Scrape';
import { ScheduleSync } from '../features/presets/ScheduleSync';
import '../features/scrape/scrape.css';
import '../features/scrape/workbench.css';

const anchors: Record<string, string> = {
  new: 'workbench-new', tasks: 'workbench-tasks', automation: 'workbench-schedule',
};
const adminOnly: Record<string, true> = { automation: true };

export default function Workbench({ canManage = false }: { canManage?: boolean }) {
  const { id } = useParams();
  const [params] = useSearchParams();
  const [submission, setSubmission] = useState<ScanSubmission>();
  const [selected, setSelected] = useState<string>();
  const requested = params.get('tab');
  const code = params.get('code');
  const forbidden = Boolean(requested && adminOnly[requested] && !canManage);
  const target = requested ? anchors[requested] : undefined;

  function submitted(value: ScanSubmission) {
    setSubmission(value);
    const task = value.response.tasks[0];
    if (task && !value.response.stopping) setSelected(task.id);
    requestAnimationFrame(() => document.getElementById('workbench-tasks')?.scrollIntoView({ block: 'start' }));
  }
  function select(id: string) {
    setSelected(id);
    if (window.matchMedia('(max-width: 1199px)').matches) {
      requestAnimationFrame(() => document.getElementById('workbench-task-detail')?.scrollIntoView({ block: 'start' }));
    }
  }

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
    {code && <p className="notice">待整理影片：<strong>{code}</strong>。请填写对应的源文件路径。</p>}
    {forbidden ? <State title="权限不足" detail="只有管理员可以维护定时同步。" />
      : <div className={canManage ? 'workbench-page has-schedule' : 'workbench-page'}>
        <section className="workbench-section" id="workbench-new" aria-labelledby="workbench-new-title">
          <header className="workbench-section-head"><span className="workbench-step" aria-hidden="true">1</span>
            <div><h2 id="workbench-new-title">新建扫描</h2><p>选择源路径与预设，直接提交一次后台扫描；提交后留在本页查看进度。智能增量会保留已有资料。</p></div></header>
          <div className="workbench-form"><OrganizeForm id={id} onSubmitted={submitted} /></div>
        </section>
        {canManage && <section className="workbench-section" id="workbench-schedule" aria-labelledby="workbench-schedule-title">
          <header className="workbench-section-head"><span className="workbench-step" aria-hidden="true">2</span>
            <div><h2 id="workbench-schedule-title">定时同步</h2><p>用 Cron 定时扫描目录并提交同一套刮削任务；规则可随时启停或立即运行。</p></div></header>
          <ScheduleSync />
        </section>}
        <section className="workbench-section" id="workbench-tasks" aria-labelledby="workbench-tasks-title">
          <header className="workbench-section-head"><span className="workbench-step" aria-hidden="true">{canManage ? 3 : 2}</span>
            <div><h2 id="workbench-tasks-title">任务与进度</h2><p>提交的扫描会出现在本次扫描卡片中，列表可原地切换任务详情，查看实时日志、扫描判断与失败原因。</p></div></header>
          <div className={`workbench-tasks-layout${submission ? ' has-feedback' : ''}${selected ? ' has-detail' : ''}`}>
            {submission && <ScanFeedback submission={submission} selected={selected} onSelect={select} />}
            <div className="workbench-task-list"><ScrapeQueue inspected={selected} onSelect={select} /></div>
            {selected && <div className="workbench-task-detail" id="workbench-task-detail">
              <TaskInspector id={selected} onClose={() => setSelected(undefined)} />
            </div>}
          </div>
        </section>
      </div>}
  </>;
}
