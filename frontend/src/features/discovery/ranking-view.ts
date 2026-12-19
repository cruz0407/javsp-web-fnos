/**
 * Pure view rules for one ranking board. Explore.tsx renders these strings and
 * flags directly, so the "restored board must not look like old cache" rules
 * live here and stay unit-testable without React.
 */
export type RankingBoard = {
  source?: string;
  import_origin?: string;
  import_scope?: string;
  imported_page?: number | null;
  imported_count?: number | null;
  total_items?: number | null;
  is_complete?: boolean;
  stale?: boolean;
  error?: string | null;
  error_code?: string;
  fetched_at?: string | null;
  imported_at?: string | null;
  items?: readonly unknown[];
  verification?: { available?: boolean; auto?: boolean } | null;
} | null | undefined;

/**
 * A whole board restored by a manual verification is authoritative: the
 * administrator just proved the source answers again, so an earlier automatic
 * challenge failure is not shown as the current state of this board.
 */
export function verificationRestored(ranking: RankingBoard): boolean {
  if (!ranking) return false;
  if (ranking.import_origin !== 'verification') return false;
  if (ranking.import_scope === 'first_page') return false;
  return ranking.is_complete !== false;
}

export function boardCount(ranking: RankingBoard): number {
  if (!ranking) return 0;
  return ranking.total_items ?? ranking.items?.length ?? 0;
}

export type RankInfoView = {
  /** The board was restored by manual verification: no old-cache wording. */
  restored: boolean;
  /** A refresh failure is current and worth a warning chip. */
  stale: boolean;
  timeLabel: string;
  importLabel: string;
  showCode: boolean;
  showNotice: boolean;
};

export function rankInfoView(ranking: RankingBoard): RankInfoView {
  const restored = verificationRestored(ranking);
  const items = ranking?.items?.length ?? 0;
  const failed = Boolean(ranking?.error_code || ranking?.error);
  const stale = !restored && (Boolean(ranking?.stale) || (failed && items > 0));
  const scope = ranking?.import_scope === 'first_page';
  return {
    restored,
    stale,
    timeLabel: timeLabelFor(scope, stale),
    importLabel: importScopeLabel(ranking),
    showCode: Boolean(ranking?.error_code) && !restored,
    showNotice: Boolean(ranking?.error) && !ranking?.verification?.auto && !restored,
  };
}

function timeLabelFor(scopeFirstPage: boolean, stale: boolean): string {
  if (scopeFirstPage) return '快照导入时间';
  return stale ? '最后成功更新时间' : '更新时间';
}

export function importScopeLabel(ranking: RankingBoard): string {
  if (!ranking) return '';
  const count = ranking.imported_count ?? ranking.items?.length ?? 0;
  if (ranking.import_origin === 'verification') {
    return `${ranking.import_scope === 'first_page' ? '人工验证恢复 · 首页快照' : '人工验证恢复'}（${count} 条）`;
  }
  if (ranking.import_scope === 'first_page') {
    if (ranking.is_complete === false) return `榜单导入 · 第${ranking.imported_page ?? 1}页（部分，共 ${count} 条）`;
    return `榜单导入 · 第${ranking.imported_page ?? 1}页更新（${count} 条，完整共 ${ranking.total_items ?? count} 条）`;
  }
  if (ranking.import_scope === 'full') return `榜单导入 · 完整（${ranking.imported_count ?? count} 条）`;
  return '榜单导入';
}

export function showsImportChip(ranking: RankingBoard): boolean {
  return Boolean((ranking?.import_origin === 'browser' || ranking?.import_origin === 'verification')
    && ranking?.imported_at);
}

/** The snapshot tab names what it is; the complete tab only says 「上次」 when it really is old cache. */
export function snapshotTabLabel(snapshot: RankingBoard): string {
  return `首页快照 · ${snapshot?.imported_count ?? snapshot?.items?.length ?? 0} 条`;
}

export function completeTabLabel(complete: RankingBoard, whole: boolean): string {
  if (!complete) return '完整榜单 · 实时读取';
  const count = boardCount(complete);
  if (!whole) return `完整榜单（部分）· ${count} 条`;
  if (complete.stale && !verificationRestored(complete)) return `上次完整榜单 · ${count} 条`;
  return `完整榜单 · ${count} 条`;
}

/** The board heading only adds a snapshot suffix while the snapshot is on screen. */
export function boardHeading(sourceName: string, label: string, showingSnapshot: boolean): string {
  return `${sourceName} · ${label}${showingSnapshot ? ' · 首页快照' : ''}`;
}