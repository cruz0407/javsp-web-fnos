import { ApiError } from './api.ts';

export type ImageSearchSettings = {
  enabled: boolean;
  index_present?: boolean;
};

export const imageSearchSettingsPath = '/api/image-search/settings';

/** Only an explicit persisted true enables the feature; everything else is off. */
export function imageSearchEnabled(settings?: Partial<ImageSearchSettings> | null): boolean {
  return settings?.enabled === true;
}

/**
 * Navigation visibility for the image-search entry. An explicit disabled
 * setting hides the entry; a legacy backend without the settings endpoint
 * (404) keeps the original entry so pre-switch deployments still work.
 * While loading or on other errors the safe default is hidden.
 */
export function imageSearchNavigationVisible(settings: Partial<ImageSearchSettings> | null | undefined, error?: unknown): boolean {
  if (settings !== undefined && settings !== null) return imageSearchEnabled(settings);
  return error instanceof ApiError && error.status === 404;
}

export type ImageSearchPageMode = 'loading' | 'error' | 'disabled' | 'enabled';

export function imageSearchPageMode(
  settings: Partial<ImageSearchSettings> | null | undefined,
  error?: unknown,
  pending = false,
): ImageSearchPageMode {
  if (settings !== undefined && settings !== null) return imageSearchEnabled(settings) ? 'enabled' : 'disabled';
  if (pending) return 'loading';
  if (error instanceof ApiError && error.status === 404) return 'enabled';
  return 'error';
}

/**
 * Filters the shared navigation for role and image-search visibility. The same
 * result feeds the desktop sidebar, the mobile drawer and the bottom nav, so a
 * hidden image-search entry is hidden on both desktop and mobile.
 */
export function navigationLinks<T extends { to: string; admin?: boolean }>(
  links: readonly T[],
  role: string,
  imageSearchVisible: boolean,
): T[] {
  return links.filter(link => (!link.admin || role === 'admin') && (link.to !== '/image-search' || imageSearchVisible));
}

/** Second confirmation for manual index cleanup: disabled feature + explicit check. */
export function canConfirmImageSearchCleanup(enabled: boolean, confirmed: boolean, busy = false): boolean {
  return !enabled && confirmed && !busy;
}