import { useState } from 'react';
import { Navigate, useParams, useSearchParams } from 'react-router-dom';
import { Modal, State } from '../ui';
import type { ScanSubmission } from '../types';
import { OrganizeForm } from '../organize/OrganizeForm';
import { TaskInspector } from '../organize/TaskInspector';
import { ScheduleSync } from '../features/presets/ScheduleSync';
import { TaskLogPanel } from '../features/scrape/TaskLogPanel';
import { ScrapeQueue } from './Scrape';
import '../features/scrape/scrape.css';
import '../features/scrape/workbench.css';
import '../features/scrape/next-workspace.css';

const adminOnly: Record<string, true> = { automation: true };

export default function Workbench({ canManage = false }: { canManage?: boolean }) {
  const { id } = useParams();
  const [params] = useSearchParams();
  const [submission, setSubmission] = useState<ScanSubmission>();
  const [selected, setSelected] = useState<string>();
  const [detail, setDetail] = useState<{ id: string; scan: boolean }>();
  const requested = params.get('tab');
  const code = params.get('code');
  const forbidden = Boolean(requested && adminOnly[requested] && !canManage);

  if (requested === 'presets') return <Navigate to="/presets" replace />;
  if (requested === 'crawlers') return <Navigate to="/crawlers" replace />;

  function submitted(value: ScanSubmission) {
    setSubmission(value);
    setSelected(undefined);
    requestAnimationFrame(() => document.getElementById('workbench-tasks')?.scrollIntoView({ block: 'start' }));
  }
  function select(id: string) {
    setSelected(id);
    requestAnimationFrame(() => document.getElementById('workbench-task-detail')?.scrollIntoView({ block: 'start' }));
  }

  return <>
    {code && <p className="notice">待整理影片：<strong>{code}</strong>。请填写对应的源文件路径。</p>}
    {forbidden ? <State title="权限不足" detail="只有管理员可以维护定时同步。" />
      : <div className="scrape-workspace">
        <div className="scrape-workspace-left">
          <section className="panel scrape-new-panel" id="workbench-new" aria-labelledby="scrape-new-title">
            <div className="section-heading"><div><h2 id="scrape-new-title">新建刮削</h2><p>选择源路径与预设，直接提交一次后台扫描；提交后留在本页查看进度。</p></div></div>
            <OrganizeForm plain id={id} onSubmitted={submitted} />
          </section>
          {canManage && <section className="scrape-schedule-section" id="workbench-schedule" aria-labelledby="scrape-schedule-title">
            <div className="section-heading"><div><h2 id="scrape-schedule-title">定时同步</h2><p>按 Cron 定时扫描目录，提交同一套刮削任务。</p></div></div>
            <ScheduleSync />
          </section>}
        </div>
        <div className="scrape-workspace-right" id="workbench-tasks">
          <ScrapeQueue inspected={selected} onSelect={select} submission={submission}
            onDetail={(id, scan) => setDetail({ id, scan: Boolean(scan) })} />
          {selected && <TaskLogPanel id={selected} onClose={() => setSelected(undefined)}
            onDetail={(id, scan) => setDetail({ id, scan: Boolean(scan) })} />}
        </div>
      </div>}
    {detail && <Modal title={detail.scan ? '扫描结果' : '影片详情'} className={`task-detail-modal${detail.scan ? ' scan-result-modal' : ''}`}
      onClose={() => setDetail(undefined)}>
      <TaskInspector id={detail.id} onClose={() => setDetail(undefined)} modal />
    </Modal>}
  </>;
}
