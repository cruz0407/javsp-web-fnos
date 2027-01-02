import { useId, useRef, useState } from 'react';
import { AlertTriangle, Ban, Check, Circle, LoaderCircle, Minus, X } from 'lucide-react';
import type { Task } from '../types';
import { Button } from '../ui';
import {
  workflowCurrent, workflowForTask, workflowNodeAriaLabel, workflowNodeTip, workflowProgressLabel,
  workflowStages, workflowStateLabel, type WorkflowNode, type WorkflowState,
} from './workflow';
import './workflow.css';

const STATE_ICONS: Record<WorkflowState, typeof Circle> = {
  pending: Circle, running: LoaderCircle, done: Check, failed: X, skipped: Minus, cancelled: Ban,
};

function formatTime(value: string) {
  const trimmed = value.trim();
  if (/^\d{4}-\d{2}-\d{2}T/.test(trimmed)) return trimmed.replace('T', ' ').slice(0, 19);
  return trimmed;
}

function NodeButton({ node, controls, onSelect }: {
  node: WorkflowNode; controls?: string; onSelect: () => void;
}) {
  const Icon = STATE_ICONS[node.state];
  const count = workflowProgressLabel(node);
  const percent = (node.frames_total ?? 0) > 0
    ? (node.frames_done ?? 0) / node.frames_total! * 100 : node.progress?.percent ?? 0;
  return <button
    type="button"
    className={`workflow-node is-${node.state}`}
    data-node-id={node.id}
    data-state={node.state}
    aria-current={node.state === 'running' ? 'step' : undefined}
    aria-expanded={Boolean(controls)}
    aria-controls={controls}
    aria-label={workflowNodeAriaLabel(node)}
    title={workflowNodeTip(node)}
    onClick={onSelect}
  >
    <span className="workflow-marker"><Icon className="workflow-node-icon" size={16} aria-hidden /></span>
    <span className="workflow-node-label">{node.label}</span>
    <span className="workflow-node-state">{workflowStateLabel(node.state)}</span>
    {count && <span className="workflow-node-count" aria-hidden>{count}</span>}
    {node.state === 'running' && count && <span className="workflow-node-bar" aria-hidden>
      <span style={{ width: `${Math.max(0, Math.min(100, percent))}%` }} />
    </span>}
    {node.state === 'failed' && node.error && <span className="workflow-node-error">{node.error}</span>}
    {!count && (node.state === 'running' || node.state === 'skipped') && node.detail &&
      <span className="workflow-node-detail">{node.detail}</span>}
  </button>;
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
  const track = useRef<HTMLOListElement>(null);
  const [selectedId, setSelectedId] = useState<string>();
  const workflow = workflowForTask(task);
  if (!workflow) return null;
  const stages = workflowStages(workflow);
  const nodes = workflow.nodes;
  const current = workflowCurrent(workflow);
  const selected = nodes.find(node => node.id === selectedId);
  const taskRetryable = ['failed', 'cancelled'].includes(task.status);
  const renderNode = (node: WorkflowNode) => <NodeButton node={node}
    controls={selectedId === node.id ? inspectorId : undefined}
    onSelect={() => setSelectedId(selectedId === node.id ? undefined : node.id)} />;

  return <section className="task-workflow" aria-labelledby={headingId}
    data-workflow-kind={workflow.kind} data-workflow-current={current?.id || ''}>
    <div className="section-heading task-workflow-head">
      <h3 id={headingId}>任务流程</h3>
      <div role="status">
        <small>{current ? `当前阶段：${current.label}` : `${nodes.length} 个阶段`}</small>
        <span className={`chip workflow-chip is-${current?.state || 'pending'}`}>
          {current ? workflowStateLabel(current.state) : '等待开始'}
        </span>
      </div>
    </div>
    <div className="workflow-scroller">
      <ol ref={track} className="workflow-track" aria-label="任务流程阶段">
        {stages.map(stage => stage.type === 'node'
          ? <li key={stage.node.id} className="workflow-step">{renderNode(stage.node)}</li>
          : <li key={stage.group.id} className="workflow-step workflow-parallel">
            <span className="workflow-group-label" aria-hidden>{stage.group.label}</span>
            <ol className="workflow-branches" aria-label={`${stage.group.label}：${stage.nodes.map(node => node.label).join('、')}`}>
              {stage.nodes.map(node => <li key={node.id}>{renderNode(node)}</li>)}
            </ol>
          </li>)}
      </ol>
    </div>
    {selected && <div className="workflow-inspector" id={inspectorId} role="region" aria-live="polite"
      aria-label={`节点详情：${selected.label}`}>
      <div className="workflow-inspector-head">
        <strong>{selected.label}</strong>
        <span className={`chip workflow-chip is-${selected.state}`}>{workflowStateLabel(selected.state)}</span>
        <Button onClick={() => {
          track.current?.querySelector<HTMLButtonElement>('[aria-expanded="true"]')?.focus();
          setSelectedId(undefined);
        }}>收起</Button>
      </div>
      {selected.detail && <p>{selected.detail}</p>}
      {selected.progress && (selected.progress.total ?? 0) > 0 &&
        <p>进度：{selected.progress.done ?? 0} / {selected.progress.total}（{selected.progress.percent ?? 0}%）</p>}
      {(selected.frames_total ?? 0) > 0 &&
        <p>抽帧：{selected.frames_done ?? 0} / {selected.frames_total} 帧{selected.columns ? ` · ${selected.columns} 列` : ''}</p>}
      {selected.started_at && <p>开始：{formatTime(selected.started_at)}</p>}
      {selected.finished_at && <p>结束：{formatTime(selected.finished_at)}</p>}
      {selected.error && <p className="error-text workflow-inspector-error" role="alert">
        <AlertTriangle size={14} aria-hidden />{selected.error}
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
