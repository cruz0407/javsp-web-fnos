import { useState } from 'react';
import { Activity, Download, Play, RefreshCw, Trash2 } from 'lucide-react';
import { errorMessage, request } from '../../api';
import { useApi } from '../../query';
import { Button, Failure, State } from '../../ui';
import { Confirm } from './controls';
import {
  burstConfigText,
  canManualSample,
  cgroupAvailabilityText,
  clearLogsSummary,
  cgroupStatRows,
  formatBytes,
  formatInterval,
  formatNumber,
  formatSampleTime,
  historyRows,
  historyUsageText,
  limitsText,
  logWritableText,
  memoryMonitorClearPath,
  memoryMonitorExportPath,
  memoryMonitorHistoryLines,
  memoryMonitorHistoryPath,
  memoryMonitorPath,
  memoryMonitorSamplePath,
  processRows,
  topProcessText,
  type MemoryClearResult,
  type MemoryHistoryResponse,
  type MemoryMonitorStatus,
} from './memory-monitor';
import './memory-monitor.css';

function SnapshotCard({ sample }: { sample: NonNullable<MemoryMonitorStatus['last_sample']> }) {
  const processes = processRows(sample.processes);
  return <>
    <p className="memory-monitor-meta">
      采样时间 {formatSampleTime(sample.ts)} · 序号 {sample.seq} · 平台 {sample.os}/{sample.arch} · {cgroupAvailabilityText(sample)}
    </p>
    <div className="memory-monitor-grid">
      <article className="memory-card">
        <h3>cgroup 内存</h3>
        {sample.cgroup.available ? <>
          <dl className="memory-kv">
            <div><dt>当前 current</dt><dd>{formatBytes(sample.cgroup.current)}</dd></div>
            <div><dt>峰值 peak</dt><dd>{formatBytes(sample.cgroup.peak)}</dd></div>
            <div><dt>上限 limit</dt><dd>{formatBytes(sample.cgroup.limit)}</dd></div>
          </dl>
          {sample.cgroup.error && <p className="notice">读取提示：{sample.cgroup.error}</p>}
          <div className="health-table-wrap memory-table-wrap">
            <table className="health-table">
              <thead><tr><th scope="col">字段</th><th scope="col">占用</th></tr></thead>
              <tbody>{cgroupStatRows(sample.cgroup.stat).map(([label, value]) => <tr key={label}>
                <td data-label="字段">{label}</td><td data-label="占用">{value}</td>
              </tr>)}</tbody>
            </table>
          </div>
          {sample.cgroup.events && <p className="memory-monitor-meta">
            memory.events：low {formatNumber(sample.cgroup.events.low)} · high {formatNumber(sample.cgroup.events.high)} ·
            max {formatNumber(sample.cgroup.events.max)} · oom {formatNumber(sample.cgroup.events.oom)} ·
            oom_kill {formatNumber(sample.cgroup.events.oom_kill)}
          </p>}
          {sample.cgroup.psi?.some && <p className="memory-monitor-meta">
            memory.pressure（some）：avg10 {sample.cgroup.psi.some.avg10.toFixed(2)} · avg60 {sample.cgroup.psi.some.avg60.toFixed(2)} ·
            avg300 {sample.cgroup.psi.some.avg300.toFixed(2)} · total {formatNumber(sample.cgroup.psi.some.total)} µs
          </p>}
        </> : <p className="notice">cgroup 统计不可用：{sample.cgroup.error || '原因未知（可能为非 Linux 平台或容器未暴露 memory 统计）'}</p>}
      </article>
      <article className="memory-card">
        <h3>Go 运行时</h3>
        <dl className="memory-kv">
          <div><dt>堆分配 HeapAlloc</dt><dd>{formatBytes(sample.go.heap_alloc)}</dd></div>
          <div><dt>堆预留 HeapSys</dt><dd>{formatBytes(sample.go.heap_sys)}</dd></div>
          <div><dt>已归还 HeapReleased</dt><dd>{formatBytes(sample.go.heap_released)}</dd></div>
          <div><dt>进程 Sys</dt><dd>{formatBytes(sample.go.sys)}</dd></div>
          <div><dt>Goroutine</dt><dd>{formatNumber(sample.go.goroutines)}</dd></div>
          <div><dt>GC 次数</dt><dd>{formatNumber(sample.go.num_gc)}</dd></div>
        </dl>
        <p className="memory-monitor-meta">Go 堆来自 runtime 统计，cgroup 是内核记账，两者不是同一口径。</p>
      </article>
    </div>
    <article className="memory-card memory-monitor-processes">
      <h3>进程 Top {processes.length}（按 RSS 排序）</h3>
      <p className="memory-monitor-meta">
        仅记录 PID、进程名（comm）与数值，不读取命令行/环境/媒体路径；已检查 {sample.processes.inspected ?? 0}/{sample.processes.listed ?? 0} 个进程。
      </p>
      {sample.processes.error && <p className="notice">进程统计提示：{sample.processes.error}</p>}
      {processes.length ? <div className="health-table-wrap memory-table-wrap">
        <table className="health-table">
          <thead><tr><th scope="col">PID</th><th scope="col">进程</th><th scope="col">RSS</th><th scope="col">PSS</th><th scope="col">匿名</th><th scope="col">文件</th></tr></thead>
          <tbody>{processes.map(row => <tr key={row.pid}>
            <td data-label="PID">{row.pid}</td>
            <td data-label="进程"><strong>{row.comm || '未知进程'}</strong></td>
            <td data-label="RSS">{formatBytes(row.rss)}</td>
            <td data-label="PSS">{formatBytes(row.pss)}</td>
            <td data-label="匿名">{formatBytes(row.rss_anon)}</td>
            <td data-label="文件">{formatBytes(row.rss_file)}</td>
          </tr>)}</tbody>
        </table>
      </div> : <p>未读取到进程信息。</p>}
      <p className="memory-monitor-meta">RSS 之和会重复计算共享页，不能当作实际物理占用；有 smaps_rollup 权限时同时给出 PSS。</p>
    </article>
  </>;
}

function HistoryTable({ samples }: { samples: ReturnType<typeof historyRows> }) {
  return <div className="health-table-wrap memory-table-wrap">
    <table className="health-table">
      <thead><tr>
        <th scope="col">采样时间</th><th scope="col">cgroup current</th><th scope="col">file</th><th scope="col">anon</th>
        <th scope="col">kernel</th><th scope="col">Go HeapAlloc</th><th scope="col">Goroutine</th><th scope="col">顶层进程</th>
      </tr></thead>
      <tbody>{samples.slice().reverse().map(sample => <tr key={`${sample.ts}-${sample.seq}`}>
        <td data-label="采样时间">{formatSampleTime(sample.ts)}</td>
        <td data-label="cgroup current">{sample.cgroup.available ? formatBytes(sample.cgroup.current) : '—'}</td>
        <td data-label="file">{formatBytes(sample.cgroup.stat.file)}</td>
        <td data-label="anon">{formatBytes(sample.cgroup.stat.anon)}</td>
        <td data-label="kernel">{formatBytes(sample.cgroup.stat.kernel)}</td>
        <td data-label="Go HeapAlloc">{formatBytes(sample.go.heap_alloc)}</td>
        <td data-label="Goroutine">{formatNumber(sample.go.goroutines)}</td>
        <td data-label="顶层进程">{topProcessText(sample)}</td>
      </tr>)}</tbody>
    </table>
  </div>;
}

export function MemoryMonitorSettings() {
  const statusQuery = useApi<MemoryMonitorStatus>(memoryMonitorPath, data => (data?.enabled ? 15_000 : false));
  const historyQuery = useApi<MemoryHistoryResponse>(`${memoryMonitorHistoryPath}?lines=${memoryMonitorHistoryLines}`, () => 15_000);
  const [busy, setBusy] = useState('');
  const [message, setMessage] = useState('');
  const [error, setError] = useState('');
  const [clearOpen, setClearOpen] = useState(false);

  async function refresh(notice?: string) {
    await Promise.all([statusQuery.refetch(), historyQuery.refetch()]);
    if (notice) setMessage(notice);
  }

  async function reload() {
    setBusy('refresh'); setError(''); setMessage('');
    try { await refresh('已刷新内存监控数据。'); }
    catch (failure) { setError(errorMessage(failure)); }
    finally { setBusy(''); }
  }

  async function sample() {
    setBusy('sample'); setError(''); setMessage('');
    try {
      await request<MemoryMonitorStatus>(memoryMonitorSamplePath, { method: 'POST', data: {} });
      await refresh('已手动采样一次并写入日志。');
    } catch (failure) { setError(errorMessage(failure)); }
    finally { setBusy(''); }
  }

  async function clearLogs() {
    setBusy('clear'); setError(''); setMessage('');
    try {
      const result = await request<MemoryClearResult>(memoryMonitorClearPath, {
        method: 'POST', data: { confirm: true, scope: 'all' },
      });
      await refresh(clearLogsSummary(result));
    } catch (failure) { setError(errorMessage(failure)); }
    finally { setBusy(''); }
  }

  if (statusQuery.isError) return <Failure title="无法读取内存监控状态" error={statusQuery.error} retry={() => void statusQuery.refetch()} />;
  if (!statusQuery.data) return <State mode="loading" title="正在读取内存监控状态" />;
  const status = statusQuery.data;
  const sampleData = status.last_sample;
  const history = historyRows(historyQuery.data?.lines);
  let historyBlock;
  if (historyQuery.isError) {
    historyBlock = <Failure title="无法读取内存历史" error={historyQuery.error} retry={() => void historyQuery.refetch()} />;
  } else if (history.length > 0) {
    historyBlock = <HistoryTable samples={history} />;
  } else {
    historyBlock = <State title="暂无历史记录" detail={status.enabled ? '等待首次自动采样，或点击“手动采样”立即生成一条。' : '自动采样已关闭，当前没有历史日志。'} />;
  }

  return <>
    <section className="panel">
      <div className="section-heading memory-monitor-heading">
        <div>
          <h2><Activity size={16} aria-hidden /> 内存监控</h2>
          <p>只读系统诊断：周期记录 cgroup 内存拆分（file/anon/kernel 等）、进程 Top 与 Go 堆，用于复现和定位内存差异。不强制 GC、不清缓存、不限制内存，也不创建任务中心记录。</p>
        </div>
        <div className="actions memory-monitor-actions">
          <Button onClick={() => void reload()} disabled={busy !== ''}><RefreshCw size={15} aria-hidden />刷新</Button>
          <Button onClick={() => void sample()} disabled={busy !== '' || !canManualSample(status)}
            title={canManualSample(status) ? '立即在服务进程内采样一次' : '内存监控已关闭，无法手动采样'}><Play size={15} aria-hidden />手动采样</Button>
          <a className="button" href={memoryMonitorExportPath} download={status.file}><Download size={15} aria-hidden />导出日志</a>
          <Button onClick={() => setClearOpen(true)} disabled={busy !== ''} title="仅清除内存监控样本/操作日志及其轮转备份，不删除数据库、媒体或配置">
            <Trash2 size={15} aria-hidden />清除日志
          </Button>
        </div>
      </div>

      {error && <p className="error-text" role="alert">{error}</p>}
      {message && <p role="status" className="notice info">{message}</p>}
      {!status.enabled && <p className="notice">
        自动采样已关闭（JAVSP_MEMORY_MONITOR=0）：不会创建或追加采样日志，手动采样不可用；仍可查看已有历史和导出日志。
      </p>}

      <dl className="migration-metrics memory-monitor-metrics">
        <div><dt>自动采样</dt><dd>{status.enabled ? '已开启' : '已关闭'}</dd></div>
        <div><dt>采样间隔</dt><dd>{formatInterval(status.interval_seconds)}</dd></div>
        <div><dt>日志是否可写</dt><dd>{logWritableText(status.log_writable)}</dd></div>
        <div><dt>已写入样本</dt><dd>{formatNumber(status.samples_written)}</dd></div>
        <div><dt>最近采样</dt><dd>{formatSampleTime(status.last_sample_at)}</dd></div>
        <div><dt>日志占用</dt><dd>{historyUsageText(status)}</dd></div>
        <div><dt>自动加密采样</dt><dd>{burstConfigText(status.burst_config)}</dd></div>
      </dl>
      <p className="memory-monitor-meta">
        日志文件 <code>{status.file}</code> · 操作日志 <code>{status.ops_file || 'memory-monitor-ops.jsonl'}</code> · {limitsText(status)} · 单行有界且不含命令行、环境变量或媒体路径。
      </p>
      {status.last_write_error && <p className="error-text" role="alert">日志写入失败：{status.last_write_error}</p>}
    </section>

    <section className="panel">
      <div className="section-heading">
        <div>
          <h2>当前快照</h2>
          <p>cgroup 的 file 是 page cache，不是泄漏；file 与 anon/kernel 需与采样时间一起看变化趋势。</p>
        </div>
      </div>
      {sampleData
        ? <SnapshotCard sample={sampleData} />
        : <State title="暂无采样数据" detail={status.enabled ? '正在等待首次自动采样，可点击“手动采样”。' : '自动采样已关闭，暂无采样数据。'} />}
    </section>

    <section className="panel">
      <div className="section-heading">
        <div>
          <h2>最近历史</h2>
          <p>来自服务端有界 JSONL 日志的最近 {history.length} 条记录（最多请求 {memoryMonitorHistoryLines} 条）。</p>
        </div>
        {historyQuery.data?.truncated && <small>仅显示最新记录</small>}
      </div>
      {historyBlock}
      {historyQuery.data?.read_error && <p className="error-text" role="alert">读取历史日志失败：{historyQuery.data.read_error}</p>}
      {historyQuery.data?.skipped_invalid ? <p className="memory-monitor-meta">已跳过 {historyQuery.data.skipped_invalid} 条无法解析的日志行。</p> : null}
    </section>

    {clearOpen && <Confirm
      title="清除内存监控日志"
      detail="将删除内存监控样本日志、操作事件日志及其轮转备份（固定文件）。不会删除数据库、媒体文件、任务或配置；最近一次状态快照会保留。"
      label="确认清除日志"
      onClose={() => setClearOpen(false)}
      action={clearLogs}
    />}
  </>;
}