import assert from 'node:assert/strict';
import { test } from 'node:test';
import type { Task } from '../src/types.ts';
import {
  WORKFLOW_STATE_LABELS, normalizeWorkflow, workflowCurrent, workflowForTask, workflowNodeAriaLabel,
  workflowNodeTip, workflowProgressLabel, workflowStages, workflowStateLabel,
  type TaskWorkflow,
} from '../src/organize/workflow.ts';

const makeTask = (partial: Partial<Task> & { status: string }): Task => ({
  id: 'T-1', ...partial,
} as Task);

function scrapeRunning(): Task {
  return makeTask({
    status: 'running',
    task_type: 'scrape',
    started_at: '2026-12-25T10:00:00+08:00',
    preview_gap: true,
    preview_status: 'running',
    preview_stage: 'extract',
    frames_done: 12,
    frames_total: 40,
    preview_columns: 4,
    progress: {
      metadata: { dvdid: 'ABC-123', title: '并行测试' },
      crawlers: { 'javsp.web.javbus': '完成', 'javsp.web.javdb': '完成' },
      stages: {
        concurrent: { done: 2, total: 2, percent: 100 },
        summary: { done: 1, total: 1, percent: 100 },
        images: { done: 9, total: 13, percent: 69 },
      },
      images: {
        cover_status: 'completed', fanart_done: 8, fanart_total: 12, fanart_status: 'downloading', failed: false, errors: [],
      },
      output: { save_dir: '/media/ABC-123' },
      copy: { status: 'disabled' },
    },
  });
}

void test('each workflow state has an explicit text label, never colour-only', () => {
  assert.deepEqual(Object.keys(WORKFLOW_STATE_LABELS).sort(), ['cancelled', 'done', 'failed', 'pending', 'running', 'skipped']);
  assert.equal(workflowStateLabel('running'), '进行中');
  assert.equal(workflowStateLabel('failed'), '失败');
  assert.equal(workflowStateLabel('skipped'), '已跳过');
  assert.equal(workflowStateLabel('unknown' as never), '未开始');
});

void test('normalizeWorkflow accepts the backend projection and rejects malformed payloads', () => {
  const backend = normalizeWorkflow({
    version: 1, kind: 'scrape', current: 'preview',
    nodes: [
      { id: 'metadata', label: '元数据抓取', state: 'done' },
      { id: 'images', label: '图片下载', state: 'done', group: 'media', progress: { done: 9, total: 13, percent: 69 } },
      { id: 'preview', label: '预览抽帧', state: 'running', group: 'media', frames_done: 12, frames_total: 40, columns: 4 },
      { id: 'organize', label: '整理输出', state: 'pending' },
    ],
    groups: [{ id: 'media', label: '并行处理', nodes: ['images', 'preview'] }],
  });
  assert(backend);
  assert.equal(backend.kind, 'scrape');
  assert.equal(backend.current, 'preview');
  assert.deepEqual(backend.groups, [{ id: 'media', label: '并行处理', nodes: ['images', 'preview'] }]);
  assert.equal(backend.nodes[2].state, 'running');
  assert.equal(normalizeWorkflow(null), null);
  assert.equal(normalizeWorkflow({ nodes: 'nope' }), null);
  assert.equal(normalizeWorkflow({ nodes: [] }), null);
  assert.equal(normalizeWorkflow({ nodes: [{ id: '', label: '' }] }), null);
  const coerced = normalizeWorkflow({ kind: 'copy', nodes: [{ id: 'copy', label: '补抓简介', state: 'weird' }] });
  assert.equal(coerced?.nodes[0].state, 'pending');
});

void test('workflowStages renders a real split/join parallel block and falls back to group fields', () => {
  const workflow: TaskWorkflow = {
    kind: 'scrape',
    nodes: [
      { id: 'identify', label: '识别影片', state: 'done' },
      { id: 'images', label: '图片下载', state: 'done', group: 'media' },
      { id: 'preview', label: '预览抽帧', state: 'running', group: 'media' },
      { id: 'organize', label: '整理输出', state: 'pending' },
    ],
  };
  const stages = workflowStages(workflow);
  assert.deepEqual(stages.map(stage => stage.type), ['node', 'parallel', 'node']);
  const parallel = stages[1];
  assert.equal(parallel.type, 'parallel');
  if (parallel.type === 'parallel') {
    assert.deepEqual(parallel.nodes.map(node => node.id), ['images', 'preview']);
    assert.equal(parallel.group.id, 'media');
  }
});

void test('workflowForTask prefers structured backend workflow over local derivation', () => {
  const task = makeTask({
    status: 'running', task_type: 'scrape', preview_gap: true,
    workflow: {
      version: 1, kind: 'scrape', current: 'copy',
      nodes: [
        { id: 'copy', label: '后端节点', state: 'running', detail: '来自后端' },
        { id: 'complete', label: '完成', state: 'pending' },
      ],
    },
  });
  const workflow = workflowForTask(task);
  assert.equal(workflow?.current, 'copy');
  assert.equal(workflow?.nodes[0].label, '后端节点');
});

void test('running scrape task derives images and preview as parallel branches with frames progress', () => {
  const workflow = workflowForTask(scrapeRunning());
  assert(workflow);
  assert.equal(workflow.kind, 'scrape');
  const nodes = new Map(workflow.nodes.map(node => [node.id, node]));
  assert.equal(nodes.get('images')?.state, 'running');
  assert.equal(nodes.get('images')?.progress?.done, 9);
  assert.equal(nodes.get('preview')?.state, 'running');
  assert.equal(nodes.get('preview')?.frames_done, 12);
  assert.equal(nodes.get('preview')?.frames_total, 40);
  assert.equal(nodes.get('organize')?.state, 'pending');
  assert.equal(nodes.get('complete')?.state, 'pending');
  assert.deepEqual(workflow.groups, [{ id: 'media', label: '并行处理', nodes: ['images', 'preview'] }]);
  assert.equal(workflow.current, 'images');
  assert.equal(nodes.get('preview')?.group, 'media');
  const stages = workflowStages(workflow);
  assert.equal(stages.some(stage => stage.type === 'parallel'), true);
});

void test('preview running makes preview the current step until the join completes', () => {
  const task = scrapeRunning();
  task.progress = {
    ...task.progress,
    stages: {
      concurrent: { done: 2, total: 2, percent: 100 },
      summary: { done: 1, total: 1, percent: 100 },
      images: { done: 13, total: 13, percent: 100 },
    },
    images: {
      cover_status: 'completed', cover_done: 1, fanart_done: 12, fanart_total: 12,
      fanart_status: 'completed', failed: false, errors: [],
    },
  };
  const workflow = workflowForTask(task);
  const nodes = new Map(workflow!.nodes.map(node => [node.id, node]));
  assert.equal(nodes.get('images')?.state, 'done');
  assert.equal(nodes.get('preview')?.state, 'running');
  assert.equal(nodes.get('organize')?.state, 'pending');
  assert.equal(workflow!.current, 'preview');
  assert.match(nodes.get('preview')?.detail || '', /抽帧中 12\/40 帧/);
});

void test('succeeded scrape task completes every node and includes task timestamps', () => {
  const task = scrapeRunning();
  task.status = 'succeeded';
  task.finished_at = '2026-12-25T10:01:00+08:00';
  task.preview_status = 'done';
  task.preview_stage = 'done';
  task.progress = {
    ...task.progress,
    images: {
      cover_status: 'completed', fanart_done: 12, fanart_total: 12, fanart_status: 'completed', failed: false, errors: [],
    },
  };
  task.file_organizer = { organized_files: ['/media/ABC-123/ABC-123.mp4'], generated_files: [] };
  const workflow = workflowForTask(task)!;
  const nodes = new Map(workflow.nodes.map(node => [node.id, node]));
  for (const id of ['identify', 'metadata', 'images', 'preview', 'organize', 'complete']) {
    assert.equal(nodes.get(id)?.state, 'done', id);
  }
  assert.equal(workflow.current, 'complete');
  assert.equal(nodes.get('complete')?.finished_at, '2026-12-25T10:01:00+08:00');
  assert.equal(workflowStages(workflow).some(stage => stage.type === 'parallel'), true);
});

void test('image failure stays actionable on a succeeded task', () => {
  const task = scrapeRunning();
  task.status = 'succeeded';
  task.image_retry_available = true;
  task.preview_status = 'done';
  task.progress = {
    ...task.progress,
    images: {
      cover_status: 'failed', fanart_done: 0, fanart_total: 3, fanart_status: 'failed', failed: true,
      errors: [{ kind: 'cover', error: '封面下载失败：远程服务器返回 502' }],
    },
  };
  const workflow = workflowForTask(task)!;
  const images = workflow.nodes.find(node => node.id === 'images')!;
  assert.equal(images.state, 'failed');
  assert.equal(images.retryable, true);
  assert.equal(images.error, '封面：封面下载失败：远程服务器返回 502');
  const label = workflowNodeAriaLabel(images);
  assert.match(label, /图片下载：失败/);
  assert.match(label, /封面下载失败/);
  assert.equal(workflow.nodes.find(node => node.id === 'complete')?.state, 'done');
});


void test('failed preview node stays retryable with its real error while the task completes', () => {
  const task = scrapeRunning();
  task.status = 'succeeded';
  task.finished_at = '2026-12-25T10:01:00+08:00';
  task.preview_status = 'failed';
  task.preview_stage = 'failed';
  task.preview_error = '视频不含画面轨道，无法生成预览图';
  task.progress = {
    ...task.progress,
    images: {
      cover_status: 'completed', fanart_done: 12, fanart_total: 12, fanart_status: 'completed', failed: false, errors: [],
    },
  };
  const workflow = workflowForTask(task)!;
  const preview = workflow.nodes.find(node => node.id === 'preview')!;
  assert.equal(preview.state, 'failed');
  assert.equal(preview.retryable, true);
  assert.equal(preview.error, '视频不含画面轨道，无法生成预览图');
  assert.equal(workflow.nodes.find(node => node.id === 'complete')?.state, 'done');
  assert.equal(workflow.current, 'preview');
  assert.match(workflowNodeAriaLabel(preview), /预览抽帧：失败.*错误：视频不含画面轨道/);
});

void test('legacy scrape task without structured evidence degrades to a truthful linear graph', () => {
  const task = makeTask({
    status: 'succeeded', task_type: 'scrape',
    started_at: '2026-12-01T09:00:00+08:00', finished_at: '2026-12-01T09:01:00+08:00',
    progress: {}, preview_status: 'missing',
  });
  const workflow = workflowForTask(task)!;
  assert.equal(workflow.kind, 'legacy');
  assert.equal(workflow.nodes.length, 3);
  assert.equal(workflow.nodes.every(node => node.state === 'done'), true);
  assert.equal(workflow.groups, undefined);
  const failed = workflowForTask(makeTask({
    status: 'failed', task_type: 'scrape', error: '旧任务失败原因', progress: {}, preview_status: 'missing',
  }))!;
  assert.equal(failed.nodes.find(node => node.id === 'process')?.state, 'failed');
  assert.equal(failed.nodes.find(node => node.id === 'process')?.error, '旧任务失败原因');
  assert.equal(failed.current, 'process');
});

void test('scan, gap and media rows carry no film workflow', () => {
  for (const taskType of ['scan', 'gap', 'media']) {
    assert.equal(workflowForTask(makeTask({ status: 'running', task_type: taskType })), null);
  }
});

void test('copy task renders copy and preview as parallel branches; old copy task omits unrecorded preview', () => {
  const running = makeTask({
    status: 'running', task_type: 'copy', preview_gap: true,
    preview_status: 'running', frames_done: 4, frames_total: 40,
    progress: { copy: { status: 'running' } },
  });
  const workflow = workflowForTask(running)!;
  assert.equal(workflow.kind, 'copy');
  assert.deepEqual(workflow.groups, [{ id: 'media', label: '并行处理', nodes: ['copy', 'preview'] }]);
  const nodes = new Map(workflow.nodes.map(node => [node.id, node]));
  assert.equal(nodes.get('copy')?.state, 'running');
  assert.equal(nodes.get('preview')?.state, 'running');
  assert.equal(workflow.current, 'copy');

  const old = workflowForTask(makeTask({
    status: 'succeeded', task_type: 'copy', preview_status: 'missing',
    progress: { copy: { status: 'success' } },
  }))!;
  assert.equal(old.nodes.some(node => node.id === 'preview'), false);
  assert.equal(old.groups, undefined);
  assert.equal(old.nodes.find(node => node.id === 'copy')?.state, 'done');
});

void test('artwork repair pairs image repair with preview extraction as a split/join group', () => {
  const workflow = workflowForTask(makeTask({
    status: 'running', task_type: 'artwork_repair', preview_gap: true,
    preview_status: 'running', frames_done: 8, frames_total: 40,
    progress: {},
  }))!;
  assert.equal(workflow.kind, 'artwork_repair');
  assert.deepEqual(workflow.groups, [{ id: 'media', label: '并行处理', nodes: ['artwork', 'preview'] }]);
  const stages = workflowStages(workflow);
  const parallel = stages.find(stage => stage.type === 'parallel');
  assert(parallel && parallel.type === 'parallel');
  if (parallel && parallel.type === 'parallel') {
    assert.deepEqual(parallel.nodes.map(node => node.id), ['artwork', 'preview']);
  }
});

void test('accessibility labels and tooltips expose state, counts, errors and times', () => {
  const node = {
    id: 'preview', label: '预览抽帧', state: 'running' as const, detail: '抽帧中 12/40 帧',
    frames_done: 12, frames_total: 40, columns: 4,
  };
  const label = workflowNodeAriaLabel(node);
  assert.match(label, /^预览抽帧：进行中/);
  assert.match(label, /抽帧 12\/40/);
  assert.equal(workflowProgressLabel(node), '12/40 帧');
  const tip = workflowNodeTip({ ...node, started_at: '2026-12-25T10:00:00+08:00' });
  assert.match(tip, /预览抽帧 · 进行中/);
  assert.match(tip, /开始 2026-12-25/);
  const failed = {
    id: 'images', label: '图片下载', state: 'failed' as const, error: '封面下载失败',
    progress: { done: 1, total: 3, percent: 33 }, retryable: true,
  };
  assert.match(workflowNodeAriaLabel(failed), /失败.*错误：封面下载失败.*1\/3/);
  assert.match(workflowNodeTip(failed), /错误：封面下载失败/);
  assert.equal(workflowProgressLabel(failed), '1/3');
});

void test('workflowCurrent picks the running node, then failure/cancellation, then last done', () => {
  assert.equal(workflowCurrent({
    kind: 'x', nodes: [
      { id: 'a', label: 'A', state: 'done' },
      { id: 'b', label: 'B', state: 'failed' },
    ],
  })?.id, 'b');
  assert.equal(workflowCurrent({
    kind: 'x', nodes: [
      { id: 'a', label: 'A', state: 'done' },
      { id: 'b', label: 'B', state: 'pending' },
    ],
  })?.id, 'a');
});
