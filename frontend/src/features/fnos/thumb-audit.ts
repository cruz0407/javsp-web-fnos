import { runKey } from './model.ts';
import type { BridgeRun, BridgeStatus } from './model.ts';
import type { Round } from './status.ts';

/** Per-film row from javsp_web/fnos_bridge/audit.py; never render its raw paths. */
export type ThumbAuditItem = {
  key?: string;
  guid?: string;
  name?: string;
  status?: string;
  reason?: string;
  source?: string;
  target?: string;
  manual?: boolean;
  address_changed?: boolean;
  display_verified?: boolean;
  display_status?: string;
  display_reason?: string;
  display?: { path?: string; status?: string; reason?: string }[];
};

export type ThumbAuditCache = {
  mounted?: boolean;
  checked?: { path: string; exists: boolean }[];
  files?: number;
  errors?: { path?: string; error?: string }[];
  unreadable?: boolean;
  note?: string;
};

export type ThumbAuditResult = {
  scope?: string;
  dry_run?: boolean;
  disabled?: boolean;
  checked?: number;
  fresh?: number;
  detected?: number;
  planned?: number;
  refreshed?: number;
  address_changed?: number;
  display_verified?: number;
  failed?: number;
  unverified?: number;
  protected?: number;
  items?: ThumbAuditItem[];
  reasons?: Record<string, number>;
  cache?: ThumbAuditCache;
  rotation?: { total?: number; selected?: number; partial?: boolean; next_cursor?: string };
  duration?: number;
  error?: string;
};

export type ThumbAuditStatus = {
  cache?: ThumbAuditCache;
  retry_failures?: Record<string, { attempts?: number; error?: string; updated_at?: number }>;
  batch_limit?: number;
  max_attempts?: number;
};

export type BridgeRunWithThumbAudit = BridgeRun & {
  thumb_audit?: ThumbAuditResult;
  thumb_detected?: number;
  thumb_refreshed?: number;
  thumb_failed?: number;
  thumb_unverified?: number;
};

export type BridgeWithThumbAudit = BridgeStatus & {
  thumb_audit_status?: ThumbAuditStatus | ThumbAuditResult | null;
};

export type ThumbAuditCounts = {
  checked: number;
  detected: number;
  refreshed: number;
  failed: number;
  unverified: number;
  fresh: number;
  protected: number;
  planned: number;
};

export type ThumbAuditCategories = {
  normal_compression: number;
  permission_denied: number;
  unreadable: number;
  concurrent_skip: number;
};

export type ThumbItemCategory =
  | 'normal_compression'
  | 'permission_denied'
  | 'unreadable'
  | 'concurrent_skip'
  | 'protected'
  | 'other';

export type ThumbAuditItemView = ThumbAuditItem & {
  category: ThumbItemCategory;
  categoryLabel: string;
};

export type ThumbAuditTone = 'active' | 'error' | 'warning' | 'idle';

export type ThumbAuditState = {
  label: string;
  tone: ThumbAuditTone;
  headline: string;
  success: boolean;
  canRetry: boolean;
};

export type ThumbAuditRequirements = {
  api: string;
  cache_mount: string;
};

export type ThumbAuditView = {
  kind: 'no-run' | 'running' | 'no-record' | 'result';
  result?: ThumbAuditResult;
  cache?: ThumbAuditCache;
  detail: string;
  undetectable: boolean;
  counts?: ThumbAuditCounts;
  categories?: ThumbAuditCategories;
  items?: ThumbAuditItemView[];
  state: ThumbAuditState;
  requirements: ThumbAuditRequirements;
  checkedPaths: { path: string; exists: boolean }[];
};

const value = (input: number | undefined) => Number.isFinite(input) ? Number(input) : 0;

export function thumbAuditCounts(result: Pick<ThumbAuditResult,
  'checked' | 'detected' | 'refreshed' | 'failed' | 'unverified' | 'fresh' | 'protected' | 'planned'>): ThumbAuditCounts {
  return {
    checked: value(result.checked),
    detected: value(result.detected),
    refreshed: value(result.refreshed),
    failed: value(result.failed),
    unverified: value(result.unverified),
    fresh: value(result.fresh),
    protected: value(result.protected),
    planned: value(result.planned),
  };
}

function itemCategory(item: ThumbAuditItem): ThumbItemCategory {
  const status = String(item.status ?? '').toLowerCase();
  const reason = [item.reason, ...(item.display ?? []).map(entry => entry.reason)].filter(Boolean).join(' ');
  if (status === 'fresh') return 'normal_compression';
  if (status === 'protected') return 'protected';
  if (status === 'concurrent_skip' || status === 'skipped' || /并发|concurrent/i.test(reason)) return 'concurrent_skip';
  if (/权限不足|permission denied|permissionerror/i.test(reason)) return 'permission_denied';
  // A display image that vanished between scan and decode is skipped by a concurrent refresh.
  if (/展示图/.test(reason) && /(No such file|FileNotFound|不存在|未找到)/i.test(reason)) return 'concurrent_skip';
  if (status === 'unverified' || /不可读|无法解码|无法检测|尺寸异常|差异不足以确证|未挂载|缺失|不可用/.test(reason)) {
    return 'unreadable';
  }
  return status === 'refreshed' || status === 'stale' || status === 'failed' ? 'other' : 'unreadable';
}

function categoryLabel(category: ThumbItemCategory): string {
  switch (category) {
    case 'normal_compression': return '正常压缩';
    case 'permission_denied': return '无权限';
    case 'unreadable': return '不可读';
    case 'concurrent_skip': return '并发跳过';
    case 'protected': return '已跳过';
    default: return '未能验证';
  }
}

export function thumbAuditItems(result: ThumbAuditResult | null | undefined): ThumbAuditItemView[] {
  return (result?.items ?? []).map(item => {
    const category = itemCategory(item);
    const status = String(item.status ?? '');
    const label = status === 'refreshed' ? '已刷新'
      : status === 'stale' ? '确认旧图'
        : status === 'failed' ? '失败'
          : status === 'protected' ? '已跳过'
            : status === 'fresh' ? '正常压缩'
              : categoryLabel(category);
    return { ...item, category, categoryLabel: label };
  });
}

/** Counts the four distinguishable reasons for items that were not refreshed this round. */
export function thumbAuditCategories(result: ThumbAuditResult): ThumbAuditCategories {
  const items = result.items ?? [];
  const categories: ThumbAuditCategories = {
    normal_compression: result.fresh === undefined
      ? items.filter(entry => String(entry.status) === 'fresh').length
      : value(result.fresh),
    permission_denied: 0,
    unreadable: 0,
    concurrent_skip: 0,
  };
  let classified = 0;
  for (const item of items) {
    if (String(item.status) !== 'unverified') continue;
    const category = itemCategory(item);
    if (category === 'permission_denied') categories.permission_denied += 1;
    else if (category === 'concurrent_skip') categories.concurrent_skip += 1;
    else categories.unreadable += 1;
    classified += 1;
  }
  const unverified = value(result.unverified);
  if (classified < unverified) categories.unreadable += unverified - classified;
  return categories;
}

/** True when the environment cannot read display images at all, not merely some rows. */
export function thumbAuditUndetectable(result: ThumbAuditResult | null | undefined, cache?: ThumbAuditCache): boolean {
  if (!result || result.disabled || result.error) return false;
  const boundary = cache ?? result.cache;
  const counts = thumbAuditCounts(result);
  if (boundary?.mounted === false) return true;
  if (boundary?.unreadable && counts.fresh === 0 && counts.detected === 0 && counts.refreshed === 0) return true;
  return counts.checked > 0 && counts.unverified >= counts.checked
    && counts.fresh === 0 && counts.detected === 0 && counts.refreshed === 0;
}

export function thumbAuditRequirements(_result?: ThumbAuditResult | null, _data?: BridgeWithThumbAudit | null): ThumbAuditRequirements {
  return {
    api: '提供飞牛展示图接口 GET /v/api/v1/sys/img<rel>?w=400 的只读媒体令牌，或确认 /api/fnos-bridge/status 返回本轮 thumb_audit',
    cache_mount: '/vol2/trim.media/cache/img -> /trim/cache:ro（可选 JAVSP_FNOS_TRIM_CACHE_DIR=/trim/cache）',
  };
}

function resultState(result: ThumbAuditResult, counts: ThumbAuditCounts, undetectable: boolean): ThumbAuditState {
  if (result.error) {
    return {
      label: '巡检失败', tone: 'error', headline: `缩略图巡检失败：${result.error}`,
      success: false, canRetry: true,
    };
  }
  if (result.disabled) {
    return {
      label: '封面同步已关闭', tone: 'idle', headline: '封面同步已关闭，未执行缩略图巡检。',
      success: false, canRetry: false,
    };
  }
  if (undetectable) {
    return { label: '无法检测', tone: 'error', headline: '当前环境无法检测旧缩略图', success: false, canRetry: false };
  }
  if (counts.failed > 0) {
    return {
      label: '巡检有失败', tone: 'warning',
      headline: `本轮发现 ${counts.detected} 张确认旧图，已刷新 ${counts.refreshed} 张，${counts.failed} 张刷新失败；再次同步会自动重试。`,
      success: false, canRetry: true,
    };
  }
  if (counts.detected > 0) {
    if (result.dry_run) {
      return {
        label: '试运行巡检', tone: 'warning',
        headline: `试运行发现 ${counts.detected} 张确认旧图（未刷新）。`, success: false, canRetry: false,
      };
    }
    const pendingDisplay = typeof result.display_verified === 'number'
      && counts.refreshed > 0 && result.display_verified < counts.refreshed;
    if (pendingDisplay) {
      const changed = Number.isFinite(result.address_changed) ? Number(result.address_changed) : counts.refreshed;
      return {
        label: '地址已更换，展示图待验证', tone: 'warning',
        headline: `已更换 ${changed} 张确认旧图的图片地址，新 400px 展示图尚未读取验证（待生成/未验证）；再次同步会检测新缓存。`,
        success: false, canRetry: true,
      };
    }
    if (counts.unverified > 0) {
      return {
        label: '未能全部验证', tone: 'warning',
        headline: `已刷新 ${counts.refreshed} 张确认旧图，另有 ${counts.unverified} 项未能验证。`,
        success: false, canRetry: true,
      };
    }
    if (counts.refreshed >= counts.detected) {
      return {
        label: '已刷新', tone: 'idle',
        headline: `已刷新 ${counts.refreshed} 张确认旧图。`, success: true, canRetry: false,
      };
    }
    return {
      label: '发现旧图', tone: 'warning',
      headline: `本轮发现 ${counts.detected} 张确认旧图，已刷新 ${counts.refreshed} 张。`,
      success: false, canRetry: true,
    };
  }
  if (counts.unverified > 0) {
    return {
      label: '未能全部验证', tone: 'warning',
      headline: `本轮有 ${counts.unverified} 项未能验证展示图。`, success: false, canRetry: true,
    };
  }
  if (counts.checked === 0 && counts.fresh === 0) {
    return {
      label: '无巡检对象', tone: 'idle', headline: '本轮没有需要巡检的影片。', success: false, canRetry: false,
    };
  }
  return {
    label: '未发现旧图', tone: 'idle',
    headline: `本轮巡检完成，未发现旧缩略图（检查 ${counts.checked} 部）。`, success: true, canRetry: false,
  };
}

/**
 * Projects the existing status query and its adopted round into this round's audit view.
 * A running round never borrows the previous run's audit result.
 */
export function thumbAuditView(
  data: BridgeWithThumbAudit | undefined,
  round: Round | null | undefined,
  busy: boolean,
): ThumbAuditView {
  const preRunCache = data?.thumb_audit_status?.cache ?? undefined;
  const requirements = thumbAuditRequirements(undefined, data);
  const running = Boolean(busy || round?.running || round?.key.startsWith('pending:'));
  if (running) {
    return {
      kind: 'running', cache: preRunCache, detail: preRunCache?.note ?? '', undetectable: false,
      state: {
        label: '巡检中', tone: 'active',
        headline: '正在同步并巡检缩略图，本轮结果完成后显示，不沿用上次。',
        success: false, canRetry: false,
      },
      requirements, checkedPaths: preRunCache?.checked ?? [],
    };
  }
  if (!round) {
    const undetectable = preRunCache?.mounted === false || preRunCache?.unreadable === true;
    return {
      kind: 'no-run', cache: preRunCache, detail: preRunCache?.note ?? '', undetectable,
      state: undetectable
        ? { label: '无法检测', tone: 'error', headline: '当前环境无法检测旧缩略图', success: false, canRetry: false }
        : {
          label: '待巡检', tone: 'idle',
          headline: '缩略图巡检随同步执行；同步结束后显示本轮检测数、确认旧图数、已刷新数、失败数和未能验证数。',
          success: false, canRetry: false,
        },
      requirements, checkedPaths: preRunCache?.checked ?? [],
    };
  }
  const run = data?.last_run as BridgeRunWithThumbAudit | null | undefined;
  const expectedKey = run ? runKey(run) : undefined;
  const roundKey = round.key.startsWith('run:') ? round.key.slice(4) : undefined;
  if (!run || (roundKey && expectedKey && roundKey !== expectedKey)) {
    return {
      kind: 'no-record', cache: preRunCache, detail: '', undetectable: false,
      state: { label: '等待本轮结果', tone: 'idle', headline: '等待本轮同步的缩略图巡检结果。', success: false, canRetry: false },
      requirements, checkedPaths: preRunCache?.checked ?? [],
    };
  }
  const result = run.thumb_audit;
  if (!result || typeof result !== 'object' || Array.isArray(result)) {
    return {
      kind: 'no-record', cache: preRunCache, detail: '', undetectable: false,
      state: {
        label: '无巡检记录', tone: 'idle',
        headline: '本轮同步记录没有缩略图巡检结果（旧记录或本次未执行）。',
        success: false, canRetry: false,
      },
      requirements, checkedPaths: preRunCache?.checked ?? [],
    };
  }
  const cache = result.cache ?? preRunCache;
  const counts = thumbAuditCounts(result);
  const categories = thumbAuditCategories(result);
  const undetectable = thumbAuditUndetectable(result, cache);
  return {
    kind: 'result', result, cache, detail: result.error ? result.error : cache?.note ?? '', undetectable,
    counts, categories, items: thumbAuditItems(result),
    state: resultState(result, counts, undetectable),
    requirements, checkedPaths: cache?.checked ?? [],
  };
}
