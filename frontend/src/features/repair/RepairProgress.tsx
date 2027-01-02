import type { ReactNode } from 'react';
import { progressLabel, progressSegments, type RepairJob } from '../../video-repair';

/** 359: one segmented total progress bar for the current repair job. */
export function RepairProgress({ job, meta }: { job: RepairJob; meta?: ReactNode }) {
  const view = progressSegments(job);
  const summaryLabel = view.unmeasured ? '清理备份中' : `分段总进度：${progressLabel(job)}`;
  return <div className="repair-progress" data-progress-stage={job.stage || 'none'} data-progress-unmeasured={view.unmeasured ? 'true' : undefined}>
    <div className="repair-progress-labels">
      <span>{progressLabel(job)}</span>
      {meta}
    </div>
    <div className="repair-progress-segments" role="group" tabIndex={0} aria-label={summaryLabel}>
      {view.segments.map(segment => <span
        key={segment.stage}
        className={`repair-progress-segment is-${segment.state}`}
        role="progressbar"
        aria-label={segment.ariaLabel}
        title={segment.title}
        aria-valuemin={0}
        aria-valuemax={100}
        aria-valuenow={segment.ariaValueNow ?? undefined}
        aria-busy={segment.unmeasured || undefined}
        data-stage={segment.stage}
        data-state={segment.state}
        data-unmeasured={segment.unmeasured ? 'true' : undefined}
        style={{ flexGrow: segment.weight }}
      >
        <span
          className="repair-progress-segment-fill"
          style={segment.fillPct == null ? undefined : { width: `${segment.fillPct}%` }}
        />
      </span>)}
    </div>
    <details className="repair-progress-more">
      <summary>各阶段 {view.completed}/{view.total}</summary>
      <ol className="repair-progress-stages" aria-label="各阶段进度">
        {view.segments.map(segment => <li
          key={segment.stage}
          className={`is-${segment.state}`}
          title={segment.title}
          aria-label={segment.ariaLabel}
        >
          <span className="repair-progress-stage-name">{segment.label}</span>
          <span className="repair-progress-stage-state">{segment.stateText}</span>
        </li>)}
      </ol>
    </details>
  </div>;
}
