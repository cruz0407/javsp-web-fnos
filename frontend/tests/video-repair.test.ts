import assert from 'node:assert/strict';
import { test } from 'node:test';
import {
  actionLabel, activeJobs, backupJobs, batchSummaryLabel, capacityLabel, checksSummary, clearableJobs,
  eligibleBytes, eligibleItems, formatBytes, formatDuration, groupPreviewByRate,
  groupPreviewRatesByDisplay, hardwareDecodeLabel, deploymentGateLabel, hardwareEncodeLabel,
  historyJobs, isActiveJob, newRequestId, queueJobs, rateFpsLabel, repairAvailabilityNotice, repairClearConfirmText,
  repairClearSummary, repairConfirmationFields, repairSessionPollInterval,
  repairConsentText, repairDefaultNotice, repairDeploymentSummary, repairRetainNotice,
  isUnmeasuredStage, progressLabel, repairRootSourceLabel, requiresConfirm, resourceLines, skippedItems, stageLabel, statusLabel,
  statusTone, waitReasonText, yieldDetail, yieldLabel, type RepairClearResult, type RepairJob, type RepairPreview, type RepairResources, type RepairsSession,
} from '../src/video-repair.ts';

const preview: RepairPreview = {
  preview_id: 'p_1', expires_at: '2026-01-01T00:05:00Z',
  items: [
    { film_id: 'a', eligible: true, rate: '2997/100', size_bytes: 1000 },
    { film_id: 'b', eligible: true, rate: '2997/100', size_bytes: 2000 },
    { film_id: 'c', eligible: true, rate: '30000/1001', size_bytes: 3000 },
    { film_id: 'd', eligible: false, code: 'EDIT_UNSAFE', detail: '视频编辑起点非零', size_bytes: 500 },
  ],
  required_bytes: 20_000, available_bytes: 10_000, retained_bytes: 5_000,
  auto_delete_verified_backup: true, require_playback: false, policy_version: 3,
};

test('preview helpers separate eligible/skipped and group by exact rate', () => {
  assert.equal(eligibleItems(preview).length, 3);
  assert.equal(skippedItems(preview).length, 1);
  assert.equal(skippedItems(preview)[0].code, 'EDIT_UNSAFE');
  const groups = groupPreviewByRate(preview.items);
  assert.deepEqual(groups.map(g => [g.rate, g.count, g.bytes]), [['2997/100', 2, 3000], ['30000/1001', 1, 3000]]);
});

test('dialog notices and consent wording reflect 325 auto-delete vs retain', () => {
  assert.match(repairDefaultNotice, /快速校验不逐帧解码/);
  assert.match(repairDefaultNotice, /保留原片备份/);
  assert.match(repairRetainNotice, /保留原片备份/);
  assert.doesNotMatch(repairRetainNotice, /自动删除/);
  // 340: one single consent checkbox text must still cover stop + failure backup + policy.
  for (const autoDelete of [true, false]) {
    const consent = repairConsentText(autoDelete);
    assert.match(consent, /停止该片的播放、下载和整理/);
    assert.match(consent, /修复失败会保留原片备份/);
  }
  assert.match(repairConsentText(true), /快速校验成功也不自动删除备份/);
  assert.match(repairConsentText(false), /本模式成功后也保留备份/);
});

test('340: display fps is human readable, merged by rounded value, and keeps exact group helper', () => {
  assert.equal(rateFpsLabel('2997/100'), '29.97 fps');
  assert.equal(rateFpsLabel('30000/1001'), '29.97 fps');
  const derived = rateFpsLabel('258993600000/8641839451');
  assert.equal(derived, '≈29.97 fps');
  assert.doesNotMatch(derived, /258993600000|8641839451|\//);
  assert.equal(rateFpsLabel(''), '未确认');
  assert.equal(rateFpsLabel('0/0'), '未确认');
  assert.equal(rateFpsLabel('not-a-rate'), '未确认');

  const mixed: RepairPreview = {
    ...preview,
    items: [
      { film_id: 'a', eligible: true, rate: '2997/100', size_bytes: 1000 },
      { film_id: 'b', eligible: true, rate: '30000/1001', size_bytes: 2000 },
      { film_id: 'c', eligible: true, rate: '258993600000/8641839451', size_bytes: 3000 },
      { film_id: 'd', eligible: true, rate: '258993600000/8641839451', size_bytes: 4000 },
      { film_id: 'e', eligible: false, code: 'EDIT_UNSAFE', size_bytes: 500 },
    ],
  };
  // Backend grouping stays exact (three distinct rationals, never merged).
  assert.deepEqual(groupPreviewByRate(mixed.items).map(g => [g.rate, g.count]), [
    ['258993600000/8641839451', 2], ['2997/100', 1], ['30000/1001', 1],
  ]);
  // Display grouping merges by rendered fps and marks the derived rate approximate.
  const display = groupPreviewRatesByDisplay(mixed.items);
  assert.equal(display.length, 1);
  assert.equal(display[0].label, '≈29.97 fps');
  assert.equal(display[0].count, 4);
  assert.deepEqual(display[0].rates, ['258993600000/8641839451', '2997/100', '30000/1001']);
  assert.equal(eligibleBytes(mixed.items), 10_000);
});

test('340: one confirmation maps to all three backend booleans without weakening gates', () => {
  assert.deepEqual(repairConfirmationFields(true, true), {
    confirm_backup: true, confirm_stopped: true, confirm_auto_delete: true,
  });
  assert.deepEqual(repairConfirmationFields(true, false), {
    confirm_backup: true, confirm_stopped: true, confirm_auto_delete: false,
  });
  for (const autoDelete of [true, false]) {
    assert.deepEqual(repairConfirmationFields(false, autoDelete), {
      confirm_backup: false, confirm_stopped: false, confirm_auto_delete: false,
    });
  }
});

test('formatting and labels are stable', () => {
  assert.equal(formatBytes(0), '0 B');
  assert.equal(formatBytes(1536), '1.5 KiB');
  assert.equal(formatBytes(5 * 1024 ** 3), '5.0 GiB');
  assert.equal(formatDuration(null), '估算中');
  assert.equal(formatDuration(65), '1 分 5 秒');
  assert.equal(stageLabel('verify'), '快速校验');
  assert.equal(stageLabel('output_digest'), '计算候选摘要');
  assert.equal(stageLabel('backup_digest'), '复读校验备份');
  assert.equal(stageLabel('post_verify'), '替换后快速校验');
  assert.equal(stageLabel('cleaning'), '清理备份');
  // 354: cleaning shows its own stage without the stale percentage or overall bar.
  assert.equal(isUnmeasuredStage('cleaning'), true);
  assert.equal(isUnmeasuredStage('verify'), false);
  assert.equal(progressLabel({ stage: 'verify', stage_pct: 42, overall_pct: 52 }), '快速校验 42% · 总进度约 52%');
  assert.equal(progressLabel({ stage: 'cleaning', stage_pct: 0, overall_pct: 99 }), '清理备份中…');
  assert.doesNotMatch(progressLabel({ stage: 'cleaning', stage_pct: 0, overall_pct: 99 }), /原子替换|总进度约|99%/);
  const quick = checksSummary({ quick: true, passed: true, presentation_frames: 85, candidate_frames: 0 }).join(' ');
  assert.match(quick, /展示 85 帧/);
  assert.doesNotMatch(quick, /全片验证通过|解码帧数|载荷一致/);
  assert.equal(statusLabel('success_retained'), '已完成（备份保留）');
  assert.equal(statusLabel('cleanup_failed'), '清理备份失败');
  assert.equal(statusTone('failed'), 'danger');
  assert.equal(statusTone('success'), 'ok');
  assert.equal(actionLabel('restore'), '恢复原片');
  assert.equal(actionLabel('resume'), '恢复');
  assert.equal(requiresConfirm('cleanup'), true);
  assert.equal(requiresConfirm('pause'), false);
  assert.equal(batchSummaryLabel('partial'), '部分完成');
  assert.ok(newRequestId().length >= 8);
});

test('job grouping and active/backup selection', () => {
  const jobs: RepairJob[] = [
    { id: 'j1', batch_id: 'b1', film_id: 'f1', version: 1, status: 'running', stage: 'verify', stage_done: 1, stage_total: 2, stage_pct: 50, overall_pct: 40, attempt: 1, code: '', backup_state: 'none', allowed_actions: [] },
    { id: 'j2', batch_id: 'b1', film_id: 'f2', version: 2, status: 'success', stage: 'cleaning', stage_done: 1, stage_total: 1, stage_pct: 100, overall_pct: 100, attempt: 1, code: '', backup_state: 'deleted', allowed_actions: [] },
    { id: 'j3', batch_id: 'b1', film_id: 'f3', version: 3, status: 'success_retained', stage: 'cleaning', stage_done: 1, stage_total: 1, stage_pct: 100, overall_pct: 100, attempt: 1, code: '', backup_state: 'ready', backup_bytes: 100, allowed_actions: ['restore', 'cleanup'] },
  ];
  assert.deepEqual(activeJobs(jobs).map(j => j.id), ['j1']);
  assert.equal(queueJobs(jobs).length, 1);
  assert.equal(historyJobs(jobs).length, 2);
  assert.equal(backupJobs(jobs, {}).length, 1);
  assert.equal(isActiveJob(jobs[0]), true);
  assert.equal(isActiveJob(jobs[1]), false);
});

test('resource and hardware capability presentation never pretends limits', () => {
  const session = {
    available: true,
    resources: {
      priority: { requested: 'low', observed: 'nice=19', state: 'applied' },
      nice: { requested: '19', observed: '19', state: 'applied' },
      io_priority: { requested: 'idle', observed: 'idle', state: 'applied' },
      cgroup: { requested: 'off', observed: 'none', state: 'off', reason: '未提供委派叶组' },
      adaptive_yield: { requested: 'on', observed: 'system', state: 'applied' },
      cpu_cap: { requested: 'off', observed: 'off', state: 'off' },
      io_cap: { requested: 'off', observed: 'off', state: 'off' },
      rss_watch: { requested: '512 MiB', observed: 'monitor-only', state: 'unverified' },
      summary: '低优先级 · 全天可运行', yielding: true,
    },
    hardware: {
      decode: { requested: 'auto', available: false, backend: 'cpu', state: 'unsupported', reason: '未发现 /dev/dri/renderD*', h264: false, hevc_main8: false, hevc_main10: false, av1: false },
      encode: { requested: 'off', available: false, enabled: false, state: 'unsupported', reason: '未发现 VAAPI 渲染设备' },
    },
    policy: { enabled: true },
    queue: { wait_reason: '' },
  } as unknown as RepairsSession;
  assert.equal(capacityLabel(session.resources), '低优先级 · 全天可运行');
  assert.equal(resourceLines(session.resources).length, 7);
  const lines = resourceLines(session.resources);
  assert.equal(lines[1].item.state, 'applied');
  assert.equal(lines[4].item.requested, 'off');
  assert.match(hardwareDecodeLabel(session.hardware), /回退 CPU/);
  assert.match(hardwareEncodeLabel(session.hardware), /未开放/);
  const hwAvailable = {
    decode: { ...session.hardware.decode, available: true, device: '/dev/dri/renderD128', backend: 'vaapi', h264: true, hevc_main8: true, state: 'applied' },
    encode: { requested: 'off', available: true, enabled: false, backends: ['h264_vaapi'], state: 'available' },
  };
  assert.match(hardwareDecodeLabel(hwAvailable), /VAAPI 硬解可用/);
  assert.match(hardwareDecodeLabel(hwAvailable), /HEVC Main10 未确认/);
  assert.match(hardwareDecodeLabel(hwAvailable), /仅手动清理/);
  assert.match(hardwareEncodeLabel(hwAvailable), /有损转换模式本版本未开放/);
  assert.equal(waitReasonText(session), '');
  assert.deepEqual(checksSummary({ passed: true, decode_backend: 'cpu', source_frames: 10, candidate_frames: 10 }).length, 3);
});

test('348 yield labels explain other-app pressure and idle without stacking details', () => {
  const baseResources: RepairResources = {
    priority: { requested: 'low', observed: 'nice=19', state: 'applied' },
    nice: { requested: '19', observed: '19', state: 'applied' },
    io_priority: { requested: 'idle', observed: 'idle', state: 'applied' },
    cgroup: { requested: 'off', observed: 'none', state: 'off' },
    adaptive_yield: { requested: 'on', observed: 'system', state: 'applied' },
    cpu_cap: { requested: 'off', observed: 'off', state: 'off' },
    io_cap: { requested: 'off', observed: 'off', state: 'off' },
    rss_watch: { requested: '512 MiB', observed: '最近 RSS 40.0 MiB', state: 'applied' },
    summary: '低优先级 · 已读回 nice 19 和 ionice idle', yielding: false,
  };
  const report = (over: Partial<NonNullable<RepairResources['yield']>>) => ({
    yielding: false, reason: 'idle', summary: '', scope: 'system', attribution: 'own-io-gate', sample_valid: true,
    cpu_pressure_avg10: 3.2, io_pressure_avg10: 12.4, cpu_system_some_avg10: 3.2, cpu_system_full_avg10: 0.4,
    io_system_some_avg10: 38, io_system_full_avg10: 30, other_cpu_util_pct: 8, own_io_mib_s: 55, ...over,
  });
  // Screenshot case: own sequential I/O only, low CPU → idle/normal, no yield text.
  assert.equal(yieldLabel({ ...baseResources, yielding: false, yield: report({}) }), '让步检测正常：其他应用空闲（未让出）');
  assert.match(yieldDetail({ ...baseResources, yield: report({}) }), /系统级 PSI/);
  assert.match(yieldDetail({ ...baseResources, yield: report({}) }), /本工具读写 55\.0 MiB\/s/);
  // Real I/O pressure from another app.
  const ioYield = yieldLabel({ ...baseResources, yielding: true, yield: report({ yielding: true, reason: 'io', io_pressure_avg10: 14.6, own_io_mib_s: 0.3 }) });
  assert.equal(ioYield, '正在让出：其他应用磁盘 I/O 压力 15%');
  // Real CPU pressure.
  assert.equal(yieldLabel({ ...baseResources, yielding: true, yield: report({ yielding: true, reason: 'cpu', cpu_pressure_avg10: 31.2 }) }),
    '正在让出：其他应用 CPU 压力 31%');
  // Both channels.
  assert.equal(yieldLabel({ ...baseResources, yielding: true, yield: report({ yielding: true, reason: 'cpu_io', cpu_pressure_avg10: 28, io_pressure_avg10: 22 }) }),
    '正在让出：其他应用 CPU 压力 28% / 磁盘 I/O 压力 22%');
  // Delegated cgroup attribution and missing PSI wording.
  assert.match(yieldDetail({ ...baseResources, yield: report({ scope: 'delegated-cgroup', attribution: 'self-subtracted' }) }), /委派 cgroup 自身压力已扣除/);
  assert.equal(yieldLabel({ ...baseResources, yield: report({ reason: 'unavailable', sample_valid: false }) }), '让步检测不可用：PSI 压力信号缺失');
  assert.equal(yieldLabel({ ...baseResources, yield: report({ reason: 'disabled' }) }), '自适应让步已关闭');
  assert.equal(yieldLabel({ ...baseResources, yield: report({ reason: 'pending' }) }), '让步检测：等待工具运行采样');
  assert.equal(yieldDetail({ ...baseResources, yield: report({ sample_valid: false }) }), '');
  // Older API payload without the structured report still never claims a reason.
  assert.equal(yieldLabel({ ...baseResources, yielding: false }), '');
  assert.equal(yieldLabel({ ...baseResources, yielding: true }), '正在让出：其他应用资源紧张');
});

test('327 deployment status labels distinguish UI control, explicit allow and kill switch', () => {
  assert.match(deploymentGateLabel('auto'), /管理员中心控制/);
  assert.match(deploymentGateLabel(undefined), /管理员中心控制/);
  assert.match(deploymentGateLabel('enabled'), /显式允许/);
  assert.match(deploymentGateLabel('disabled'), /强制禁用/);
  assert.match(repairRootSourceLabel('media_dir'), /自动推导（媒体目录）/);
  assert.match(repairRootSourceLabel('indexed'), /自动推导（已索引视频）/);
  assert.match(repairRootSourceLabel('env'), /部署端指定/);
  assert.match(repairRootSourceLabel('none'), /未找到/);
  const summary = repairDeploymentSummary({
    deployment: { gate: 'auto', root_source: 'media_dir' },
    resources: {}, hardware: {}, policy: {}, queue: {},
  } as unknown as RepairsSession);
  assert.match(summary, /管理员中心控制/);
  assert.match(summary, /自动推导（媒体目录）/);
});

test('355 TOOLS_UNAVAILABLE notice and poll reflect runtime recheck recovery', () => {
  const unavailable = {
    available: false, reason_code: 'TOOLS_UNAVAILABLE', reason_kind: 'timeout',
    failed_tool: 'ffmpeg', reason: '修复工具检查超时：ffmpeg', jobs: [],
  } as unknown as RepairsSession;
  assert.deepEqual(repairAvailabilityNotice(unavailable), { code: 'TOOLS_UNAVAILABLE', detail: '修复工具检查超时：ffmpeg' });
  assert.equal(repairSessionPollInterval(unavailable), 5000);
  // After the backend runtime recheck succeeds, the next API payload clears the
  // banner and stops the idle retry poll without a page reload.
  const recovered = { available: true, jobs: [] } as unknown as RepairsSession;
  assert.equal(repairAvailabilityNotice(recovered), null);
  assert.equal(repairSessionPollInterval(recovered), false);
  const active = {
    available: true,
    jobs: [{
      id: 'j1', batch_id: 'b1', film_id: 'f1', version: 1, status: 'running', stage: '', stage_done: 0, stage_total: 0,
      stage_pct: 0, overall_pct: 0, attempt: 1, code: '', backup_state: 'none', allowed_actions: [],
    }],
  } as unknown as RepairsSession;
  assert.equal(repairSessionPollInterval(active), 2000);
  const deployment = { available: false, reason_code: 'DEPLOYMENT_DISABLED', reason: '强制禁用', jobs: [] } as unknown as RepairsSession;
  assert.deepEqual(repairAvailabilityNotice(deployment), { code: 'DEPLOYMENT_DISABLED', detail: '强制禁用' });
  assert.equal(repairSessionPollInterval(deployment), false);
});

test('343: clear-list selection only matches terminal jobs without retained backups', () => {
  const job = (id: string, status: string, backup_state: string): RepairJob => ({
    id, batch_id: 'b1', film_id: id, version: 1, status, stage: '', stage_done: 0, stage_total: 0,
    stage_pct: 0, overall_pct: 0, attempt: 1, code: '', backup_state, allowed_actions: [],
  });
  const jobs = [
    job('failed', 'failed', 'none'),
    job('success', 'success', 'deleted'),
    job('cancelled', 'cancelled', 'none'),
    job('skipped', 'skipped', 'none'),
    job('interrupted', 'interrupted', 'none'),
    job('retained', 'success_retained', 'ready'),
    job('failed_backup', 'failed', 'ready'),
    job('rolled', 'rolled_back', 'ready'),
    job('cleanup_failed', 'cleanup_failed', 'cleanup_failed'),
    job('running', 'running', 'none'),
    job('queued', 'queued', 'none'),
    job('paused', 'paused', 'none'),
    job('awaiting', 'awaiting_playback', 'ready'),
    job('refresh', 'refresh_pending', 'ready'),
    job('needs', 'needs_attention', 'cleanup_unknown'),
  ];
  assert.deepEqual(clearableJobs(jobs).map(item => item.id),
    ['failed', 'success', 'cancelled', 'skipped', 'interrupted']);
  assert.deepEqual(clearableJobs([job('running', 'running', 'none')]).length, 0);
  for (const status of ['failed', 'interrupted', 'cancelled', 'rolled_back']) {
    const retained = { ...job('351', status, 'ready'), allowed_actions: ['retry', 'cleanup'] };
    assert.deepEqual(queueJobs([retained]), []);
    assert.deepEqual(historyJobs([retained]), [retained]);
    assert.deepEqual(backupJobs([retained], {}), [retained]);
    assert.deepEqual(clearableJobs([retained]), []);
    assert.deepEqual(retained.allowed_actions.map(actionLabel), ['重试', '清理备份']);
    assert.deepEqual(backupJobs([{ ...retained, backup_state: 'deleted' }], {}), []);
  }
  assert.match(repairClearConfirmText, /不删除原片、备份/);
  assert.match(repairClearConfirmText, /不影响正在运行/);
});

test('343: clear-list summary explains cleared and kept records', () => {
  const base: RepairClearResult = {
    ok: true, cleared_jobs: 6, cleared_batches: 1, cleared_events: 12,
    kept_active: 1, kept_backup: 2, kept_other: 0, remaining_jobs: 3,
  };
  const summary = repairClearSummary(base);
  assert.match(summary, /已清除 6 条任务记录、1 个空批次/);
  assert.match(summary, /保留 1 条进行中\/排队任务/);
  assert.match(summary, /保留 2 条与备份\/恢复相关的记录/);
  assert.match(summary, /原片与备份均未删除/);
  const noop = repairClearSummary({ ...base, cleared_jobs: 0, cleared_batches: 0, kept_active: 0, kept_backup: 1, remaining_jobs: 1 });
  assert.match(noop, /没有可清除的列表记录/);
  assert.match(noop, /保留 1 条与备份\/恢复相关的记录/);
  assert.doesNotMatch(noop, /原片与备份均未删除/);
  const other = repairClearSummary({ ...base, kept_other: 1 });
  assert.match(other, /保留 1 条其他记录/);
});
