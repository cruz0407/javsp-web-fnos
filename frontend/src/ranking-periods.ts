import type { Source } from './types';

const labels: Record<string, string> = { daily: '日榜', weekly: '周榜', monthly: '月榜', all: '总榜', '': '单期' };
const monthPattern = /^(\d{4})-(\d{2})$/;

/** Return a strict YYYY-MM period, or null when the value is not a month. */
export function monthPeriod(value: string | null | undefined) {
  if (typeof value !== 'string') return null;
  const match = monthPattern.exec(value);
  if (!match) return null;
  const year = Number(match[1]);
  const month = Number(match[2]);
  return year >= 2000 && year <= 2100 && month >= 1 && month <= 12 ? `${match[1]}-${match[2]}` : null;
}

/** The published months, deduplicated and newest first. Invalid values are ignored. */
export function monthlyPeriods(periods: readonly string[]) {
  const months = new Set<string>();
  for (const value of periods) {
    const month = monthPeriod(value);
    if (month) months.add(month);
  }
  return [...months].sort((left, right) => right.localeCompare(left));
}

/** Periods in picker order: months newest first, other boards keep their server order. */
export function periodOptions(source: Pick<Source, 'periods'>) {
  const months = monthlyPeriods(source.periods);
  return months.length > 0 && months.length === new Set(source.periods).size ? months : [...source.periods];
}

export function isMonthlySource(source: Pick<Source, 'periods'>) {
  const months = monthlyPeriods(source.periods);
  return months.length > 0 && months.length === new Set(source.periods).size;
}

/**
 * Default the monthly source to the newest published month. Other sources keep
 * the server's default and fall back to their first period.
 */
export function defaultPeriod(source: Pick<Source, 'periods' | 'default_period'>) {
  const periods = periodOptions(source);
  if (isMonthlySource(source)) return periods[0];
  return source.default_period && periods.includes(source.default_period) ? source.default_period : periods[0];
}

/** Keep a valid deep link; otherwise use that source's default period. */
export function resolvePeriod(source: Pick<Source, 'periods' | 'default_period'>, requested: string | null | undefined) {
  const periods = periodOptions(source);
  return requested && periods.includes(requested) ? requested : defaultPeriod(source);
}

export function periodLabel(period: string) {
  const month = monthPeriod(period);
  if (month) return `${month.slice(0, 4)}年${Number(month.slice(5))}月`;
  return Object.hasOwn(labels, period) ? labels[period] : period;
}

/** Both ranking requests carry the same source/period, so cache keys cannot mix months. */
export function rankingPaths(source: string, period: string) {
  const query = new URLSearchParams({ source, period });
  return {
    path: `/api/discovery/rankings?${query}`,
    firstPagePath: `/api/discovery/rankings/first-page?${query}`,
  };
}
