export type BridgeSettings = {
  media_dirs: string[];
  path_map: Record<string, string>;
  trim_db: string;
  trim_img_dir: string;
  cron: string;
  schedule_mode: 'incremental' | 'full';
  http_timeout: number;
  proxy: string;
  enabled: boolean;
  auto_sync_after_scrape: boolean;
  plot_backfill_enabled: boolean;
  backup_db: boolean;
  overwrite: boolean;
  sync_artwork: boolean;
  sync_subtitles: boolean;
  download_actor_images: boolean;
};

export type SettingsDraft = Omit<BridgeSettings, 'media_dirs' | 'path_map' | 'http_timeout'> & {
  media_dirs: string;
  path_map: string;
  http_timeout: string;
};

export type BridgeRun = {
  id?: string;
  dry_run: boolean;
  mode?: 'manual' | 'full' | 'scheduled' | 'scrape-batch' | 'resume';
  mode_label?: string;
  scope?: 'incremental' | 'full' | 'batch';
  resumed?: boolean;
  baseline_created?: boolean;
  auto_full?: boolean;
  checked?: number;
  unchanged?: number;
  pending_before?: number;
  pending_after?: number;
  subtitles?: number;
  updated: number;
  skipped: number;
  failed: number;
  plot_backfill_total?: number;
  plot_backfill_planned?: number;
  plot_backfilled?: number;
  plot_backfill_failed?: number;
  plot_backfill_samples?: string[];
  finished_at?: number;
  error?: string;
  results: { name: string; status: string; detail: string }[];
  results_total?: number;
};

type PathCheck = { path: string; exists: boolean };
export type BridgeConfig = {
  settings: BridgeSettings;
  preflight: { media_dirs: PathCheck[]; trim_db: PathCheck; trim_img_dir: PathCheck };
};
export type BridgeStatus = BridgeConfig & {
  running: boolean;
  syncing: boolean;
  enabled: boolean;
  auto_sync_pending: boolean;
  auto_sync_due_ts: number | null;
  resume_pending: boolean;
  current_mode: string | null;
  incremental: { known: number; pending: number; retry: number; baseline_at: number; baseline_entries: number; last_batch: BridgeRun | null };
  next_run: string | null;
  next_run_tz: string;
  next_run_ts: number | null;
  logs_tail: string[];
  last_run: BridgeRun | null;
};

export type BridgeIssue = {
  key: string;
  level: 'block' | 'warn';
  label: string;
  path?: string;
  detail: string;
};

export type BridgePhase = 'syncing' | 'blocked' | 'auto-pending' | 'resume-pending' | 'errored' | 'partial' | 'idle';
export type BridgeTone = 'active' | 'error' | 'warning' | 'idle';

/** One precedence for every surface: the panel chip, the workbench text and the film summary. */
export function bridgePhase(status: BridgeStatus): BridgePhase {
  if (status.syncing) return 'syncing';
  if (blockingIssues(status).length) return 'blocked';
  if (status.auto_sync_pending) return 'auto-pending';
  if (status.resume_pending) return 'resume-pending';
  if (status.last_run?.error) return 'errored';
  if (status.last_run?.failed) return 'partial';
  return 'idle';
}

const phaseStates: Record<BridgePhase, { label: string; tone: BridgeTone }> = {
  syncing: { label: '同步中', tone: 'active' },
  blocked: { label: '需要检查', tone: 'error' },
  'auto-pending': { label: '等待合并同步', tone: 'active' },
  'resume-pending': { label: '等待恢复批次', tone: 'active' },
  errored: { label: '上次同步异常', tone: 'error' },
  partial: { label: '上次同步有失败', tone: 'warning' },
  idle: { label: '空闲', tone: 'idle' },
};

export const bridgeState = (status: BridgeStatus) => phaseStates[bridgePhase(status)];

function missing(path: string, detail: string): BridgeIssue {
  return { key: path, level: 'block', label: '影视数据库未找到', path, detail };
}

export function bridgeIssues(status: BridgeStatus): BridgeIssue[] {
  const issues: BridgeIssue[] = [];
  if (!status.preflight.trim_db.exists) {
    issues.push(missing(status.preflight.trim_db.path || status.settings.trim_db,
      '请确认容器已挂载 trim.media 数据库目录，并在同步设置中填写正确路径。'));
  }
  const dirs = status.preflight.media_dirs;
  if (!dirs.length) {
    issues.push({ key: 'media-dirs', level: 'block', label: '尚未配置媒体目录', detail: '全库同步需要至少一个媒体目录。' });
  } else if (dirs.every(item => !item.exists)) {
    issues.push({ key: 'media-dirs', level: 'block', label: '媒体目录均未找到', detail: '请检查容器挂载与同步设置中的媒体目录。' });
  } else {
    const missingDirs = dirs.filter(item => !item.exists);
    if (missingDirs.length) {
      issues.push({ key: 'media-dirs-partial', level: 'warn', label: `${missingDirs.length} 个媒体目录未找到`,
        path: missingDirs.map(item => item.path).join('、'), detail: '这些目录会被跳过，其余目录仍可同步。' });
    }
  }
  if (!status.preflight.trim_img_dir.exists && status.settings.sync_artwork) {
    issues.push({ key: 'trim-img-dir', level: 'warn', label: '图片目录未找到',
      path: status.preflight.trim_img_dir.path || status.settings.trim_img_dir,
      detail: '封面与背景图无法写入；NFO 资料仍可同步。请检查挂载或关闭图片同步。' });
  }
  return issues;
}

export const blockingIssues = (status: BridgeStatus) => bridgeIssues(status).filter(issue => issue.level === 'block');

export function bridgeCanRun(status: BridgeStatus | undefined, busy: boolean, dirty: boolean) {
  return Boolean(status) && !busy && !dirty && !status!.syncing && blockingIssues(status!).length === 0;
}

export const runKey = (run: BridgeRun | null | undefined) => run ? run.id || String(run.finished_at ?? '') : undefined;

export function settingsDraft(settings: BridgeSettings): SettingsDraft {
  return {
    media_dirs: settings.media_dirs.join('\n'),
    path_map: Object.entries(settings.path_map).map(([from, to]) => `${from}=${to}`).join('\n'),
    trim_db: settings.trim_db, trim_img_dir: settings.trim_img_dir,
    cron: settings.cron, schedule_mode: settings.schedule_mode, proxy: settings.proxy, http_timeout: String(settings.http_timeout),
    enabled: settings.enabled, auto_sync_after_scrape: settings.auto_sync_after_scrape,
    plot_backfill_enabled: settings.plot_backfill_enabled,
    backup_db: settings.backup_db, overwrite: settings.overwrite, sync_artwork: settings.sync_artwork,
    sync_subtitles: settings.sync_subtitles, download_actor_images: settings.download_actor_images,
  };
}

const lines = (value: string) => value.split(/\r?\n/).map(line => line.trim()).filter(Boolean);

export function settingsPayload(draft: SettingsDraft): BridgeSettings {
  const paths = new Map<string, string>();
  for (const line of lines(draft.path_map)) {
    const separator = line.indexOf('=');
    const from = separator < 0 ? '' : line.slice(0, separator).trim().replace(/\/+$/, '');
    const to = line.slice(separator + 1).trim().replace(/\/+$/, '');
    if (!from || !to) throw new Error('路径映射的每行需填写「容器路径=NAS 路径」。');
    if (paths.has(from)) throw new Error(`路径映射重复：${from}`);
    paths.set(from, to);
  }
  return {
    ...draft,
    media_dirs: lines(draft.media_dirs),
    path_map: Object.fromEntries(paths),
    trim_db: draft.trim_db.trim(), trim_img_dir: draft.trim_img_dir.trim(),
    cron: draft.cron.trim(), proxy: draft.proxy.trim(), http_timeout: Number(draft.http_timeout),
  };
}

export function selectedRun(id: string, runs: BridgeRun[], latest: BridgeRun | null) {
  return (id && runs.find(run => run.id === id)) || latest || runs[0] || null;
}

export function runModeLabel(run: Pick<BridgeRun, 'mode' | 'scope' | 'auto_full'>) {
  if (!run.mode && !run.scope && !run.auto_full) return '旧记录';
  if (run.mode === 'scrape-batch') return '刮削批次';
  if (run.mode === 'scheduled') return run.scope === 'full' ? '定时 · 全库' : '定时 · 增量';
  if (run.mode === 'resume') return '恢复批次';
  if (run.mode === 'full' || run.scope === 'full' || run.auto_full) return '全库';
  return '增量';
}

/** The counts every surface prints for one run; missing fields on legacy records read as zero. */
export const runCounts = (run: { updated?: number; skipped?: number; failed?: number }) =>
  ({ updated: run.updated ?? 0, skipped: run.skipped ?? 0, failed: run.failed ?? 0 });

export function runSummary(run: BridgeRun) {
  const mode = runModeLabel(run);
  if (run.error) return `${run.dry_run ? '试运行' : '正式同步'} · ${mode} · 未完成`;
  const prefix = run.dry_run ? '试运行 · 预计更新' : '正式同步 · 已更新';
  const planned = run.plot_backfill_planned ?? 0;
  const backfill = planned > 0
    ? ` · ${run.dry_run ? '计划补简介' : '补简介'} ${run.dry_run ? planned : (run.plot_backfilled ?? 0)}`
    : '';
  const counts = runCounts(run);
  return `${prefix} ${counts.updated} · 跳过 ${counts.skipped} · 失败 ${counts.failed} · ${mode}${backfill}${run.baseline_created ? ' · 已建立基线' : run.auto_full ? ' · 自动基线' : ''}`;
}

export function bridgeTime(value: number, zone: string) {
  return new Date(value * 1000).toLocaleString('zh-CN', { timeZone: zone, hour12: false });
}

const fnosTabList = [['settings', '同步设置'], ['tools', '工具']] as const;
export type FnosTab = typeof fnosTabList[number][0];

/** The database tool is a management entry and stays hidden from a restricted role. */
export const fnosTabs = (canManage: boolean) => fnosTabList.filter(([value]) => value !== 'tools' || canManage);
