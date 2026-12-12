import { useState } from 'react';
import type { FormEvent } from 'react';
import { Activity, RefreshCw, RotateCcw, ShieldCheck } from 'lucide-react';
import { errorMessage, request } from '../api';
import { useApi } from '../query';
import { Button, Failure, State } from '../ui';
import { cooldownText, elapsedText, healthTime, healthTone, stageText } from '../source-health';
import type { ChannelHealth, ChannelHealthSource } from '../source-health';

function SourceRow({ row, canManage, busy, onProbe, onReset }: {
  row: ChannelHealthSource; canManage: boolean; busy: boolean;
  onProbe: (source: string) => void; onReset: (source: string) => void;
}) {
  const tone = healthTone(row.status);
  const budget = [
    row.budget_ms > 0 ? `子进程预算 ${row.budget_ms} ms` : '',
    row.parent_timeout_ms > 0 ? `父进程截止 ${row.parent_timeout_ms} ms` : '',
    row.request_timeout_ms > 0 ? `请求上限 ${row.request_timeout_ms} ms` : '',
    row.service_wait_ms > 0 ? `服务等待 ${row.service_wait_ms} ms` : '',
  ].filter(Boolean).join('；');
  return <tr className={row.skipped ? 'health-row is-skipped' : 'health-row'}>
    <td data-label="渠道"><strong>{row.source}</strong>{!row.active && <small className="health-inactive">未启用</small>}
      {row.permanent_unusable && <small className="health-inactive">不可用</small>}</td>
    <td data-label="状态"><span className={`health-chip health-${tone}`}>{row.status_text}</span>
      {row.consecutive_failures > 0 && row.usable && <small>连续失败 {row.consecutive_failures}/{row.threshold}</small>}
      {row.status_code > 0 && <small>HTTP {row.status_code}</small>}
      <small title={budget || undefined}>{elapsedText(row.elapsed_ms)}
        {row.stage && row.stage !== 'done' ? ` · ${stageText(row.stage)}` : ''}</small></td>
    <td data-label="熔断"><span className={`health-breaker health-${row.breaker}`}>{row.breaker_text}</span>
      {row.breaker === 'open' && <small>下次复测：{cooldownText(row.cooldown_remaining)}</small>}
      {row.trips > 0 && <small>累计熔断 {row.trips} 次</small>}</td>
    <td data-label="最近探活">{healthTime(row.last_probe_at)}</td>
    <td data-label="最近刮削">{healthTime(row.last_scrape_at)}</td>
    <td data-label="原因" className="health-reason-cell"><span className="health-reason" title={row.reason}>{row.reason || '无异常记录'}</span>
      {row.skipped && <small>本次刮削已跳过</small>}
      {row.hit_rate != null && <small>刮削命中率 {row.hit_rate}%</small>}</td>
    {canManage && <td data-label="操作" className="health-actions">
      <Button disabled={busy} onClick={() => onProbe(row.source)}><RefreshCw size={14} aria-hidden />探活</Button>
      <Button disabled={busy} onClick={() => onReset(row.source)}><RotateCcw size={14} aria-hidden />重置</Button>
    </td>}
  </tr>;
}

export default function HealthPage({ canManage = false }: { canManage?: boolean }) {
  const health = useApi<ChannelHealth>('/api/channel-health',
    data => (data?.summary.tripped ? 5_000 : 15_000));
  const [showAll, setShowAll] = useState(false);
  const [busy, setBusy] = useState('');
  const [message, setMessage] = useState('');
  const [error, setError] = useState('');

  async function refresh(messageText: string) {
    await health.refetch();
    setMessage(messageText);
  }

  async function probeAll() {
    setBusy('all'); setError(''); setMessage('');
    try {
      await request('/api/channel-health/probe', { method: 'POST', data: {} });
      await refresh('已对已启用渠道完成探活。');
    } catch (failure) { setError(errorMessage(failure)); }
    finally { setBusy(''); }
  }

  async function probe(source: string) {
    setBusy(source); setError(''); setMessage('');
    try {
      await request(`/api/channel-health/${encodeURIComponent(source)}/probe`, { method: 'POST' });
      await refresh(`已探活 ${source}。`);
    } catch (failure) { setError(errorMessage(failure)); }
    finally { setBusy(''); }
  }

  async function reset(source: string) {
    setBusy(source); setError(''); setMessage('');
    try {
      await request(`/api/channel-health/${encodeURIComponent(source)}/reset`, { method: 'POST' });
      await refresh(`已重置 ${source} 的熔断与统计。`);
    } catch (failure) { setError(errorMessage(failure)); }
    finally { setBusy(''); }
  }

  async function resetAll() {
    setBusy('all'); setError(''); setMessage('');
    try {
      await request('/api/channel-health/reset', { method: 'POST' });
      await refresh('已重置全部渠道健康记录。');
    } catch (failure) { setError(errorMessage(failure)); }
    finally { setBusy(''); }
  }

  async function saveSettings(event: FormEvent<HTMLFormElement>) {
    event.preventDefault();
    const values = new FormData(event.currentTarget);
    setBusy('settings'); setError(''); setMessage('');
    try {
      await request('/api/channel-health/settings', {
        method: 'PUT',
        data: {
          auto_probe_enabled: values.get('auto_probe_enabled') === 'on',
          probe_interval_seconds: Number(values.get('probe_interval_seconds')),
          probe_timeout_seconds: Number(values.get('probe_timeout_seconds')),
          probe_concurrency: Number(values.get('probe_concurrency')),
          cooldown_seconds: Number(values.get('cooldown_seconds')),
          cooldown_max_seconds: Number(values.get('cooldown_max_seconds')),
        },
      });
      await refresh('探活设置已保存。');
    } catch (failure) { setError(errorMessage(failure)); }
    finally { setBusy(''); }
  }

  if (health.isError) return <Failure title="渠道健康加载失败" error={health.error} retry={health.refetch} />;
  if (!health.data) return <State title="正在读取渠道健康" mode="loading" />;
  const { summary, settings, threshold } = health.data;
  const visible = health.data.sources.filter(row => showAll || row.active);
  const rows = visible.length ? visible : health.data.sources;

  return <>
    <div className="section-heading health-heading">
      <div><h2><Activity size={16} aria-hidden /> 渠道健康</h2>
        <p>监控刮削渠道的最近探活与真实刮削结果。连续 {threshold} 次渠道级失败会熔断，冷却后由定时探活单次试探恢复；探活预算不足只标记“未判定”，不熔断也不清零。</p></div>
      {canManage && <div className="actions">
        <Button disabled={busy !== ''} onClick={() => void probeAll()}><RefreshCw size={15} aria-hidden />全部探活</Button>
        <Button disabled={busy !== ''} onClick={() => void resetAll()}><RotateCcw size={15} aria-hidden />全部重置</Button>
      </div>}
    </div>

    {error && <p className="error-text" role="alert">{error}</p>}
    {message && <p role="status" className="notice info">{message}</p>}

    <section className="health-summary" aria-label="渠道健康摘要">
      <div className="health-stat"><span>已启用</span><strong>{summary.active}</strong></div>
      <div className="health-stat health-ok"><span>正常</span><strong>{summary.ok}</strong></div>
      <div className="health-stat health-danger"><span>熔断</span><strong>{summary.tripped}</strong></div>
      <div className="health-stat health-warn"><span>不可用</span><strong>{summary.unusable}</strong></div>
      <div className="health-stat"><span>未检查</span><strong>{summary.unchecked}</strong></div>
      <div className="health-stat"><span>全部注册</span><strong>{summary.total}</strong></div>
    </section>

    <section className="panel">
      <div className="section-heading">
        <div><h2><Activity size={16} aria-hidden /> 渠道状态</h2><p>最近一次探活与最近一次真实刮削都会更新状态；单部影片未收录或解析失败不会熔断。</p></div>
        <label className="checkbox"><input type="checkbox" checked={showAll} onChange={event => setShowAll(event.target.checked)} />显示未启用渠道</label>
      </div>
      <div className="health-table-wrap">
        <table className="health-table">
          <thead><tr>
            <th scope="col">渠道</th><th scope="col">状态</th><th scope="col">熔断</th>
            <th scope="col">最近探活</th><th scope="col">最近刮削</th><th scope="col">原因</th>
            {canManage && <th scope="col">操作</th>}
          </tr></thead>
          <tbody>{rows.map(row => <SourceRow key={row.source} row={row} canManage={canManage}
            busy={busy === row.source || busy === 'all'} onProbe={source => void probe(source)}
            onReset={source => void reset(source)} />)}</tbody>
        </table>
        {!rows.length && <State title="暂无渠道状态" detail="尚未执行刮削或探活。" />}
      </div>
    </section>

    {canManage && <section className="panel">
      <div className="section-heading"><div><h2><ShieldCheck size={16} aria-hidden /> 探活与冷却</h2>
        <p>探活在后台独立运行，不阻塞刮削。关闭自动探活后仍可手动点击“全部探活”。探活预算还会加上预设实际生效的 FlareSolverr 等待，预算不足时状态保持“未判定”。</p></div></div>
      <form className="health-settings" onSubmit={event => void saveSettings(event)}>
        <label className="checkbox"><input type="checkbox" name="auto_probe_enabled" defaultChecked={settings.auto_probe_enabled} />启用后台自动探活</label>
        <label>探活周期（秒）<input type="number" name="probe_interval_seconds" min={30} max={86400} defaultValue={settings.probe_interval_seconds} required /></label>
        <label>单源请求超时（秒）<input type="number" name="probe_timeout_seconds" min={3} max={120} defaultValue={settings.probe_timeout_seconds} required /></label>
        <label>探活并发数<input type="number" name="probe_concurrency" min={1} max={8} defaultValue={settings.probe_concurrency} required /></label>
        <label>熔断冷却基数（秒）<input type="number" name="cooldown_seconds" min={5} max={86400} defaultValue={settings.cooldown_seconds} required /></label>
        <label>冷却上限（秒）<input type="number" name="cooldown_max_seconds" min={5} max={604800} defaultValue={settings.cooldown_max_seconds} required /></label>
        <div className="actions"><Button className="primary" type="submit" disabled={busy !== ''}>保存探活设置</Button></div>
      </form>
    </section>}
  </>;
}
