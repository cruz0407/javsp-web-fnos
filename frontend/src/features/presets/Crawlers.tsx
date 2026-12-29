import { useEffect, useState } from 'react';
import { FlaskConical, Plus, Save, Trash2 } from 'lucide-react';
import { Link } from 'react-router-dom';
import { errorMessage, request } from '../../api';
import { useApi, useTask } from '../../query';
import { Button, Failure, State, taskRoute } from '../../ui';
import { ManualVerificationPanel } from '../task/ManualVerification';
import { Confirm } from '../settings/controls';

type Crawler = {
  name: string; kind: 'built_in' | 'custom'; conflict?: boolean; choice?: string;
  explicit?: boolean; available?: boolean; reason?: string; warning?: string;
  built_in?: { exists?: boolean; available?: boolean; short_sha256?: string; reason?: string };
  custom?: { exists?: boolean; available?: boolean; short_sha256?: string; reason?: string };
};
type Catalog = { crawlers: Crawler[]; disabled_built_ins: string[]; retired_crawlers: string[] };
type Source = {
  name: string; kind: 'built_in' | 'custom'; source: string;
  effective?: string; explicit?: boolean; available?: boolean; reason?: string; warning?: string;
  versions?: Record<string, { source?: string; short_sha256?: string }>;
};

export function Crawlers({ canManage }: { canManage: boolean }) {
  const catalog = useApi<Catalog>('/api/crawler-config');
  const presets = useApi<{ id: string; name: string }[]>('/api/presets');
  const [selected, setSelected] = useState('');
  const [creating, setCreating] = useState(false);
  const [name, setName] = useState('');
  const [source, setSource] = useState('');
  const [original, setOriginal] = useState('');
  const [kind, setKind] = useState<'built_in' | 'custom'>('built_in');
  const [busy, setBusy] = useState(false);
  const [message, setMessage] = useState('');
  const [testValue, setTestValue] = useState('DEMO-001');
  const [presetId, setPresetId] = useState('default');
  const [result, setResult] = useState('');
  const [testTaskId, setTestTaskId] = useState('');
  const testTask = useTask(testTaskId || undefined);
  const [remove, setRemove] = useState<Crawler>();
  const items = catalog.data?.crawlers ?? [];

  useEffect(() => {
    if (creating) return;
    if (!items.length) { setSelected(''); return; }
    if (!items.some(item => item.name === selected)) setSelected(items[0].name);
  }, [creating, items, selected]);

  useEffect(() => {
    if (creating) { setName(''); setSource(''); setOriginal(''); return; }
    if (!selected) { setName(''); setSource(''); setOriginal(''); return; }
    let active = true;
    setBusy(true); setMessage(''); setSource('');
    request<Source>(`/api/crawler-config/${encodeURIComponent(selected)}`).then(value => {
      if (!active) return;
      setName(value.name); setOriginal(value.name); setKind(value.kind); setSource(value.source);
      if (value.available === false) setMessage(value.reason || '当前选择的版本不可用');
    }).catch(error => { if (active) setMessage(errorMessage(error)); })
      .finally(() => { if (active) setBusy(false); });
    return () => { active = false; };
  }, [creating, selected]);

  function startNew() {
    setCreating(true);
    setSelected(''); setName(''); setOriginal(''); setSource(''); setKind('custom');
    setMessage('自定义爬虫名称使用小写字母、数字和下划线，并定义 parse_data(movie)。');
  }

  async function save() {
    setBusy(true); setMessage('');
    try {
      await request<{ ok: boolean; name: string }>('/api/crawler-config/custom', {
        method: 'PUT', data: { name: name.trim(), original_name: original || null, source },
      });
      await catalog.refetch();
      setCreating(false);
      setSelected(name.trim()); setOriginal(name.trim()); setKind('custom');
      setMessage('爬虫已保存。');
    } catch (error) { setMessage(errorMessage(error)); }
    finally { setBusy(false); }
  }

  async function disable(item: Crawler) {
    await request(item.kind === 'custom' ? `/api/crawler-config/custom/${encodeURIComponent(item.name)}` : `/api/crawler-config/built-in/${encodeURIComponent(item.name)}`,
      { method: 'DELETE' });
    setRemove(undefined); setSelected(''); await catalog.refetch();
  }

  async function restore(value: string) {
    await request(`/api/crawler-config/built-in/${encodeURIComponent(value)}/restore`, { method: 'POST' });
    await catalog.refetch();
  }

  async function switchVersion(name: string, choice: 'built_in' | 'custom' | 'auto') {
    setBusy(true); setMessage('');
    try {
      await request(`/api/crawler-config/${encodeURIComponent(name)}/version`, { method: 'PUT', data: { choice } });
      await catalog.refetch();
      setSelected('');
      setSelected(name);
      setMessage(choice === 'auto' ? '已恢复自动解析：同名冲突默认使用镜像内置版本。' : '已保存版本选择，新任务立即生效。');
    } catch (error) { setMessage(errorMessage(error)); }
    finally { setBusy(false); }
  }

  async function test() {
    const taskId = `crawler-test-${crypto.randomUUID().replaceAll('-', '').slice(0, 12)}`;
    setBusy(true); setMessage(''); setResult(''); setTestTaskId(taskId);
    try {
      const value = await request<unknown>('/api/crawler-config/test', {
        method: 'POST', data: { name, input_value: testValue.trim(), preset_id: presetId, task_id: taskId },
      });
      setResult(JSON.stringify(value, null, 2));
    } catch (error) { setMessage(errorMessage(error)); }
    finally { setBusy(false); setTestTaskId(''); }
  }

  if (catalog.isError) return <Failure title="爬虫配置加载失败" error={catalog.error} retry={catalog.refetch} />;
  if (!catalog.data) return <State title="正在读取爬虫配置" mode="loading" />;
  return <section className="panel crawler-manager" aria-label="资料来源">
    <div className="section-heading"><div><h2>资料来源</h2><p>维护内置与自定义爬虫。实际启用哪些来源由刮削预设决定。</p></div>
      {canManage && <Button onClick={startNew}><Plus size={16} aria-hidden />新建自定义爬虫</Button>}</div>
    <div className="preset-layout">
      {(items.length > 0 || catalog.data.disabled_built_ins.length > 0) && <div>
        <ul className="preset-list" aria-label="爬虫列表">{items.map(item => <li key={item.name}>
          <Button aria-pressed={selected === item.name} className={selected === item.name ? 'preset-current' : undefined} onClick={() => { setCreating(false); setSelected(item.name); }}>
            {item.name}<small>{item.kind === 'custom' ? '自定义' : '内置'}{item.conflict ? ` · 同名冲突` : ''}</small>
          </Button>
        </li>)}</ul>
        {!!catalog.data.disabled_built_ins.length && <details><summary>已停用的内置爬虫（{catalog.data.disabled_built_ins.length}）</summary>
          <ul className="preset-list">{catalog.data.disabled_built_ins.map(value => <li key={value}><span>{value}</span>
            {canManage && <Button onClick={() => void restore(value)}>恢复</Button>}</li>)}</ul>
        </details>}
      </div>}
      <div className="preset-editor">
        <div className="section-heading"><h3>{original ? `编辑 ${original}` : '新建自定义爬虫'}</h3>
          {canManage && original && <Button onClick={() => setRemove({ name: original, kind })}><Trash2 size={15} aria-hidden />{kind === 'custom' ? '删除' : '停用'}</Button>}</div>
        {original && <div className="crawler-versions" role="group" aria-label="同名版本">
          {(['built_in', 'custom'] as const).filter(version => Boolean(
            (version === 'built_in' ? (catalog.data?.crawlers.find(item => item.name === original)?.built_in) : (catalog.data?.crawlers.find(item => item.name === original)?.custom))
          )).map(version => {
            const item = catalog.data?.crawlers.find(entry => entry.name === original);
            const info = version === 'built_in' ? item?.built_in : item?.custom;
            const active = item?.choice === version;
            const unavailable = info?.reason || (info?.exists ? '不可用' : '文件不存在');
            return <div key={version} className={`crawler-version-card${active ? ' current' : ''}`}>
              <strong>{version === 'built_in' ? '内置版本' : '自定义版本'}{active ? ' · 当前生效' : ''}</strong>
              <code>{info?.short_sha256 || '无可用文件'}</code>
              <small>{info?.exists && info.available !== false ? '可加载' : unavailable}</small>
              {canManage && info?.exists && info.available !== false && !active && <Button disabled={busy} onClick={() => void switchVersion(original, version)}>切换到此版本</Button>}
            </div>;
          })}
          {canManage && <Button disabled={busy} onClick={() => void switchVersion(original, 'auto')}>恢复自动（默认内置）</Button>}
          {catalog.data?.crawlers.find(item => item.name === original)?.warning && <p className="notice">{catalog.data?.crawlers.find(item => item.name === original)?.warning}</p>}
        </div>}
        <label>爬虫名称<input value={name} readOnly={!canManage || Boolean(original)} maxLength={64} onChange={event => setName(event.target.value)} /></label>
        <label>Python 源码（当前生效版本）<textarea rows={22} spellCheck={false} value={source} readOnly={!canManage} onChange={event => setSource(event.target.value)} /></label>
        {canManage && <div className="actions"><Button className="primary" disabled={busy || !name || !source} onClick={() => void save()}><Save size={15} aria-hidden />保存爬虫</Button></div>}
        {original && <div className="crawler-test"><h4>测试爬虫</h4><div className="filter-bar">
          <label>番号<input value={testValue} onChange={event => setTestValue(event.target.value)} /></label>
          <label>测试预设<select value={presetId} onChange={event => setPresetId(event.target.value)}>
            {(presets.data ?? []).map(item => <option key={item.id} value={item.id}>{item.name}</option>)}
          </select></label>
           <Button disabled={busy || !testValue.trim()} onClick={() => void test()}><FlaskConical size={15} aria-hidden />开始测试</Button>
        </div>
          {busy && testTaskId && <p className="film-note" role="status">
            单源测试已作为任务 <code>{testTaskId}</code> 运行。<Link to={taskRoute(testTaskId)}>在任务详情中打开</Link>，刷新后仍可继续人工验证。
          </p>}
          {busy && testTask.data && <ManualVerificationPanel task={testTask.data} refresh={() => testTask.refetch()} />}
        </div>}
        {busy && <p role="status">正在读取或执行，请稍候…</p>}
        {message && <p role="alert" className={message.includes('已保存') ? '' : 'error-text'}>{message}</p>}
        {result && <pre className="crawler-result">{result}</pre>}
      </div>
    </div>
    {remove && <Confirm title={remove.kind === 'custom' ? '删除自定义爬虫' : '停用内置爬虫'}
      detail={remove.kind === 'custom' ? `确定删除“${remove.name}”吗？引用它的预设将无法加载该爬虫。` : `确定停用“${remove.name}”吗？可随时恢复，镜像文件不会删除。`}
      label={remove.kind === 'custom' ? '确认删除' : '确认停用'} onClose={() => setRemove(undefined)} action={() => disable(remove)} />}
  </section>;
}
