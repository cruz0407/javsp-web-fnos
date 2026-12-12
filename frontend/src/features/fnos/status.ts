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

/** Derives the summary from one status response; the mapping itself holds no state. */
export function bridgeSummary(status: BridgeStatus): BridgeSummary {
  const run = status.last_run;
  return {
    phase: bridgePhase(status),
    state: bridgeState(status),
    mode: status.current_mode === 'full' ? 'full' : 'incremental',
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
  switch (bridgePhase(data)) {
    case 'syncing': return data.current_mode === 'full'
      ? '正在遍历媒体目录并写入飞牛影视（全库）。'
      : '正在处理待同步变更与待重试条目，不遍历整个媒体库。';
    case 'blocked': return `有阻断项：${blockingIssues(data)[0].label}。修复后才能启动同步。`;
    case 'auto-pending': return '刮削变更已入队，等待自动同步执行。';
    case 'resume-pending': return '检测到上次未完成的批次，等待自动恢复。';
    case 'errored': return '上次同步未完成。请按检查点修复后重试。';
    default: return !data.incremental.baseline_at
      ? '尚无增量基线；首次增量同步会自动全库执行一次并记录基线。'
      : `增量基线已建立 · 已知 ${data.incremental.known} 条 · 待处理 ${data.incremental.pending} 条。手动默认增量，飞牛影视需先扫描视频。`;
  }
}