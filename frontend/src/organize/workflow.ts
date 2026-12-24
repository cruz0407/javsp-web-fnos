import type { Task } from '../types';

// Structured primary-task workflow shared with go/internal/tasks/workflow.go.
// The backend returns this projection on the task detail payload; records or
// fixture servers without it degrade to the same mapping derived from the
// structured progress fields already in the payload (never log parsing).

export type WorkflowState = 'pending' | 'running' | 'done' | 'failed' | 'skipped' | 'cancelled';
export type WorkflowProgress = { done?: number; total?: number; percent?: number };

export type WorkflowNode = {
  id: string;
  label: string;
  state: WorkflowState;
  group?: string;
  detail?: string;
  error?: string;
  errors?: string[];
  retryable?: boolean;
  started_at?: string;
  finished_at?: string;
  progress?: WorkflowProgress;
  frames_done?: number;
  frames_total?: number;
  columns?: number;
};

export type WorkflowGroup = { id: string; label: string; nodes: string[] };

export type TaskWorkflow = {
  version?: number;
  kind: string;
  current?: string;
  nodes: WorkflowNode[];
  groups?: WorkflowGroup[];
};

export type WorkflowStage =
  | { type: 'node'; node: WorkflowNode }
  | { type: 'parallel'; group: WorkflowGroup; nodes: WorkflowNode[] };

export const WORKFLOW_STATE_LABELS: Record<WorkflowState, string> = {
  pending: '未开始', running: '进行中', done: '已完成', failed: '失败', skipped: '已跳过', cancelled: '已取消',
};

const WORKFLOW_STATES = new Set<WorkflowState>(['pending', 'running', 'done', 'failed', 'skipped', 'cancelled']);
const MEDIA_GROUP = 'media';

export const workflowStateLabel = (state: WorkflowState) => WORKFLOW_STATE_LABELS[state] || '未开始';

const isRecord = (value: unknown): value is Record<string, unknown> =>
  typeof value === 'object' && value !== null && !Array.isArray(value);

const text = (value: unknown): string =>
  typeof value === 'string' ? value.trim() : typeof value === 'number' ? String(value) : '';

const whole = (value: unknown): number => {
  const parsed = typeof value === 'number' ? value : Number(value);
  return Number.isFinite(parsed) ? Math.trunc(parsed) : 0;
};

const percentOf = (done: number, total: number) => total > 0 ? Math.round(done / total * 100) : 0;

const strings = (value: unknown): string[] =>
  Array.isArray(value) ? value.map(item => text(item)).filter(Boolean) : [];

function normalizeNode(raw: unknown): WorkflowNode | null {
  if (!isRecord(raw)) return null;
  const id = text(raw.id);
  const label = text(raw.label);
  if (!id || !label) return null;
  const rawState = text(raw.state) as WorkflowState;
  const state = WORKFLOW_STATES.has(rawState) ? rawState : 'pending';
  const node: WorkflowNode = { id, label, state };
  if (text(raw.group)) node.group = text(raw.group);
  if (text(raw.detail)) node.detail = text(raw.detail);
  if (text(raw.error)) node.error = text(raw.error);
  if (Array.isArray(raw.errors)) node.errors = strings(raw.errors);
  if (raw.retryable === true) node.retryable = true;
  if (text(raw.started_at)) node.started_at = text(raw.started_at);
  if (text(raw.finished_at)) node.finished_at = text(raw.finished_at);
  if (isRecord(raw.progress)) {
    node.progress = {
      done: whole(raw.progress.done), total: whole(raw.progress.total), percent: whole(raw.progress.percent),
    };
  }
  if (typeof raw.frames_done === 'number') node.frames_done = whole(raw.frames_done);
  if (typeof raw.frames_total === 'number') node.frames_total = whole(raw.frames_total);
  if (typeof raw.columns === 'number') node.columns = whole(raw.columns);
  return node;
}

/** validate the backend projection; malformed payloads return null so the caller can derive. */
export function normalizeWorkflow(raw: unknown): TaskWorkflow | null {
  if (!isRecord(raw)) return null;
  if (!Array.isArray(raw.nodes)) return null;
  const nodes = raw.nodes.map(normalizeNode).filter((node): node is WorkflowNode => node !== null);
  if (!nodes.length) return null;
  const workflow: TaskWorkflow = { kind: text(raw.kind) || 'scrape', nodes };
  if (typeof raw.version === 'number') workflow.version = whole(raw.version);
  if (text(raw.current)) workflow.current = text(raw.current);
  if (Array.isArray(raw.groups)) {
    const known = new Set(nodes.map(node => node.id));
    const groups: WorkflowGroup[] = [];
    for (const entry of raw.groups) {
      if (!isRecord(entry)) continue;
      const id = text(entry.id);
      const members = strings(entry.nodes).filter(member => known.has(member));
      if (!id || members.length < 2) continue;
      groups.push({ id, label: text(entry.label) || '并行处理', nodes: members });
    }
    if (groups.length) workflow.groups = groups;
  }
  return workflow;
}

export function workflowNodeAriaLabel(node: WorkflowNode): string {
  const parts = [`${node.label}：${workflowStateLabel(node.state)}`];
  if (node.detail) parts.push(node.detail);
  if (node.state === 'failed' && node.error) parts.push(`错误：${node.error}`);
  if (node.progress && (node.progress.total ?? 0) > 0) parts.push(`${node.progress.done ?? 0}/${node.progress.total}`);
  if ((node.frames_total ?? 0) > 0) parts.push(`抽帧 ${node.frames_done ?? 0}/${node.frames_total}`);
  return parts.join('，');
}

export function workflowNodeTip(node: WorkflowNode): string {
  const lines = [`${node.label} · ${workflowStateLabel(node.state)}`];
  if (node.detail) lines.push(node.detail);
  if (node.state === 'failed' && node.error) lines.push(`错误：${node.error}`);
  if (node.progress && (node.progress.total ?? 0) > 0) {
    lines.push(`进度 ${node.progress.done ?? 0}/${node.progress.total}（${node.progress.percent ?? 0}%）`);
  }
  if ((node.frames_total ?? 0) > 0) {
    lines.push(`抽帧 ${node.frames_done ?? 0}/${node.frames_total}${node.columns ? ` · ${node.columns} 列` : ''}`);
  }
  if (node.started_at) lines.push(`开始 ${node.started_at}`);
  if (node.finished_at) lines.push(`结束 ${node.finished_at}`);
  return lines.join('\n');
}

export function workflowCurrent(workflow: TaskWorkflow): WorkflowNode | undefined {
  if (workflow.current) {
    const chosen = workflow.nodes.find(node => node.id === workflow.current);
    if (chosen) return chosen;
  }
  return workflow.nodes.find(node => node.state === 'running')
    ?? workflow.nodes.find(node => node.state === 'failed' || node.state === 'cancelled')
    ?? [...workflow.nodes].reverse().find(node => node.state === 'done');
}

/** collapse nodes into render stages; a group renders as one parallel split/join block. */
export function workflowStages(workflow: TaskWorkflow): WorkflowStage[] {
  const byId = new Map(workflow.nodes.map(node => [node.id, node]));
  const groups = new Map<string, WorkflowGroup>();
  for (const group of workflow.groups ?? []) {
    const members = group.nodes.map(id => byId.get(id)).filter((node): node is WorkflowNode => Boolean(node));
    if (members.length >= 2) groups.set(group.id, { ...group, nodes: members.map(node => node.id) });
  }
  // A node may carry group without an explicit groups entry (older projection).
  for (const node of workflow.nodes) {
    if (!node.group || groups.has(node.group)) continue;
    const members = workflow.nodes.filter(item => item.group === node.group).map(item => item.id);
    if (members.length >= 2) groups.set(node.group, { id: node.group, label: '并行处理', nodes: members });
  }
  const stages: WorkflowStage[] = [];
  const rendered = new Set<string>();
  for (const node of workflow.nodes) {
    if (rendered.has(node.id)) continue;
    const group = node.group ? groups.get(node.group) : undefined;
    if (group) {
      const members = group.nodes.map(id => byId.get(id)).filter((item): item is WorkflowNode => Boolean(item));
      members.forEach(member => rendered.add(member.id));
      if (members.length >= 2) {
        stages.push({ type: 'parallel', group, nodes: members });
        continue;
      }
    }
    rendered.add(node.id);
    stages.push({ type: 'node', node });
  }
  return stages;
}

export function workflowProgressLabel(node: WorkflowNode): string {
  if ((node.frames_total ?? 0) > 0) return `${node.frames_done ?? 0}/${node.frames_total} 帧`;
  const progress = node.progress;
  if (progress && (progress.total ?? 0) > 0) return `${progress.done ?? 0}/${progress.total}`;
  return '';
}

type AnyRecord = Record<string, unknown>;

const map = (value: unknown): AnyRecord => isRecord(value) ? value as AnyRecord : {};
const num = (value: unknown): number => whole(value);
const flag = (value: unknown): boolean => value === true || value === 'true' || value === 1;

type Evidence = {
  task: Task;
  taskType: string;
  status: string;
  error: string;
  metadata: AnyRecord;
  crawlers: AnyRecord;
  stages: AnyRecord;
  images: AnyRecord;
  copy: AnyRecord;
  subtitles: AnyRecord;
  output: AnyRecord;
  organizer: AnyRecord;
  actor: AnyRecord;
  imageSources: AnyRecord;
  nfoStatus: string;
  previewStatus: string;
  previewStage: string;
  previewError: string;
  framesDone: number;
  framesTotal: number;
  columns: number;
  hasPreviewGap: boolean;
  previewGap: boolean;
  includePreview: boolean;
  imageRetryAvailable: boolean;
  startedAt: string;
  finishedAt: string;
};

function collectEvidence(task: Task): Evidence {
  const progress = map(task.progress);
  const hasPreviewGap = Object.prototype.hasOwnProperty.call(task, 'preview_gap');
  const previewStatus = text(task.preview_status);
  const evidence: Evidence = {
    task,
    taskType: text(task.task_type) || 'scrape',
    status: task.status === 'pending' ? 'queued' : task.status,
    error: text(task.error),
    metadata: map(progress.metadata),
    crawlers: map(progress.crawlers),
    stages: map(progress.stages),
    images: map(progress.images),
    copy: map(progress.copy),
    subtitles: map(progress.subtitles),
    output: map(progress.output),
    organizer: map(task.file_organizer),
    actor: map(task.actor_backfill),
    imageSources: map(progress.image_sources),
    nfoStatus: text(task.nfo_status),
    previewStatus,
    previewStage: text(task.preview_stage),
    previewError: text(task.preview_error),
    framesDone: num(task.frames_done),
    framesTotal: num(task.frames_total),
    columns: num(task.preview_columns) || 4,
    hasPreviewGap,
    previewGap: flag(task.preview_gap),
    includePreview: false,
    imageRetryAvailable: flag(task.image_retry_available),
    startedAt: text(task.started_at),
    finishedAt: text(task.finished_at),
  };
  evidence.includePreview = hasPreviewGap || (previewStatus !== '' && previewStatus !== 'missing');
  return evidence;
}

function stageOf(ev: Evidence, name: string): { done: number; total: number; percent: number; ok: boolean } {
  const stage = map(ev.stages[name]);
  const done = num(stage.done), total = num(stage.total), percent = num(stage.percent);
  return { done, total, percent, ok: total > 0 || done > 0 || percent > 0 };
}

function crawlerCounts(ev: Evidence): { entries: number; done: number; active: number } {
  let done = 0, active = 0;
  const entries = Object.values(ev.crawlers);
  for (const raw of entries) {
    const label = text(raw);
    if (label === '完成') done += 1;
    else if (label.startsWith('抓取中') || label.startsWith('重试')) active += 1;
  }
  return { entries: entries.length, done, active };
}

function metadataDone(ev: Evidence): boolean {
  if (text(ev.metadata.title)) return true;
  const summary = stageOf(ev, 'summary');
  if (summary.ok && summary.total > 0) return summary.done >= summary.total;
  const crawlers = crawlerCounts(ev);
  return crawlers.entries > 0 && crawlers.active === 0 && crawlers.done > 0;
}

function imagesErrors(ev: Evidence): string[] {
  const list = Array.isArray(ev.images.errors) ? ev.images.errors : [];
  const out: string[] = [];
  for (const raw of list) {
    const entry = map(raw);
    const message = text(entry.error);
    if (!message) continue;
    const kind = text(entry.kind);
    const current = num(entry.current);
    if (kind === 'cover') out.push(`封面：${message}`);
    else if (kind === 'fanart' && current > 0) out.push(`剧照 ${current}：${message}`);
    else out.push(message);
  }
  return out;
}

function imagesEvidence(ev: Evidence): boolean {
  const coverStatus = text(ev.images.cover_status);
  if (coverStatus && coverStatus !== 'pending') return true;
  if (num(ev.images.cover_done) > 0 || num(ev.images.fanart_total) > 0 || num(ev.images.fanart_done) > 0) return true;
  if (flag(ev.images.failed) || imagesErrors(ev).length) return true;
  if (stageOf(ev, 'images').ok) return true;
  return strings(ev.imageSources.cover_urls).length > 0 || strings(ev.imageSources.preview_pics).length > 0;
}

function imagesFailed(ev: Evidence): boolean {
  return flag(ev.images.failed) || text(ev.images.cover_status) === 'failed'
    || text(ev.images.fanart_status) === 'failed' || imagesErrors(ev).length > 0;
}

function outputEvidence(ev: Evidence): boolean {
  if (text(ev.output.save_dir) || text(ev.output.fanart_file) || text(ev.output.poster_file)) return true;
  if (strings(ev.organizer.organized_files).length || strings(ev.organizer.generated_files).length
    || strings(ev.organizer.original_files).length) return true;
  return ev.nfoStatus === 'present';
}

function identifyEvidence(ev: Evidence): boolean {
  if (text(ev.metadata.dvdid) || text(ev.metadata.title) || Object.keys(ev.crawlers).length) return true;
  if (stageOf(ev, 'concurrent').ok) return true;
  return imagesEvidence(ev) || outputEvidence(ev);
}

function subtitlesEvidence(ev: Evidence): boolean {
  return Boolean(text(ev.subtitles.status) || strings(ev.subtitles.messages).length);
}

const SCRAPE_IMAGE_LABELS: Record<string, string> = {
  completed: '已完成', done: '已完成', success: '已完成', downloading: '下载中', running: '下载中',
  failed: '失败', skipped: '已跳过', duplicate: '重复', pending: '等待',
};

function imagesNode(ev: Evidence): WorkflowNode {
  const errors = imagesErrors(ev);
  const failed = imagesFailed(ev);
  const coverStatus = text(ev.images.cover_status);
  const fanartDone = num(ev.images.fanart_done);
  const fanartTotal = num(ev.images.fanart_total);
  const stage = stageOf(ev, 'images');
  const coverDone = ['completed', 'duplicate', 'skipped'].includes(coverStatus) || num(ev.images.cover_done) >= 1;
  let countsDone = stage.ok && stage.total > 0 && stage.done >= stage.total;
  if (!countsDone && fanartTotal > 0 && fanartDone >= fanartTotal && coverDone) countsDone = true;
  if (!countsDone && fanartTotal === 0 && coverDone && coverStatus !== '') countsDone = true;
  const evidence = imagesEvidence(ev);
  const parts: string[] = [];
  if (coverStatus && coverStatus !== 'pending') parts.push(`封面${SCRAPE_IMAGE_LABELS[coverStatus] || coverStatus}`);
  if (fanartTotal > 0 || fanartDone > 0) parts.push(`剧照 ${fanartDone}/${fanartTotal}`);
  let detail = parts.join(' · ');

  let state: WorkflowState = 'pending';
  switch (ev.status) {
    case 'queued': state = 'pending'; break;
    case 'running':
      if (failed) state = 'failed';
      else if (countsDone) state = 'done';
      else if (evidence || metadataDone(ev) || identifyEvidence(ev)) state = 'running';
      break;
    case 'succeeded': state = failed ? 'failed' : 'done'; break;
    case 'failed':
      if (failed) state = 'failed';
      else if (countsDone) state = 'done';
      break;
    case 'cancelled':
      if (failed) state = 'failed';
      else if (countsDone) state = 'done';
      else if (evidence) state = 'cancelled';
      break;
  }

  let progress: WorkflowProgress | undefined;
  if (stage.ok && stage.total > 0) progress = { done: stage.done, total: stage.total, percent: stage.percent };
  else {
    let done = 0, total = 0;
    if (coverDone || (coverStatus !== '' && coverStatus !== 'pending')) { total += 1; if (coverDone) done += 1; }
    if (fanartTotal > 0) { total += fanartTotal; done += fanartDone; }
    if (total > 0) progress = { done, total, percent: percentOf(done, total) };
  }
  const node: WorkflowNode = {
    id: 'images', label: '图片下载', state, detail,
    ...(progress ? { progress } : {}),
    ...(failed && ev.imageRetryAvailable ? { retryable: true } : {}),
  };
  if (failed) {
    node.error = errors[0] || '图片下载失败';
    if (errors.length) node.errors = errors;
    if (!detail) node.detail = '封面或剧照下载失败';
  }
  return node;
}

function previewNode(ev: Evidence): WorkflowNode {
  const node: WorkflowNode = { id: 'preview', label: '预览抽帧', state: 'pending' };
  if (ev.framesTotal > 0 || ev.framesDone > 0) {
    node.frames_done = ev.framesDone;
    node.frames_total = ev.framesTotal;
    node.columns = ev.columns;
  }
  const ps = ev.previewStatus;
  const stage = ev.previewStage;
  if (ev.status === 'cancelled' && ps === 'running') {
    node.state = 'cancelled'; node.detail = '任务已取消，抽帧已停止';
  } else if (ev.status === 'cancelled' && (ps === 'pending' || ps === 'queued')) {
    node.state = 'skipped'; node.detail = '任务已取消，未执行预览';
  } else if (['done', 'completed', 'ready', 'succeeded'].includes(ps)) {
    node.state = 'done';
    node.detail = ev.framesTotal > 0 ? `${ev.framesTotal} 帧 · ${ev.columns} 列` : '预览图已生成';
  } else if (ps === 'failed' || ps === 'error') {
    node.state = 'failed'; node.detail = '预览抽帧失败';
    node.error = ev.previewError || '预览图生成失败';
    node.retryable = true;
  } else if (ps === 'running') {
    node.state = 'running';
    node.detail = stage === 'probe' ? '正在探测视频信息'
      : ev.framesTotal > 0 ? `抽帧中 ${ev.framesDone}/${ev.framesTotal} 帧` : '正在生成预览拼图';
  } else if (ps === 'pending' || ps === 'queued') {
    node.state = 'pending';
    node.detail = ev.status === 'running' ? '排队等待抽帧' : '等待抽帧';
  } else if (ev.status === 'queued' || ev.status === 'running') {
    node.state = 'pending'; node.detail = '等待抽帧';
  } else if (ev.status === 'failed') {
    node.state = 'skipped'; node.detail = '任务失败，未执行预览';
  } else if (ev.status === 'cancelled') {
    node.state = 'skipped'; node.detail = '任务已取消，未执行预览';
  } else {
    node.state = 'skipped';
    node.detail = ev.hasPreviewGap && !ev.previewGap ? '预览图已存在，无需生成' : '未记录预览生成';
  }
  return node;
}

function currentOf(nodes: WorkflowNode[]): string {
  return nodes.find(node => node.state === 'running')?.id
    ?? nodes.find(node => node.state === 'failed' || node.state === 'cancelled')?.id
    ?? [...nodes].reverse().find(node => node.state === 'done')?.id
    ?? '';
}

function legacyScrapeWorkflow(ev: Evidence): TaskWorkflow {
  const identify: WorkflowNode = { id: 'identify', label: '识别影片', state: 'pending', detail: '等待开始' };
  if (ev.startedAt) identify.started_at = ev.startedAt;
  const process: WorkflowNode = { id: 'process', label: '处理影片', state: 'pending' };
  const complete: WorkflowNode = { id: 'complete', label: '完成', state: 'pending' };
  if (ev.finishedAt) complete.finished_at = ev.finishedAt;
  switch (ev.status) {
    case 'queued': break;
    case 'running':
      identify.state = 'done'; identify.detail = '任务已开始';
      process.state = 'running'; process.detail = '正在处理影片';
      break;
    case 'succeeded':
      identify.state = 'done'; identify.detail = '任务已开始';
      process.state = 'done'; process.detail = '影片处理完成';
      complete.state = 'done'; complete.detail = '已写入影片库';
      break;
    case 'failed':
      identify.state = 'done'; identify.detail = '任务已开始';
      process.state = 'failed'; process.detail = '影片处理失败';
      process.error = ev.error || '影片处理失败';
      process.retryable = true;
      break;
    case 'cancelled':
      identify.state = 'done'; identify.detail = '任务已开始';
      process.state = 'cancelled'; process.detail = '任务已取消';
      break;
  }
  const nodes = [identify, process, complete];
  return { kind: 'legacy', nodes, current: currentOf(nodes) };
}

function scrapeWorkflow(ev: Evidence): TaskWorkflow {
  const hasEvidence = identifyEvidence(ev) || imagesEvidence(ev) || outputEvidence(ev) || subtitlesEvidence(ev)
    || (text(ev.copy.status) !== '' && text(ev.copy.status) !== 'disabled')
    || strings(ev.copy.attempts).length > 0;
  if (!hasEvidence) return legacyScrapeWorkflow(ev);

  const identify: WorkflowNode = { id: 'identify', label: '识别影片', state: 'pending', detail: '开始处理影片' };
  if (ev.startedAt) identify.started_at = ev.startedAt;
  if (text(ev.metadata.dvdid)) identify.detail = `已识别番号 ${text(ev.metadata.dvdid)}`;
  if (ev.status === 'queued') { identify.detail = '等待开始'; }
  else if (ev.status === 'running') {
    if (identifyEvidence(ev)) identify.state = 'done';
    else { identify.state = 'running'; identify.detail = '正在识别影片'; }
  } else if (ev.status === 'failed') {
    if (identifyEvidence(ev) || ev.startedAt) identify.state = 'done';
    else {
      identify.state = 'failed'; identify.detail = '无法开始处理影片';
      identify.error = ev.error; identify.retryable = true;
    }
  } else identify.state = 'done';

  const crawlers = crawlerCounts(ev);
  const metaDone = metadataDone(ev);
  const summary = stageOf(ev, 'summary');
  const concurrent = stageOf(ev, 'concurrent');
  const metadata: WorkflowNode = { id: 'metadata', label: '元数据抓取', state: 'pending' };
  if (ev.status === 'queued') metadata.detail = '等待抓取元数据';
  else if (ev.status === 'running') {
    if (metaDone) metadata.state = 'done';
    else if (crawlers.entries > 0 || concurrent.ok || summary.ok) metadata.state = 'running';
  } else if (ev.status === 'succeeded') metadata.state = 'done';
  else if (ev.status === 'failed') {
    if (metaDone) metadata.state = 'done';
    else if (identify.state !== 'failed') {
      metadata.state = 'failed';
      metadata.error = ev.error || '元数据抓取失败';
      metadata.retryable = true;
    }
  } else if (ev.status === 'cancelled') {
    if (metaDone) metadata.state = 'done';
    else if (crawlers.entries > 0 || concurrent.ok || summary.ok) {
      metadata.state = 'cancelled'; metadata.detail = '任务已取消，停止抓取';
    }
  }
  if (metadata.state !== 'failed' && metadata.state !== 'pending') {
    if (crawlers.entries > 0 && crawlers.done > 0) metadata.detail = `${crawlers.entries} 个来源 · ${crawlers.done} 完成`;
    else if (crawlers.entries > 0) metadata.detail = `${crawlers.entries} 个来源`;
    else if (metadata.state === 'done' && text(ev.metadata.title)) metadata.detail = '影片资料已汇总';
    else if (metadata.state === 'running') metadata.detail = '正在抓取并汇总影片资料';
  }
  if (summary.ok && summary.total > 0) metadata.progress = { done: summary.done, total: summary.total, percent: summary.percent };
  else if (concurrent.ok && concurrent.total > 0) metadata.progress = { done: concurrent.done, total: concurrent.total, percent: concurrent.percent };
  else if (crawlers.entries > 0) metadata.progress = { done: crawlers.done, total: crawlers.entries, percent: percentOf(crawlers.done, crawlers.entries) };

  const images = imagesNode(ev);
  const preview = previewNode(ev);
  if (ev.includePreview) { images.group = MEDIA_GROUP; preview.group = MEDIA_GROUP; }

  const organize: WorkflowNode = { id: 'organize', label: '整理输出', state: 'pending' };
  const output = outputEvidence(ev);
  const imagesSettled = ['done', 'skipped', 'failed'].includes(images.state);
  const previewSettled = !ev.includePreview || ['done', 'skipped'].includes(preview.state);
  const parts: string[] = [];
  if (text(ev.output.save_dir)) parts.push('输出目录已确认');
  if (strings(ev.organizer.organized_files).length || strings(ev.organizer.generated_files).length) parts.push('文件整理完成');
  if (ev.nfoStatus === 'present') parts.push('NFO 已写入');
  if (subtitlesEvidence(ev)) {
    const status = text(ev.subtitles.status);
    parts.push(status === 'running' ? '字幕处理中' : status === 'disabled' ? '字幕未启用' : '字幕已处理');
  }
  if (parts.length) organize.detail = parts.join(' · ');
  if (ev.status === 'running') {
    if (output && imagesSettled && previewSettled) {
      organize.state = 'running';
      if (!organize.detail) organize.detail = '正在收尾整理输出';
    }
  } else if (ev.status === 'succeeded') {
    organize.state = 'done';
    if (!organize.detail) organize.detail = '整理输出完成';
  } else if (ev.status === 'failed') {
    if (metadata.state !== 'failed' && identify.state !== 'failed' && !(images.state === 'failed' && !output)) {
      organize.state = 'failed';
      organize.error = ev.error || '整理输出失败';
      organize.retryable = true;
    }
  } else if (ev.status === 'cancelled') {
    if (output && imagesSettled) { organize.state = 'cancelled'; organize.detail = '任务已取消，整理输出已停止'; }
  }

  const complete: WorkflowNode = { id: 'complete', label: '完成入库', state: 'pending' };
  if (ev.finishedAt) complete.finished_at = ev.finishedAt;
  if (ev.status === 'succeeded') { complete.state = 'done'; complete.detail = '已写入影片库'; }

  const nodes = [identify, metadata, images, ...(ev.includePreview ? [preview] : []), organize, complete];
  const workflow: TaskWorkflow = { kind: 'scrape', nodes };
  if (ev.includePreview) {
    workflow.groups = [{ id: MEDIA_GROUP, label: '并行处理', nodes: ['images', 'preview'] }];
  }
  workflow.current = currentOf(nodes);
  return workflow;
}

function copyNode(ev: Evidence): WorkflowNode {
  const node: WorkflowNode = { id: 'copy', label: '补抓简介', state: 'pending' };
  const status = text(ev.copy.status);
  const copyError = text(ev.copy.error);
  switch (status) {
    case 'running': node.state = 'running'; node.detail = '正在抓取影片简介'; break;
    case 'success':
      node.state = 'done';
      node.detail = text(ev.copy.source) ? `已获取简介（${text(ev.copy.source)}）` : '已获取简介';
      break;
    case 'translated': node.state = 'done'; node.detail = '已获取并翻译简介'; break;
    case 'skipped': node.state = 'skipped'; node.detail = copyError || '已跳过简介抓取'; break;
    case 'translation_failed': node.state = 'done'; node.detail = '已获取简介，翻译失败保留原文'; break;
    case 'failed':
      node.state = 'failed'; node.detail = '补抓简介失败';
      node.error = copyError || '补抓简介失败';
      node.retryable = ev.status === 'failed' || ev.status === 'cancelled';
      break;
    default:
      if (ev.status === 'queued') node.detail = '等待补抓简介';
      else if (ev.status === 'running') { node.state = 'running'; node.detail = '正在抓取影片简介'; }
      else if (ev.status === 'succeeded') { node.state = 'done'; node.detail = '简介已写入'; }
      else if (ev.status === 'failed') {
        node.state = 'failed'; node.detail = '补抓简介失败';
        node.error = ev.error || '补抓简介失败'; node.retryable = true;
      } else if (ev.status === 'cancelled') { node.state = 'cancelled'; node.detail = '任务已取消'; }
  }
  const summary = map(ev.copy.attempt_summary);
  const total = num(summary.total);
  if (total > 0) {
    const success = num(summary.success);
    node.progress = { done: success, total, percent: percentOf(success, total) };
    if (!node.detail) node.detail = `已尝试 ${total} 个来源`;
  }
  return node;
}

function artworkNode(ev: Evidence): WorkflowNode {
  const node: WorkflowNode = { id: 'artwork', label: '补齐图片', state: 'pending' };
  const copyStatus = text(ev.copy.status);
  if (copyStatus && copyStatus !== 'disabled') { node.state = 'done'; node.detail = '图片补齐完成，继续补抓简介'; return node; }
  if (ev.status === 'queued') node.detail = '等待补齐缺失图片';
  else if (ev.status === 'running') { node.state = 'running'; node.detail = '正在补齐缺失图片'; }
  else if (ev.status === 'succeeded') { node.state = 'done'; node.detail = '缺失图片已补齐'; }
  else if (ev.status === 'failed') {
    node.state = 'failed'; node.detail = '补齐图片失败';
    node.error = ev.error || '补齐图片失败'; node.retryable = true;
  } else if (ev.status === 'cancelled') { node.state = 'cancelled'; node.detail = '任务已取消'; }
  return node;
}

function actorNode(ev: Evidence): WorkflowNode {
  const node: WorkflowNode = { id: 'actor', label: '补录演员', state: 'pending' };
  const status = text(ev.actor.status);
  const reason = text(ev.actor.reason);
  if (status === 'filled') {
    node.state = 'done';
    node.detail = num(ev.actor.actress_count) > 0 ? `已补录 ${num(ev.actor.actress_count)} 位演员` : '演员已补录';
  } else if (status === 'skipped') {
    node.state = 'skipped'; node.detail = reason || '无需补录演员';
  } else if (status === 'failed') {
    node.state = 'failed'; node.detail = reason; node.error = reason || ev.error || '补录演员失败';
    node.retryable = ev.status === 'failed' || ev.status === 'cancelled';
  } else if (ev.status === 'queued') node.detail = '等待补录演员';
  else if (ev.status === 'running') { node.state = 'running'; node.detail = '正在补录演员'; }
  else if (ev.status === 'succeeded') { node.state = 'done'; node.detail = '演员已补录'; }
  else if (ev.status === 'failed') {
    node.state = 'failed'; node.detail = '补录演员失败';
    node.error = ev.error || '补录演员失败'; node.retryable = true;
  } else if (ev.status === 'cancelled') { node.state = 'cancelled'; node.detail = '任务已取消'; }
  return node;
}

function auxiliaryWorkflow(ev: Evidence): TaskWorkflow {
  const identify: WorkflowNode = { id: 'identify', label: '读取影片', state: 'pending', detail: '等待开始' };
  if (ev.startedAt) identify.started_at = ev.startedAt;
  if (ev.status !== 'queued') { identify.state = 'done'; identify.detail = '已读取影片任务'; }
  const branches: WorkflowNode[] = [];
  const copyPhase = flag(ev.task.copy_gap) || (text(ev.copy.status) !== '' && text(ev.copy.status) !== 'disabled');
  if (ev.taskType === 'copy') branches.push(copyNode(ev));
  else if (ev.taskType === 'artwork_repair') {
    branches.push(artworkNode(ev));
    if (copyPhase) branches.push(copyNode(ev));
  } else if (ev.taskType === 'actor_backfill') branches.push(actorNode(ev));
  if (ev.includePreview) branches.push(previewNode(ev));
  if (ev.includePreview && branches.length > 1) {
    branches.forEach(branch => { branch.group = MEDIA_GROUP; });
  } else {
    branches.forEach(branch => { delete branch.group; });
  }
  const complete: WorkflowNode = { id: 'complete', label: '完成', state: 'pending' };
  if (ev.finishedAt) complete.finished_at = ev.finishedAt;
  if (ev.status === 'succeeded') { complete.state = 'done'; complete.detail = '影片资料已写入'; }
  const nodes = [identify, ...branches, complete];
  const workflow: TaskWorkflow = { kind: ev.taskType, nodes };
  const mediaNodes = branches.filter(branch => branch.group === MEDIA_GROUP).map(branch => branch.id);
  if (mediaNodes.length > 1) workflow.groups = [{ id: MEDIA_GROUP, label: '并行处理', nodes: mediaNodes }];
  workflow.current = currentOf(nodes);
  return workflow;
}

function previewTaskWorkflow(ev: Evidence): TaskWorkflow {
  const identify: WorkflowNode = { id: 'identify', label: '读取影片', state: 'pending', detail: '等待开始' };
  if (ev.startedAt) identify.started_at = ev.startedAt;
  if (ev.status !== 'queued') { identify.state = 'done'; identify.detail = '已读取影片任务'; }
  const preview = previewNode(ev);
  if (ev.status === 'succeeded' && (preview.state === 'pending' || preview.state === 'skipped')) {
    preview.state = 'done';
    if (!preview.detail || preview.detail === '未记录预览生成') preview.detail = '预览图已就绪';
  }
  const complete: WorkflowNode = { id: 'complete', label: '完成', state: 'pending' };
  if (ev.finishedAt) complete.finished_at = ev.finishedAt;
  if (ev.status === 'succeeded') { complete.state = 'done'; complete.detail = '预览任务已完成'; }
  else if (ev.status === 'failed' && preview.state !== 'failed') {
    complete.state = 'failed'; complete.error = ev.error || '预览任务失败'; complete.retryable = true;
  }
  const nodes = [identify, preview, complete];
  return { kind: 'preview', nodes, current: currentOf(nodes) };
}

/** Normalize the backend workflow, or derive one from structured task fields. */
export function workflowForTask(task: Task): TaskWorkflow | null {
  const supplied = normalizeWorkflow(task.workflow);
  if (supplied) return supplied;
  const ev = collectEvidence(task);
  if (['scan', 'gap', 'media'].includes(ev.taskType)) return null;
  if (ev.taskType === 'scrape') return scrapeWorkflow(ev);
  if (['copy', 'artwork_repair', 'actor_backfill'].includes(ev.taskType)) return auxiliaryWorkflow(ev);
  if (ev.taskType === 'preview') return previewTaskWorkflow(ev);
  return null;
}
