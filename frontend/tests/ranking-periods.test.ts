import assert from 'node:assert/strict';
import { test } from 'node:test';
import { defaultPeriod, isMonthlySource, monthPeriod, monthlyPeriods, periodLabel, periodOptions, rankingPaths, resolvePeriod } from '../src/ranking-periods.ts';

const monthly = { periods: ['2026-02', '2025-12', '2026-11', '2026-11'], default_period: '2026-02' };
const weekly = { periods: ['all'], default_period: 'all' };
const javlibrary = { periods: ['monthly', 'all'], default_period: 'monthly' };

void test('month periods are strict, deduplicated, and newest first', () => {
  assert.equal(monthPeriod('2026-11'), '2026-11');
  for (const value of ['2026-1', '2026-13', '2026-00', '1999-12', '2101-01', '2026/11', ' 2026-11', '', null, undefined]) {
    assert.equal(monthPeriod(value), null);
  }
  assert.deepEqual(monthlyPeriods(['2026-02', '2026-13', '2026-1', '2025-12', '2026-11', '2026-11']), ['2026-11', '2026-02', '2025-12']);
  assert.deepEqual(periodOptions(monthly), ['2026-11', '2026-02', '2025-12']);
  assert.deepEqual(periodOptions(javlibrary), ['monthly', 'all']);
  assert.equal(isMonthlySource(monthly), true);
  assert.equal(isMonthlySource(javlibrary), false);
});

void test('the monthly source defaults to the newest published month and keeps valid deep links', () => {
  assert.equal(defaultPeriod(monthly), '2026-11');
  assert.equal(defaultPeriod(weekly), 'all');
  assert.equal(defaultPeriod(javlibrary), 'monthly');
  assert.equal(resolvePeriod(monthly, '2025-12'), '2025-12');
  assert.equal(resolvePeriod(monthly, '2026-09'), '2026-11');
  assert.equal(resolvePeriod(monthly, null), '2026-11');
  assert.equal(resolvePeriod(javlibrary, 'all'), 'all');
  assert.equal(resolvePeriod(javlibrary, 'weekly'), 'monthly');
  assert.equal(periodOptions({ periods: [] })[0], undefined);
  assert.equal(resolvePeriod({ periods: [] }, '2026-11'), undefined);
});

void test('period labels name the year and month without leaking past values', () => {
  assert.equal(periodLabel('2026-11'), '2026年11月');
  assert.equal(periodLabel('2026-02'), '2026年2月');
  for (const [value, label] of [['daily', '日榜'], ['weekly', '周榜'], ['monthly', '月榜'], ['all', '总榜'], ['', '单期'], ['custom', 'custom']] as const) {
    assert.equal(periodLabel(value), label);
  }
});

void test('both ranking requests carry the same encoded month', () => {
  const paths = rankingPaths('javranking_dmm_monthly', '2026-11');
  assert.equal(paths.path, '/api/discovery/rankings?source=javranking_dmm_monthly&period=2026-11');
  assert.equal(paths.firstPagePath, '/api/discovery/rankings/first-page?source=javranking_dmm_monthly&period=2026-11');
  assert.notEqual(rankingPaths('javranking_dmm_monthly', '2026-10').path, paths.path);
});
