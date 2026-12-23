import assert from 'node:assert/strict';
import { test } from 'node:test';
import {
  burstConfigText,
  canManualSample,
  cgroupAvailabilityText,
  cgroupStatRows,
  clearLogsSummary,
  formatBytes,
  formatInterval,
  formatNumber,
  historyUsageText,
  limitsText,
  logWritableText,
  processRows,
  topProcessText,
  memoryMonitorClearPath,
  memoryMonitorOperationsPath,
  type MemorySample,
} from '../src/features/settings/memory-monitor.ts';

void test('byte formatting uses binary units and keeps missing values explicit', () => {
  assert.equal(formatBytes(0), '0 B');
  assert.equal(formatBytes(1023), '1023 B');
  assert.equal(formatBytes(1024), '1.0 KiB');
  assert.equal(formatBytes(594542592), '567 MiB');
  assert.equal(formatBytes(4 * 1024 * 1024), '4.0 MiB');
  assert.equal(formatBytes(undefined), '—');
  assert.equal(formatBytes(null), '—');
  assert.equal(formatNumber(1234567), '1,234,567');
  assert.equal(formatNumber(undefined), '—');
  assert.equal(formatInterval(60), '60 秒');
  assert.equal(formatInterval(0.02), '0.02 秒');
  assert.equal(formatInterval(undefined), '—');
});

void test('log writability and manual sample availability mirror backend status', () => {
  assert.equal(logWritableText(true), '可写');
  assert.equal(logWritableText(false), '不可写');
  assert.equal(logWritableText(null), '未知（尚未采样）');
  assert.equal(canManualSample({ enabled: true }), true);
  assert.equal(canManualSample({ enabled: false }), false);
  assert.equal(canManualSample(null), false);
});

void test('cgroup rows keep the kernel field names and mark absent fields', () => {
  const rows = cgroupStatRows({ file: 594542592, anon: 115343360, kernel: 8388608, sock: 0 });
  const byLabel = new Map(rows);
  assert.equal(byLabel.get('文件缓存 file'), '567 MiB');
  assert.equal(byLabel.get('匿名内存 anon'), '110 MiB');
  assert.equal(byLabel.get('内核 kernel'), '8.0 MiB');
  assert.equal(byLabel.get('套接字 sock'), '0 B');
  assert.equal(byLabel.get('页表 page_tables'), '—');
  assert.equal(cgroupStatRows(null).length, rows.length);
});

void test('limits and history usage summarize the bounded log family', () => {
  const status = {
    max_file_bytes: 1024 * 1024,
    max_backups: 3,
    max_total_bytes: 4 * 1024 * 1024,
    max_line_bytes: 8 * 1024,
    history: { file: 'memory-monitor.jsonl', file_exists: true, current_bytes: 1024, backup_files: 1, total_bytes: 2 * 1024 * 1024 },
  };
  assert.equal(historyUsageText(status), '2.0 MiB / 4.0 MiB');
  assert.equal(limitsText(status), '单文件 1.0 MiB · 保留 3 份备份 · 总计 4.0 MiB · 单行 8.0 KiB');
});

void test('snapshot helpers handle missing or non-Linux cgroup data', () => {
  const base: MemorySample = {
    ts: '2026-12-22T02:03:04.567Z', ts_unix_ms: 1, seq: 1, pid: 7, os: 'linux', arch: 'amd64',
    cgroup: { available: true, version: 2, current: 720896000, stat: { file: 594542592, anon: 115343360 } },
    processes: { source: 'cgroup.procs', top: [{ pid: 101, comm: 'ffmpeg', rss: 80 * 1024 * 1024 }] },
    go: { heap_alloc: 1, heap_sys: 2, heap_inuse: 3, heap_idle: 4, heap_released: 5, stack_inuse: 6, sys: 7, num_gc: 8, goroutines: 9 },
  };
  assert.equal(cgroupAvailabilityText(base), 'cgroup v2');
  assert.equal(cgroupAvailabilityText(null), '暂无采样');
  assert.equal(cgroupAvailabilityText({ ...base, cgroup: { available: false, version: 0, stat: {}, error: '仅支持 Linux' } }), '仅支持 Linux');
  assert.equal(processRows(base.processes).length, 1);
  assert.equal(processRows({}).length, 0);
  assert.equal(topProcessText(base), 'ffmpeg · PID 101 · 80.0 MiB');
  assert.equal(topProcessText({ ...base, processes: {} }), '—');
});


void test('clear-log summary and burst config text expose bounded diagnostics', () => {
  assert.equal(memoryMonitorClearPath, '/api/memory-monitor/clear');
  assert.equal(memoryMonitorOperationsPath, '/api/memory-monitor/operations');
  assert.equal(clearLogsSummary({ removed_files: 3, removed_bytes: 4096, removed_lines: 12, status_kept: true }),
    '已清除 3 个监控日志文件（4.0 KiB，12 行）；已保留最近一次状态快照。');
  assert.equal(burstConfigText({ enabled: true, threshold_bytes: 50 * 1024 * 1024, interval_seconds: 5, max_duration_seconds: 120, stable_samples: 3, scan_interval_seconds: 1, short_lived_limit: 12 }),
    'file 增长 ≥ 50.0 MiB 触发 · 每 5 秒 采样 · 上限 120 秒 · 稳定 3 次退出 · 进程扫描 1 秒');
  assert.equal(burstConfigText({ enabled: false, threshold_bytes: 0, interval_seconds: 5, max_duration_seconds: 120, stable_samples: 3, scan_interval_seconds: 1, short_lived_limit: 12 }), '已关闭');
  assert.equal(burstConfigText(undefined), '—');
});
