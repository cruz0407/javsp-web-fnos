import { useEffect, useState } from 'react';
import { Navigate, useLocation, useNavigate, useParams, useSearchParams } from 'react-router-dom';
import { State } from '../ui';
import type { ScanSubmission } from '../types';
import { OrganizeForm } from '../organize/OrganizeForm';
import { ScheduleSync } from '../features/presets/ScheduleSync';
import { workbenchSnapshot } from '../features/scrape/model';
import { ScrapeQueue } from './Scrape';
import HealthPage from './Health';
import '../features/scrape/scrape.css';
import '../features/scrape/workbench.css';
import '../features/scrape/next-workspace.css';

const adminOnly: Record<string, true> = { automation: true };

export default function Workbench({ canManage = false }: { canManage?: boolean }) {
  const { id } = useParams();
  const [params] = useSearchParams();
  const location = useLocation();
  const navigate = useNavigate();
  const [submission, setSubmission] = useState<ScanSubmission>();
  const [restore] = useState(() => workbenchSnapshot((location.state as { restoreWorkbench?: unknown } | null)?.restoreWorkbench));
  const requested = params.get('tab');
  const code = params.get('code');
  const forbidden = Boolean(requested && adminOnly[requested] && !canManage);

  useEffect(() => {
    if (!restore) return;
    navigate(`${location.pathname}${location.search}`, { replace: true, state: null });
  }, []);

  if (requested === 'health') return <HealthPage canManage={canManage} />;
  if (requested === 'presets') return <Navigate to="/presets" replace />;
  if (requested === 'crawlers') return <Navigate to="/crawlers" replace />;

  function submitted(value: ScanSubmission) {
    setSubmission(value);
    requestAnimationFrame(() => document.getElementById('workbench-tasks')?.scrollIntoView({ block: 'start' }));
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
          <ScrapeQueue submission={submission} restore={restore} />
        </div>
      </div>}
  </>;
}
