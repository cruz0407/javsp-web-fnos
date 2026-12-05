import { useState } from 'react';
import type { FormEvent } from 'react';
import { FolderSearch, Play, Plus, Save, Trash2 } from 'lucide-react';
import { errorMessage, request } from '../../api';
import { useApi } from '../../query';
import { Button, Failure, State } from '../../ui';
import { PathBrowser } from '../../organize/PathBrowser';
import { Confirm } from '../settings/controls';
import { scheduleRunMessage } from './schedule';

type Run = { id?: string; started_at?: string; finished_at?: string; result?: string; counts?: Record<string, number> };
type Schedule = {
  id: string; name: string; enabled: boolean; cron: string; input_directory: string; preset_id: string;
  last_result?: string; last_run_at?: string; next_run_at?: string; runs?: Run[];
};
type Draft = { name: string; enabled: boolean; cron: string; input_directory: string; preset_id: string };
const empty: Draft = { name: '', enabled: true, cron: '0 2 * * *', input_directory: '', preset_id: 'default' };

function scheduleBody(item: Schedule, enabled = item.enabled) {
  return { name: item.name, enabled, cron: item.cron, input_directory: item.input_directory, preset_id: item.preset_id };
}

export function ScheduleSync() {
  const query = useApi<Schedule[]>('/api/auto-scrape-schedules');
  const presets = useApi<{ id: string; name: string }[]>('/api/presets');
  const runtime = useApi<{ docker: boolean }>('/api/runtime');
  const [open, setOpen] = useState(false);
  const [editing, setEditing] = useState<string>();
  const [draft, setDraft] = useState<Draft>(empty);
  const [message, setMessage] = useState('');
  const [busy, setBusy] = useState(false);
  const [browse, setBrowse] = useState(false);
  const [remove, setRemove] = useState<Schedule>();
  const presetOptions = presets.data ?? [];
  const presetReady = presets.data !== undefined && presetOptions.some(item => item.id === draft.preset_id);

  function edit(item?: Schedule) {
    setOpen(true);
    setEditing(item?.id);
    setDraft(item ? { name: item.name, enabled: item.enabled, cron: item.cron, input_directory: item.input_directory, preset_id: item.preset_id } : empty);
    setMessage('');
  }

  function startNew() {
    if (open) return;
    edit();
  }

  function cancel() {
    setOpen(false); setEditing(undefined); setDraft(empty); setMessage('');
  }

  async function submit(event: FormEvent<HTMLFormElement>) {
    event.preventDefault();
    if (!presetReady) return;
    setBusy(true); setMessage('');
    try {
      await request(editing ? `/api/auto-scrape-schedules/${encodeURIComponent(editing)}` : '/api/auto-scrape-schedules', {
        method: editing ? 'PUT' : 'POST',
        data: { ...draft, name: draft.name.trim(), cron: draft.cron.trim(), input_directory: draft.input_directory.trim() },
      });
      await query.refetch();
      setOpen(false); setEditing(undefined); setDraft(empty); setMessage('定时同步规则已保存。');
    } catch (error) { setMessage(errorMessage(error)); }
    finally { setBusy(false); }
  }

  async function toggle(item: Schedule) {
    setBusy(true); setMessage('');
    try {
      await request(`/api/auto-scrape-schedules/${encodeURIComponent(item.id)}`, {
        method: 'PUT', data: scheduleBody(item, !item.enabled),
      });
      await query.refetch();
      setMessage(item.enabled ? '定时同步规则已停用。' : '定时同步规则已启用。');
    } catch (error) { setMessage(errorMessage(error)); }
    finally { setBusy(false); }
  }

  async function run(item: Schedule) {
    setBusy(true); setMessage('');
    try {
      const result = await request<{ count: number; skipped: boolean; message: string }>(`/api/auto-scrape-schedules/${encodeURIComponent(item.id)}/run`, { method: 'POST' });
      await query.refetch();
      setMessage(scheduleRunMessage(result));
    } catch (error) { setMessage(errorMessage(error)); }
    finally { setBusy(false); }
  }

  async function removeSchedule() {
    if (!remove) return;
    setBusy(true); setMessage('');
    try {
      await request(`/api/auto-scrape-schedules/${encodeURIComponent(remove.id)}`, { method: 'DELETE' });
      setRemove(undefined);
      setOpen(false); setEditing(undefined); setDraft(empty);
      await query.refetch();
      setMessage('定时同步规则已删除。');
    } catch (error) { setMessage(errorMessage(error)); }
    finally { setBusy(false); }
  }

  if (query.isError) return <Failure title="定时同步加载失败" error={query.error} retry={query.refetch} />;
  if (!query.data) return <State title="正在读取定时同步" mode="loading" />;
  return <section className="panel automation-manager" aria-label="定时同步">
    <div className="section-heading"><div><h2>同步规则</h2><p>按 Cron 定时扫描目录并提交刮削。启用的规则与手动整理共用同一套任务流程。</p></div>
      <Button aria-expanded={open} onClick={startNew}><Plus size={16} aria-hidden />新建定时规则</Button></div>
    <div className={open ? 'preset-layout' : 'preset-layout is-collapsed'}>
      <div className="preset-list-column">
        <ul className="preset-list" aria-label="定时同步规则列表">{query.data.map(item => <li key={item.id}>
          <div className="schedule-row">
            <Button aria-pressed={editing === item.id} className={editing === item.id ? 'preset-current' : undefined} onClick={() => edit(item)}>
              {item.name}<small>{item.enabled ? '已启用' : '已停用'} · {item.cron} · {item.preset_id}</small>
            </Button>
            <Button disabled={busy} onClick={() => void toggle(item)}>{item.enabled ? '停用' : '启用'}</Button>
          </div>
          <p>{item.input_directory}</p>
          {item.last_result && <small>{item.last_run_at ? `${item.last_run_at} · ` : ''}{item.last_result}</small>}
        </li>)}</ul>
        {!query.data.length && <p className="preset-empty">暂无定时同步规则。点击「新建定时规则」创建第一条规则。</p>}
      </div>
      {open && <div className="preset-editor">
        <h3>{editing ? '编辑定时规则' : '新建定时规则'}</h3>
        <form className="stack" onSubmit={submit}>
          <label>规则名称<input value={draft.name} maxLength={80} onChange={event => setDraft({ ...draft, name: event.target.value })} placeholder="留空时使用目录名" /></label>
          <label>扫描目录<div className="input-actions"><input value={draft.input_directory} maxLength={2048} required
            onChange={event => setDraft({ ...draft, input_directory: event.target.value })} />
            <Button onClick={() => setBrowse(true)}><FolderSearch size={15} aria-hidden />浏览</Button></div></label>
          <label>Cron 表达式<input value={draft.cron} maxLength={160} required onChange={event => setDraft({ ...draft, cron: event.target.value })} placeholder="0 2 * * *" /></label>
          <label>刮削预设<select value={draft.preset_id} disabled={!presetOptions.length}
            onChange={event => setDraft({ ...draft, preset_id: event.target.value })}>
            {presetOptions.map(item => <option key={item.id} value={item.id}>{item.name}</option>)}
            {presets.data && !presetOptions.some(item => item.id === draft.preset_id) && <option value={draft.preset_id}>{draft.preset_id}（不可用）</option>}
          </select></label>
          {presets.isError && <div className="preset-load-error" role="alert">
            <span>刮削预设加载失败：{errorMessage(presets.error)}</span>
            <Button onClick={() => void presets.refetch()}>重试</Button>
          </div>}
          {presets.data && !presetOptions.length && <p className="preset-load-error" role="alert">
            暂无可用刮削预设，请先在「刮削预设」中创建后再保存定时规则。
          </p>}
          {presets.data && presetOptions.length > 0 && !presetReady && <p className="preset-load-error" role="alert">
            当前预设「{draft.preset_id}」不可用，请重新选择。
          </p>}
          {!presets.data && !presets.isError && <p className="preset-empty">正在读取刮削预设…</p>}
          <label className="checkbox"><input type="checkbox" checked={draft.enabled} onChange={event => setDraft({ ...draft, enabled: event.target.checked })} />启用定时运行</label>
          <div className="actions"><Button type="submit" className="primary" disabled={busy || !presetReady}><Save size={15} aria-hidden />保存规则</Button>
            <Button onClick={cancel}>{editing ? '取消编辑' : '取消'}</Button></div>
        </form>
        {editing && <div className="actions"><Button disabled={busy} onClick={() => void run(query.data!.find(item => item.id === editing)!)}><Play size={15} aria-hidden />立即运行</Button>
          <Button disabled={busy} onClick={() => setRemove(query.data!.find(item => item.id === editing))}><Trash2 size={15} aria-hidden />删除规则</Button></div>}
        {editing && <details><summary>最近运行记录</summary>
          <ul className="schedule-runs">{(query.data.find(item => item.id === editing)?.runs ?? []).map((item, index) => <li key={item.id || index}>
            <div className="section-heading"><strong>{item.finished_at || item.started_at || '执行记录'}</strong><span className="chip">{item.result || '无结果'}</span></div>
            {item.counts && <p>共 {item.counts.total ?? 0} · 成功 {item.counts.succeeded ?? 0} · 失败 {item.counts.failed ?? 0}</p>}
          </li>)}</ul>
          {!query.data.find(item => item.id === editing)?.runs?.length && <p>暂无运行记录。</p>}
        </details>}
      </div>}
    </div>
    {message && <p role={message.includes('已') ? 'status' : 'alert'} className={message.includes('已') ? '' : 'error-text'}>{message}</p>}
    {browse && <PathBrowser docker={runtime.data?.docker ?? false} kind="directory" historyKey="schedule"
      initialPath={draft.input_directory} close={() => setBrowse(false)}
      choose={value => setDraft(current => ({ ...current, input_directory: value }))} />}
    {remove && <Confirm title="删除定时同步规则" detail={`确定删除“${remove.name}”吗？已创建的任务和运行记录不受影响。`} label="确认删除"
      onClose={() => setRemove(undefined)} action={removeSchedule} />}
  </section>;
}
