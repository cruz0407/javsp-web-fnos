// Pure helpers for the download-manager job list: timely progress polling and
// local-record clearing rules. Kept free of React for node:test coverage.

export const JOBS_PATH = '/api/download-manager/jobs';
export const TERMINAL_STATUSES = ['local_done', 'failed', 'cancelled'];
export const RECOVERY_SCRAPE_STATUSES = ['submitting', 'needs_review'];
export const JOB_LIST_REFRESH_QUERY = 'refresh=active';
export const ACTIVE_POLL_MS = 2000;
export const IDLE_POLL_MS = 8000;
export const MAX_CLEAR_BATCH = 1000;

export type JobLike = {
  status: string;
  scrape?: { status?: string };
  service_mismatch?: boolean;
  unowned?: boolean;
};

export function isTerminalStatus(status: string): boolean {
  return TERMINAL_STATUSES.includes(status);
}

/** Records with an in-flight or review-pending scrape must never be cleared. */
export function isRecoveryProtected(job: JobLike): boolean {
  return RECOVERY_SCRAPE_STATUSES.includes(job.scrape?.status || '');
}

/**
 * Terminal local records without a pending scrape reconciliation are clearable;
 * records from another or an unowned service may be explicitly archived even
 * while their last known status was active.
 */
export function isJobClearable(job: JobLike): boolean {
  if (isRecoveryProtected(job)) return false;
  return isTerminalStatus(job.status) || Boolean(job.service_mismatch || job.unowned);
}

export function activeJobCount(jobs: JobLike[]): number {
  return jobs.filter(job => !isTerminalStatus(job.status)).length;
}

/** The list path only asks for an active refresh when an active job exists. */
export function jobListPath(active: number): string {
  return active > 0 ? `${JOBS_PATH}?${JOB_LIST_REFRESH_QUERY}` : JOBS_PATH;
}

/** ~2s while active, idle cadence otherwise, backed off on consecutive errors. */
export function jobsPollDelay(active: number, failureCount: number): number {
  const base = active > 0 ? ACTIVE_POLL_MS : IDLE_POLL_MS;
  const failures = Math.max(0, Math.min(Math.floor(failureCount || 0), 3));
  return base * 2 ** failures;
}

export function clearableJobs<T extends JobLike>(jobs: T[]): T[] {
  return jobs.filter(isJobClearable);
}

/** Splits an explicit id snapshot into backend-safe batches (at most 1000). */
export function chunkIds(ids: string[], size = MAX_CLEAR_BATCH): string[][] {
  const limit = Math.max(1, Math.floor(size || MAX_CLEAR_BATCH));
  const batches: string[][] = [];
  for (let offset = 0; offset < ids.length; offset += limit) {
    batches.push(ids.slice(offset, offset + limit));
  }
  return batches;
}
