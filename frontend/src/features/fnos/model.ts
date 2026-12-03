export type BridgeSettings = {
  media_dirs: string[];
  path_map: Record<string, string>;
  trim_db: string;
  trim_img_dir: string;
  cron: string;
  http_timeout: number;
  proxy: string;
  enabled: boolean;
  auto_sync_after_scrape: boolean;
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
  updated: number;
  skipped: number;
  failed: number;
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
  syncing: boolean;
  enabled: boolean;
  auto_sync_pending: boolean;
  next_run_tz: string;
  next_run_ts: number | null;
  last_run: BridgeRun | null;
};

export function settingsDraft(settings: BridgeSettings): SettingsDraft {
  return {
    media_dirs: settings.media_dirs.join('\n'),
    path_map: Object.entries(settings.path_map).map(([from, to]) => `${from}=${to}`).join('\n'),
    trim_db: settings.trim_db, trim_img_dir: settings.trim_img_dir,
    cron: settings.cron, proxy: settings.proxy, http_timeout: String(settings.http_timeout),
    enabled: settings.enabled, auto_sync_after_scrape: settings.auto_sync_after_scrape,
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
  return (id && runs.find(run => run.id === id)) || latest;
}

export function runSummary(run: BridgeRun) {
  return `${run.dry_run ? '试运行 · 预计更新' : '正式同步 · 已更新'} ${run.updated} · 跳过 ${run.skipped} · 失败 ${run.failed}`;
}

export function bridgeTime(value: number, zone: string) {
  return new Date(value * 1000).toLocaleString('zh-CN', { timeZone: zone, hour12: false });
}
