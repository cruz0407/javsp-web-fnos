import { useEffect, useState } from 'react';
import { FileCog, Plus, Save, Trash2 } from 'lucide-react';
import { errorMessage, request } from '../../api';
import { useApi } from '../../query';
import { Button, Failure, State } from '../../ui';
import { Confirm } from '../settings/controls';

type Preset = {
  id: string; name: string; mode: 'form' | 'yaml'; task_concurrency?: number;
  content?: string; form?: Record<string, unknown>; form_values?: Record<string, unknown>;
  form_text?: Record<string, string>; redacted?: boolean; crawler_warnings?: string[];
};

const presetsPath = '/api/presets';

export function Presets({ canManage }: { canManage: boolean }) {
  const query = useApi<Preset[]>(presetsPath);
  const presets = query.data ?? [];
  const [selected, setSelected] = useState('');
  const [creating, setCreating] = useState(false);
  const [name, setName] = useState('');
  const [content, setContent] = useState('');
  const [concurrency, setConcurrency] = useState(1);
  const [message, setMessage] = useState('');
  const [busy, setBusy] = useState(false);
  const [remove, setRemove] = useState<Preset>();
  const preset = creating ? undefined : presets.find(item => item.id === selected);
  const editing = Boolean(preset);

  useEffect(() => {
    if (creating) return;
    if (!presets.length) { setSelected(''); return; }
    if (!presets.some(item => item.id === selected)) setSelected(presets[0].id);
  }, [creating, presets, selected]);

  useEffect(() => {
    if (!preset) { setName(''); setContent(''); setConcurrency(1); return; }
    setName(preset.name);
    setConcurrency(preset.task_concurrency ?? 1);
    setMessage('');
    if (preset.mode === 'yaml' && preset.content) { setContent(preset.content); return; }
    let active = true;
    setBusy(true);
    request<{ content?: string }>('/api/presets/convert', {
      method: 'POST', data: { mode: 'form', form: preset.form_values || preset.form || {} },
    }).then(value => { if (active) setContent(value.content || ''); })
      .catch(error => { if (active) setMessage(errorMessage(error)); })
      .finally(() => { if (active) setBusy(false); });
    return () => { active = false; };
  }, [preset]);

  function startNew() {
    setCreating(true);
    setSelected('');
    setName('');
    setContent('');
    setConcurrency(1);
    setMessage('填写名称与 YAML 后保存。');
  }

  async function save() {
    setBusy(true); setMessage('');
    try {
      const body = { name: name.trim(), mode: 'yaml', content, task_concurrency: Math.max(1, Math.min(32, concurrency)) };
      const saved = await request<Preset>(editing ? `${presetsPath}/${encodeURIComponent(preset!.id)}` : presetsPath, {
        method: editing ? 'PUT' : 'POST', data: body,
      });
      await query.refetch();
      setCreating(false);
      setSelected(saved.id);
      setMessage((saved.crawler_warnings || []).join(' ') || '预设已保存。');
    } catch (error) { setMessage(errorMessage(error)); }
    finally { setBusy(false); }
  }

  async function removePreset() {
    if (!remove) return;
    await request(`${presetsPath}/${encodeURIComponent(remove.id)}`, { method: 'DELETE' });
    setRemove(undefined);
    setSelected('');
    await query.refetch();
  }

  if (query.isError) return <Failure title="预设加载失败" error={query.error} retry={query.refetch} />;
  if (!query.data) return <State title="正在读取预设" mode="loading" />;
  return <section className="panel preset-manager" aria-label="刮削预设">
    <div className="section-heading"><div><h2>刮削预设</h2><p>预设以完整 YAML 保存，供整理、刮削、定时规则和下载联动使用。</p></div>
      {canManage && <Button onClick={startNew}><Plus size={16} aria-hidden />新建预设</Button>}</div>
    <div className="preset-layout">
      <ul className="preset-list" aria-label="预设列表">{presets.map(item => <li key={item.id}>
        <Button className={item.id === selected && !creating ? 'preset-current' : undefined} aria-pressed={item.id === selected && !creating}
          onClick={() => { setCreating(false); setSelected(item.id); }}>{item.name}<small>{item.id === 'default' ? '默认预设' : item.id}{item.redacted ? ' · 敏感字段已隐藏' : ''}</small></Button>
      </li>)}</ul>
      <div className="preset-editor">
        <div className="section-heading"><h3>{editing ? `编辑 ${preset!.name}` : '新建预设'}</h3>
          {editing && canManage && preset!.id !== 'default' && <Button onClick={() => setRemove(preset)}><Trash2 size={15} aria-hidden />删除</Button>}</div>
        {preset?.redacted && <p className="notice">当前账号只能查看脱敏配置；管理员可编辑并保存。</p>}
        <label>预设名称<input value={name} onChange={event => setName(event.target.value)} readOnly={!canManage} maxLength={80} /></label>
        <label>任务并发<input type="number" min={1} max={32} value={concurrency} onChange={event => setConcurrency(Number(event.target.value))} readOnly={!canManage} /></label>
        <label>配置 YAML<textarea rows={22} spellCheck={false} value={content} readOnly={!canManage} onChange={event => setContent(event.target.value)} /></label>
        {preset?.form_text && preset.mode === 'form' && <details><summary>按分类查看当前配置</summary>
          {Object.entries(preset.form_text).map(([section, text]) => <div key={section}><h4>{section}</h4><pre>{text}</pre></div>)}
        </details>}
        {canManage && <div className="actions"><Button className="primary" disabled={busy || !name.trim()} onClick={() => void save()}><Save size={15} aria-hidden />{busy ? '正在保存…' : '保存预设'}</Button></div>}
        {message && <p role={message.includes('已保存') ? 'status' : 'alert'} className={message.includes('已保存') ? '' : 'error-text'}>{message}</p>}
        {!presets.length && <State title="暂无预设" detail="新建预设后可提交扫描。"><FileCog size={22} aria-hidden /></State>}
      </div>
    </div>
    {remove && <Confirm title="删除刮削预设" detail={`确定删除“${remove.name}”吗？引用它的任务将无法再使用该预设。`} label="确认删除"
      onClose={() => setRemove(undefined)} action={removePreset} />}
  </section>;
}
