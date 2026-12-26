import assert from 'node:assert/strict';
import { test } from 'node:test';
import {
  activeJobCount, chunkIds, clearableJobs, IDLE_POLL_MS, ACTIVE_POLL_MS, isJobClearable, isRecoveryProtected,
  isTerminalStatus, JOB_LIST_REFRESH_QUERY, jobListPath, jobsPollDelay, JOBS_PATH,
} from '../src/features/downloads/jobs.ts';

void test('terminal and recovery-protected job classification', () => {
  assert.equal(isTerminalStatus('local_done'), true);
  assert.equal(isTerminalStatus('failed'), true);
  assert.equal(isTerminalStatus('cancelled'), true);
  for (const active of ['cloud_pending', 'cloud_done', 'downloading']) {
    assert.equal(isTerminalStatus(active), false, active);
  }
  assert.equal(isRecoveryProtected({ status: 'local_done', scrape: { status: 'needs_review' } }), true);
  assert.equal(isRecoveryProtected({ status: 'failed', scrape: { status: 'submitting' } }), true);
  assert.equal(isRecoveryProtected({ status: 'local_done', scrape: { status: 'submitted' } }), false);

  assert.equal(isJobClearable({ status: 'local_done', scrape: { status: 'submitted' } }), true);
  assert.equal(isJobClearable({ status: 'failed', scrape: { status: 'failed' } }), true);
  assert.equal(isJobClearable({ status: 'cancelled', scrape: { status: 'none' } }), true);
  assert.equal(isJobClearable({ status: 'downloading', scrape: { status: 'none' } }), false);
  assert.equal(isJobClearable({ status: 'local_done', scrape: { status: 'needs_review' } }), false);
  assert.equal(isJobClearable({ status: 'local_done', scrape: { status: 'submitting' } }), false);

  const jobs = [
    { id: 'a', status: 'downloading', scrape: { status: 'none' } },
    { id: 'b', status: 'local_done', scrape: { status: 'submitted' } },
    { id: 'c', status: 'local_done', scrape: { status: 'needs_review' } },
    { id: 'd', status: 'failed', scrape: { status: 'none' } },
  ];
  assert.equal(activeJobCount(jobs), 1);
  assert.deepEqual(clearableJobs(jobs).map(job => job.id), ['b', 'd']);
});

void test('records from another or an unowned service are archivable unless scrape-protected', () => {
  assert.equal(isJobClearable({ status: 'downloading', scrape: { status: 'none' }, service_mismatch: true }), true);
  assert.equal(isJobClearable({ status: 'downloading', scrape: { status: 'none' }, unowned: true }), true);
  assert.equal(isJobClearable({ status: 'downloading', scrape: { status: 'needs_review' }, service_mismatch: true }), false);
  assert.equal(isJobClearable({ status: 'downloading', scrape: { status: 'none' } }), false);
});

void test('bulk clear id snapshots are split into batches of at most 1000', () => {
  const ids = Array.from({ length: 2001 }, (_, index) => `job-${index}`);
  const batches = chunkIds(ids);
  assert.equal(batches.length, 3);
  assert.deepEqual(batches.map(batch => batch.length), [1000, 1000, 1]);
  assert.equal(new Set(batches.flat()).size, 2001);
  assert.deepEqual(chunkIds([], 1000), []);
  assert.deepEqual(chunkIds(['a', 'b', 'c'], 2), [['a', 'b'], ['c']]);
});

void test('polling only requests active refresh when an active job exists', () => {
  assert.equal(jobListPath(0), JOBS_PATH);
  assert.equal(jobListPath(2), `${JOBS_PATH}?refresh=active`);
  assert.equal(JOB_LIST_REFRESH_QUERY, 'refresh=active');
  assert.equal(jobsPollDelay(1, 0), ACTIVE_POLL_MS);
  assert.equal(jobsPollDelay(0, 0), IDLE_POLL_MS);
  // Consecutive request failures back off but stay bounded.
  assert.equal(jobsPollDelay(1, 1), ACTIVE_POLL_MS * 2);
  assert.equal(jobsPollDelay(1, 2), ACTIVE_POLL_MS * 4);
  assert.equal(jobsPollDelay(1, 9), ACTIVE_POLL_MS * 8);
  assert.equal(jobsPollDelay(0, 1), IDLE_POLL_MS * 2);
});
