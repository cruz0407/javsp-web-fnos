import assert from 'node:assert/strict';
import { test } from 'node:test';
import { trackSucceededTasks } from '../src/features/scrape/model.ts';

void test('a single succeeded task is reported as landed without waiting for its batch', () => {
  const initial = new Map([['a', 'queued'], ['b', 'queued'], ['preview', 'queued']]);
  const first = trackSucceededTasks(initial, [
    { id: 'a', status: 'running' }, { id: 'b', status: 'queued' }, { id: 'preview', status: 'queued' },
  ]);
  assert.equal(first.landed, false);
  const second = trackSucceededTasks(first.next, [
    { id: 'a', status: 'succeeded' }, { id: 'b', status: 'queued' }, { id: 'preview', status: 'running' },
  ]);
  assert.equal(second.landed, true);
  // The rest of the batch is still queued/running when the film lands.
  // Auxiliary tasks (paired preview, scan) do not add a library film record.
  const third = trackSucceededTasks(second.next, [
    { id: 'a', status: 'succeeded' }, { id: 'b', status: 'queued' }, { id: 'preview', status: 'succeeded', task_type: 'preview' },
  ]);
  assert.equal(third.landed, false);
  const scan = trackSucceededTasks(new Map([['scan', 'running']]), [{ id: 'scan', status: 'succeeded', task_type: 'scan' }]);
  assert.equal(scan.landed, false);
});
