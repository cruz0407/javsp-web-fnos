import { useId, useState } from 'react';
import { AlertTriangle, Ban, Check, Circle, LoaderCircle, Minus, X } from 'lucide-react';
import type { Task } from '../types';
import { Button } from '../ui';
import {
  workflowCurrent, workflowForTask, workflowNodeAriaLabel, workflowNodeTip, workflowProgressLabel,
  workflowStages, workflowStateLabel,
  type TaskWorkflow, type WorkflowNode, type WorkflowStage, type WorkflowState,
} from './workflow';
import './workflow.css';

const STATE_ICONS: Record<WorkflowState, typeof Circle> = {
  pending: Circle,
  running: LoaderCircle,
  done: Check,
  failed: X,
  skipped: Minus,
  cancelled: Ban,
};
// AlertTriangle stays imported for the failure summary icon in the inspector.
const FAILURE_ICON = AlertTriangle;

function formatTime(value?: string) {
  if (!value) return '';
  const trimmed = value.trim();
  if (/^\d{4}-\d{2}-\d{2}T/.test(trimmed)) return trimmed.replace('T', ' ').slice(0, 19);
  return trimmed;
}

function reached(state: WorkflowState) {
  return state === 'running' || state === 'done' || state === 'failed' || state === 'cancelled';
}

function NodeButton({ node, selected, onSelect }: {
  node: WorkflowNode; selected: boolean; onSelect: (id: string) => void;
}) {
  const Icon = STATE_ICONS[node.state];
  const progressLabel = workflowProgressLabel(node);
  const progress = node.progress;
  const percent = progress && (progress.total ?? 0) > 0
    ? Math.max(0, Math.min(100, Number(progress.percent ?? 0)))
    : (node.frames_total ?? 0) > 0 ? Math.max(0, Math.min(100, (node.frames_done ?? 0) / node.frames_total! * 100)) : 0;
  return <li className="workflow-node-item">
    <button
      type="button"
      className={`workflow-node is-${node.state}${selected ? ' is-selected' : ''}`}
      data-node-id={node.id}
      data-state={node.state}
      aria-current={node.state === 'running' ? 'step' : undefined}
      aria-expanded={selected}
      aria-label={workflowNodeAriaLabel(node)}
      title={workflowNodeTip(node)}
      onClick={() => onSelect(node.id)}
    >
      <span className="workflow-node-head">
        <Icon className={node.state === 'running' ? 'workflow-node-icon is-spinning' : 'workflow-node-icon'}
          size={15} aria-hidden />
        <span className="workflow-node-label">{node.label}</span>
      </span>
      <span className="workflow-node-state">
        <span className="workflow-node-state-dot" aria-hidden />
        {workflowStateLabel(node.state)}
      </span>
      {node.detail && <span className="workflow-node-detail">{node.detail}</span>}
      {node.state === 'failed' && node.error && <span className="workflow-node-error">{node.error}</span>}
      {percent > 0 && (progress || (node.frames_total ?? 0) > 0) && <span className="workflow-node-bar" aria-hidden>
        <span style={{ width: `${percent}%` }} />
      </span>}
      {progressLabel && (progress || (node.frames_total ?? 0) > 0) && <span className="workflow-node-count" aria-hidden>{progressLabel}</span>}
    </button>
  </li>;
}

function Arrow({ active }: { active: boolean }) {
  return <span className={`workflow-arrow${active ? ' is-active' : ''}`} aria-hidden="true">
    <svg width="26" height="16" viewBox="0 0 26 16">
      <path d="M0 8 H19" />
      <path d="M14 3 L20 8 L14 13" />
    </svg>
  </span>;
}

function ForkJoin({ active, join }: { active: boolean; join?: boolean }) {
  // Percentage vertical coordinates (25/50/75) scale to any branch height so
  // the split/join always lands on the branch card centres.
  const desktop = join
    ? <path d="M0 24 H10 C18 24 18 50 26 50 H34 M0 76 H10 C18 76 18 50 26 50 H34 M28 45 L34 50 L28 55" />
    : <path d="M0 50 H8 M8 50 C16 50 16 24 24 24 H34 M8 50 C16 50 16 76 24 76 H34" />;
  const mobile = join
    ? <path d="M25 0 V2 C25 12 50 7 50 17 V22 M75 0 V2 C75 12 50 7 50 17 V22 M45 17 L50 22 L55 17" />
    : <path d="M50 0 V5 M50 5 C50 15 25 10 25 20 V22 M50 5 C50 15 75 10 75 20 V22" />;
  return <>
    <span className={`workflow-split is-desktop${active ? ' is-active' : ''}`} aria-hidden="true">
      <svg preserveAspectRatio="none" viewBox="0 0 34 100">{desktop}</svg>
    </span>
    <span className={`workflow-split is-mobile${active ? ' is-active' : ''}`} aria-hidden="true">
      <svg preserveAspectRatio="none" viewBox="0 0 100 22">{mobile}</svg>
    </span>
  </>;
}

function ParallelStage({ stage, selectedId, onSelect }: {
  stage: Extract<WorkflowStage, { type: 'parallel' }>; selectedId?: string; onSelect: (id: string) => void;
}) {
  const started = stage.nodes.some(node => reached(node.state));
  const settled = stage.nodes.some(node => node.state === 'done' || node.state === 'failed');
  return <div className="workflow-parallel">
    <ForkJoin active={started} />
    <ol className="workflow-branches" aria-label={`${stage.group.label}：${stage.nodes.map(node => node.label).join('、')}`}>
      {stage.nodes.map(node =>
        <NodeButton key={node.id} node={node} selected={selectedId === node.id} onSelect={onSelect} />)}
    </ol>
    <ForkJoin active={settled} join />
  </div>;
}

export function TaskWorkflow({ task, onRetryImages, retryImagesBusy = false, onRetryTask, retryTaskBusy = false }: {
  task: Task;
  onRetryImages?: () => void;
  retryImagesBusy?: boolean;
  onRetryTask?: () => void;
  retryTaskBusy?: boolean;
}) {
  const headingId = useId();
  const inspectorId = useId();
  const [selectedId, setSelectedId] = useState<string>();
  const workflow: TaskWorkflow | null = workflowForTask(task);
  if (!workflow) return null;
  const stages = workflowStages(workflow);
  const nodes = workflow.nodes;
  const current = workflowCurrent(workflow);
  const selected = selectedId ? nodes.find(node => node.id === selectedId) : undefined;
  const select = (id: string) => setSelectedId(value => value === id ? undefined : id);
  const taskRetryable = ['failed', 'cancelled'].includes(task.status);

  return <section className="task-workflow" aria-labelledby={headingId}
    data-workflow-kind={workflow.kind} data-workflow-current={current?.id || ''}>
    <div className="section-heading task-workflow-head">
      <div>
        <h3 id={headingId}>任务流程</h3>
        <small role="status">{current
          ? `当前阶段：${current.label} · ${workflowStateLabel(current.state)}`
          : `${nodes.length} 个阶段`}</small>
      </div>
      <span className={`chip workflow-chip is-${current?.state || 'pending'}`}>
        {current ? workflowStateLabel(current.state) : '等待开始'}
      </span>
    </div>
    <div className="workflow-scroller">
      <ol className="workflow-track" aria-label="任务流程阶段">
        {stages.map((stage, index) => {
          if (stage.type === 'node') {
            const focus = stage.node.state === 'running' || stage.node.state === 'failed' || stage.node.state === 'cancelled'
              || stage.node.state === 'done';
            return <li key={stage.node.id} className="workflow-step">
              {index > 0 && <Arrow active={focus} />}
              <NodeButton node={stage.node} selected={selectedId === stage.node.id} onSelect={select} />
            </li>;
          }
          const nextSettled = stage.nodes.some(node => reached(node.state));
          return <li key={stage.group.id} className="workflow-step is-parallel">
            {index > 0 && <Arrow active={nextSettled} />}
            <ParallelStage stage={stage} selectedId={selectedId} onSelect={select} />
          </li>;
        })}
      </ol>
    </div>
    {selected && <div className="workflow-inspector" id={inspectorId} role="region" aria-live="polite"
      aria-label={`节点详情：${selected.label}`}>
      <div className="workflow-inspector-head">
        <strong>{selected.label}</strong>
        <span className={`chip workflow-chip is-${selected.state}`}>{workflowStateLabel(selected.state)}</span>
        <Button onClick={() => setSelectedId(undefined)}>收起</Button>
      </div>
      {selected.detail && <p>{selected.detail}</p>}
      {selected.progress && (selected.progress.total ?? 0) > 0 &&
        <p>进度：{selected.progress.done ?? 0} / {selected.progress.total}（{selected.progress.percent ?? 0}%）</p>}
      {(selected.frames_total ?? 0) > 0 &&
        <p>抽帧：{selected.frames_done ?? 0} / {selected.frames_total} 帧{selected.columns ? ` · ${selected.columns} 列` : ''}</p>}
      {selected.started_at && <p>开始：{formatTime(selected.started_at)}</p>}
      {selected.finished_at && <p>结束：{formatTime(selected.finished_at)}</p>}
      {selected.error && <p className="error-text workflow-inspector-error" role="alert">
        <FAILURE_ICON size={14} aria-hidden />{selected.error}
      </p>}
      {!!selected.errors?.length && selected.errors.length > 1 && <ul className="workflow-inspector-errors">
        {selected.errors.slice(1).map((text, index) => <li key={`${text}-${index}`}>{text}</li>)}
      </ul>}
      <div className="workflow-inspector-actions">
        {selected.state === 'failed' && selected.id === 'images' && selected.retryable && onRetryImages &&
          <Button disabled={retryImagesBusy} onClick={onRetryImages}>
            {retryImagesBusy ? '正在重试图片…' : '重试失败图片'}
          </Button>}
        {selected.state === 'failed' && selected.id !== 'images' && selected.retryable && onRetryTask && taskRetryable &&
          <Button disabled={retryTaskBusy} onClick={onRetryTask}>
            {retryTaskBusy ? '正在提交重试…' : '重试任务'}
          </Button>}
        {selected.state === 'failed' && selected.id === 'preview' &&
          <p className="film-note">可在下方“影片预览”中重新生成预览。</p>}
      </div>
    </div>}
  </section>;
}
