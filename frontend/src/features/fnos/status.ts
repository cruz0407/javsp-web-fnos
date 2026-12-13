import { blockingIssues, bridgePhase, bridgeState, runCounts, runModeLabel } from './model.ts';
import type { BridgePhase, BridgeRun, BridgeStatus, BridgeTone } from './model.ts';

/**
 * Fields the film page's summary may render. The bridge settings, preflight
 * paths and server logs stay on the sync workbench, so a film page never
 * carries configuration or raw output just to print one status line.
 */
export type BridgeSummaryRun = {
  dry_run?: boolean;
  mode?: BridgeRun['mode'];
  scope?: BridgeRun['scope'];
  auto_full?: boolean;
  baseline_created?: boolean;
  updated?: number;
  skipped?: number;
  failed?: number;
  error?: string;
};

export type BridgeSummary = {
  phase: BridgePhase;
  state: { label: string; tone: BridgeTone };
  mode: 'full' | 'incremental';
  lastRun: BridgeSummaryRun | null;
};

/** Fields the run record carries beyond the shared history contract. */
type RoundRun = BridgeRun & {
  found?: number;
  started_at?: number;
};

/** One row of the incremental `batches` table; the only in-flight progress the server exposes. */
type BatchRow = {
  id?: string;
  mode?: string;
  scope?: string;
  status?: string;
  started_at?: number;
  total?: number;
  updated?: number;
  skipped?: number;
  failed?: number;
};

export type RoundMode = 'full' | 'incremental' | 'retry' | 'auto';
export type RoundScope = 'full' | 'incremental' | 'batch';

export type RoundCounts = {
  found: number;
  checked: number;
  unchanged: number;
  updated: number;
  skipped: number;
  failed: number;
};

/** Local artwork accounting derived from this run's per-item details. */
export type RoundImages = {
  written: number;
  missing: number;
  failed: number;
  seen: number;
  incomplete: boolean;
};

/**
 * The round the workbench prints: this run's mode, scope, counts, window and
 * queue movement. While a run is in flight only the server facts it exposes
 * (batch row, current mode, queue size) are set; nothing is borrowed from the
 * previous run.
 */
export type Round = {
  key: string;
  mode: RoundMode;
  label: string;
  scope: RoundScope;
  scopeLabel: string;
  dryRun: boolean;
  running: boolean;
  startedAt?: number;
  finishedAt?: number;
  counts: RoundCounts;
  pending?: { before: number; after: number };
  images: RoundImages;
  artworkEnabled: boolean;
  autoFull: boolean;
  noChange: boolean;
  error?: string;
};

const modeText: Record<RoundMode, string> = { full: '全库', incremental: '增量', retry: '重试', auto: '自动' };
const scopeText: Record<RoundScope, string> = { full: '全库', incremental: '增量', batch: '本批' };

const count = (value: number | undefined) => Number.isFinite(value) ? Number(value) : 0;

function roundScope(scope: string | undefined | null, mode: string | undefined | null): RoundScope {
  if (scope === 'full' || (!scope && mode === 'full')) return 'full';
  if (scope === 'batch' || (!scope && mode === 'scrape-batch')) return 'batch';
  return 'incremental';
}

function roundMode(mode: string | undefined | null, scope: RoundScope, autoFull = false): RoundMode {
  if (mode === 'resume') return 'retry';
  if (mode === 'scheduled' || mode === 'scrape-batch') return 'auto';
  if (mode === 'full' || scope === 'full' || autoFull) return 'full';
  return 'incremental';
}

/** Readable name for one round: 全库 / 增量 / 重试 · 全库 / 自动 · 增量. */
export function roundName(round: Round): string {
  if (round.mode === 'auto' || round.mode === 'retry') return `${round.label} · ${round.scopeLabel}`;
  return round.label;
}

const imageCount = /图片\s*(\d+)/;

/** Counts artwork writes per run from the per-item detail the runner already stores. */
export function roundImages(run: Pick<BridgeRun, 'results' | 'results_total'>): RoundImages {
  const results = run.results ?? [];
  let written = 0;
  let missing = 0;
  let failed = 0;
  for (const item of results) {
    const match = item.status === '完成' ? imageCount.exec(item.detail ?? '') : null;
    if (match) {
      const images = Number(match[1]);
      written += images;
      if (!images) missing += 1;
    } else if (item.status === '失败' && /封面|图片|海报/.test(item.detail ?? '')) {
      failed += 1;
    }
  }
  return { written, missing, failed, seen: results.length, incomplete: (run.results_total ?? results.length) > results.length };
}

function finishedRound(run: RoundRun, status: BridgeStatus): Round {
  const scope = roundScope(run.scope, run.mode);
  const mode = roundMode(run.mode, scope, run.auto_full);
  const counts: RoundCounts = {
    found: count(run.found), checked: count(run.checked), unchanged: count(run.unchanged),
    updated: count(run.updated), skipped: count(run.skipped), failed: count(run.failed),
  };
  const finishedAt = run.finished_at || undefined;
  const startedAt = run.started_at || undefined;
  const noChange = !run.error && (
    (typeof run.found === 'number' && run.found === 0 && counts.updated === 0)
    || (counts.checked > 0 && counts.unchanged > 0 && counts.updated === 0 && counts.failed === 0)
  );
  return {
    key: run.id ? `run:${run.id}` : `run:${finishedAt ?? startedAt ?? 0}`,
    mode, label: modeText[mode], scope, scopeLabel: scopeText[scope],
    dryRun: Boolean(run.dry_run), running: false, startedAt, finishedAt, counts,
    pending: typeof run.pending_before === 'number' || typeof run.pending_after === 'number'
      ? { before: count(run.pending_before), after: count(run.pending_after) }
      : { before: status.incremental.pending, after: status.incremental.pending },
    images: roundImages(run),
    artworkEnabled: Boolean(status.settings?.sync_artwork),
    autoFull: Boolean(run.auto_full), noChange,
    error: run.error || undefined,
  };
}

function liveRound(status: BridgeStatus): Round {
  const batch = status.incremental.last_batch as BatchRow | null | undefined;
  const active = batch && batch.status === 'running' ? batch : null;
  const scope = roundScope(active?.scope, active?.mode ?? status.current_mode);
  const mode = roundMode(active?.mode ?? status.current_mode, scope);
  return {
    key: active?.id ? `batch:${active.id}` : `live:${status.current_mode ?? 'unknown'}`,
    mode, label: modeText[mode], scope, scopeLabel: scopeText[scope],
    dryRun: false, running: true,
    startedAt: active?.started_at || undefined,
    counts: { found: count(active?.total), checked: 0, unchanged: 0,
      updated: count(active?.updated), skipped: count(active?.skipped), failed: count(active?.failed) },
    pending: { before: status.incremental.pending, after: status.incremental.pending },
    images: { written: 0, missing: 0, failed: 0, seen: 0, incomplete: false },
    artworkEnabled: Boolean(status.settings?.sync_artwork),
    autoFull: false, noChange: false,
  };
}

/** This round's truth for one status payload; never borrows the previous run's counts. */
export function roundOf(status: BridgeStatus): Round | null {
  if (status.syncing) return liveRound(status);
  const run = status.last_run as RoundRun | null;
  return run ? finishedRound(run, status) : null;
}

/** Placeholder for a run this client just submitted, until the server reports it. */
export function pendingRound(mode: 'full' | 'incremental', dryRun: boolean, at: number, artworkEnabled: boolean): Round {
  const scope: RoundScope = mode === 'full' ? 'full' : 'incremental';
  const kind = roundMode(mode, scope);
  return {
    key: `pending:${at}`,
    mode: kind, label: modeText[kind], scope, scopeLabel: scopeText[scope],
    dryRun, running: true, startedAt: at,
    counts: { found: 0, checked: 0, unchanged: 0, updated: 0, skipped: 0, failed: 0 },
    images: { written: 0, missing: 0, failed: 0, seen: 0, incomplete: false },
    artworkEnabled, autoFull: false, noChange: false,
  };
}

/**
 * Monotonic adoption: a status response produced before the click, or a late
 * response older than the displayed round, never replaces what is shown.
 */
export function adoptRound(current: Round | null, next: Round | null): Round | null {
  if (!next) return current;
  if (!current) return next;
  if (next.key === current.key) return next;
  const currentStart = current.startedAt ?? current.finishedAt ?? 0;
  const nextStart = next.startedAt ?? next.finishedAt ?? 0;
  if (current.key.startsWith('pending:')) {
    if (next.running) return nextStart >= currentStart - 2 ? next : current;
    return (next.finishedAt ?? 0) >= currentStart - 2 ? next : current;
  }
  if (next.running) return nextStart >= currentStart ? next : current;
  return (next.finishedAt ?? 0) >= (current.finishedAt ?? 0) ? next : current;
}

const roundStartMarker = /开始.*同步（范围：/;
const roundEndMarker = /同步结束（/;

/**
 * Keep this round's log lines only. The last start marker wins; once a long run
 * pushed it out of the five-line tail, the last previous-run end marker is the
 * boundary instead. Neither marker means the whole tail belongs to this round.
 */
export function roundLogs(lines: string[]): string[] {
  function lastIndex(pattern: RegExp): number {
    for (let index = lines.length - 1; index >= 0; index -= 1) {
      if (pattern.test(lines[index])) return index;
    }
    return -1;
  }
  const start = lastIndex(roundStartMarker);
  if (start >= 0) return lines.slice(start);
  const end = lastIndex(roundEndMarker);
  return end >= 0 ? lines.slice(end + 1) : lines;
}

export function roundHeadline(round: Round): string {
  const name = roundName(round);
  if (round.error) return `本轮 ${name} · 未完成`;
  if (round.running) return `${round.dryRun ? '正在试运行' : '正在同步'} · ${name}`;
  if (round.noChange) return `本轮 ${name} · 无变化`;
  const prefix = round.dryRun ? '本轮试运行' : '本轮';
  return `${prefix} ${name} · 更新 ${round.counts.updated} · 跳过 ${round.counts.skipped} · 失败 ${round.counts.failed}`;
}

export function roundCountsText(round: Round): string {
  const parts = [`更新 ${round.counts.updated}`, `跳过 ${round.counts.skipped}`, `失败 ${round.counts.failed}`];
  if (round.counts.checked) parts.push(`检查 ${round.counts.checked}`, `无变化 ${round.counts.unchanged}`);
  if (round.pending) parts.push(`待处理 ${round.pending.before} → ${round.pending.after}`);
  return parts.join(' · ');
}

export function roundImageText(round: Round): string {
  if (!round.artworkEnabled) return '图片同步已关闭';
  if (round.dryRun) return '试运行不写图片';
  if (round.running) return '等待本轮结果';
  if (!round.counts.found && !round.counts.checked && !round.images.seen) return '本轮没有处理条目';
  const { written, missing, failed, seen, incomplete } = round.images;
  return `封面/背景 写入 ${written} · 未写入 ${missing}${failed ? ` · 失败 ${failed}` : ''}${incomplete && seen ? ` · 明细仅保留前 ${seen} 条，合计可能偏小` : ''}`;
}

/** True state when a re-scrape left the film without a fresh poster: the old one stays in fnOS. */
export function roundImageWarning(round: Round): string | null {
  if (!round.artworkEnabled || round.dryRun || round.running) return null;
  const affected = round.images.missing + round.images.failed;
  if (!affected) return null;
  return `本轮有 ${affected} 条没有写入封面/背景，飞牛影视可能仍显示旧海报。请确认本地 poster/fanart 可读、图片目录可写，再重刮后同步一次。`;
}

/** Derives the summary from one status response; the mapping itself holds no state. */
export function bridgeSummary(status: BridgeStatus): BridgeSummary {
  const run = status.last_run;
  return {
    phase: bridgePhase(status),
    state: bridgeState(status),
    mode: roundOf(status)?.scope === 'full' ? 'full' : 'incremental',
    lastRun: run ? {
      dry_run: Boolean(run.dry_run), mode: run.mode, scope: run.scope,
      auto_full: Boolean(run.auto_full), baseline_created: Boolean(run.baseline_created),
      ...runCounts(run), error: run.error,
    } : null,
  };
}

export function summaryText(summary: BridgeSummary): string {
  if (summary.phase === 'syncing') return `${summary.mode === 'full' ? '全库' : '增量'}同步正在执行。`;
  if (summary.phase === 'auto-pending') return '新刮削结果等待合并同步。';
  if (summary.phase === 'resume-pending') return '上次未完成的同步批次等待恢复。';
  const run = summary.lastRun;
  if (!run) return '暂无同步记录。';
  if (run.error) return `上次${runModeLabel(run)}同步失败：${run.error}`;
  const counts = runCounts(run);
  return `${run.dry_run ? '上次试运行' : '上次同步'} · ${runModeLabel(run)} · 更新 ${counts.updated} · 跳过 ${counts.skipped} · 失败 ${counts.failed}`;
}

/** Workbench sentence for the same status the summary condenses. */
export function statusText(data: BridgeStatus) {
  const round = roundOf(data);
  switch (bridgePhase(data)) {
    case 'syncing': return round?.scope === 'full'
      ? '正在遍历媒体目录并写入飞牛影视（全库）。'
      : round?.scope === 'batch' ? '正在处理本批刮削路径并写入飞牛影视。'
        : '正在处理待同步变更与待重试条目，不遍历整个媒体库。';
    case 'blocked': return `有阻断项：${blockingIssues(data)[0].label}。修复后才能启动同步。`;
    case 'auto-pending': return '刮削变更已入队，等待自动同步执行。';
    case 'resume-pending': return '检测到上次未完成的批次，等待自动恢复。';
    case 'errored': return '上次同步未完成。请按检查点修复后重试。';
    default:
      if (round && !round.running) {
        const pending = round.pending?.after ? `；增量队列还有 ${round.pending.after} 条待处理` : '';
        if (round.noChange) return `本轮${roundName(round)}同步没有需要处理的变更${pending}。`;
        return `本轮${roundName(round)}同步 · 更新 ${round.counts.updated} 条 · 失败 ${round.counts.failed} 条${pending}。`;
      }
      return !data.incremental.baseline_at
        ? '尚无增量基线；首次增量同步会自动全库执行一次并记录基线。'
        : `增量基线已建立 · 已知 ${data.incremental.known} 条 · 待处理 ${data.incremental.pending} 条。手动默认增量，飞牛影视需先扫描视频。`;
  }
}
