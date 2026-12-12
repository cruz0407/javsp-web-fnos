import assert from 'node:assert/strict';
import { test } from 'node:test';
import { coverEditorAvailable } from '../src/organize/cover-scope.ts';
import type { Task } from '../src/types.ts';

const task = (values: Partial<Task>): Task => ({ id: 't', status: 'succeeded', ...values });

void test('scan parents and gap plans never own editable artwork', () => {
  assert.equal(coverEditorAvailable(task({ task_type: 'scan' })), false);
  assert.equal(coverEditorAvailable(task({ task_type: 'gap' })), false);
  assert.equal(coverEditorAvailable(undefined), false);
});

void test('single and child film tasks keep the cover editor', () => {
  assert.equal(coverEditorAvailable(task({ task_type: 'scrape' })), true);
  assert.equal(coverEditorAvailable(task({})), true);
  assert.equal(coverEditorAvailable(task({ task_type: 'preview', batch_id: 'scan-1' })), true);
});

void test('copy tasks keep the linked film editor unless the film is missing', () => {
  assert.equal(coverEditorAvailable(task({ task_type: 'copy', linked_film_id: 'film-1',
    linked_film_status: 'available' })), true);
  assert.equal(coverEditorAvailable(task({ task_type: 'copy', linked_film_status: 'missing' })), false);
});