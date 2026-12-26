import { useEffect, useMemo, useRef, useState } from 'react';
import { FileCog, Plus, Save, Trash2 } from 'lucide-react';
import { errorMessage, request } from '../../api';
import { useApi } from '../../query';
import { Button, Failure, State } from '../../ui';
import { Confirm } from '../settings/controls';
import {
  CopyCrawlersEditor, CrawlerSelectionEditor, CropEngineEditor, FieldControl, MediaTypesEditor,
  ProxyFreeEditor, TranslatorEnginesEditor, UnknownFieldsPanel,
} from './fields';
import type { SourceOption } from './fields';
import {
  TABS, asRecord, canSyncPresetDraft, cloneValues, collectUnknownPaths, formForApi, getPath, labelForPath, mediaTypes,
  saveDraftOutcome, selectionValues, setPath, sameValues, validatePreset,
} from './model';
import type { FormValues, Issue } from './model';
import './preset-editor.css';

type PresetMode = 'form' | 'yaml';

type Preset = {
  id: string; name: string; mode: PresetMode; task_concurrency?: number;
  content?: string; form?: FormValues; form_values?: FormValues; form_text?: Record<string, string>;
  redacted?: boolean; crawler_warnings?: string[]; updated_at?: string;
  copy_crawler_details?: SourceOption[]; copy_crawler_all_unavailable?: boolean;
};

type CrawlerCatalog = { sources: SourceOption[]; defaults: string[] };
type Notice = { kind: 'ok' | 'warn' | 'error'; text: string };

const presetsPath = '/api/presets';

export function Presets({ canManage }: { canManage: boolean }) {
  const query = useApi<Preset[]>(presetsPath);
  const crawlerQuery = useApi<CrawlerCatalog>('/api/copy-crawlers');
  const presets = query.data ?? [];
  const [selected, setSelected] = useState('');
  const [creating, setCreating] = useState(false);
  const [name, setName] = useState('');
  const [concurrency, setConcurrency] = useState<number | string>(1);
  const [mode, setMode] = useState<PresetMode>('form');
  const [values, setValues] = useState<FormValues>({});
  const [yaml, setYaml] = useState('');
  const [tab, setTab] = useState('scanner');
  const [notice, setNotice] = useState<Notice[]>([]);
  const [issues, setIssues] = useState<Issue[]>([]);
  const [busy, setBusy] = useState(false);
  const [dirty, setDirty] = useState(false);
  const [remove, setRemove] = useState<Preset>();
  const yamlSource = useRef<{ yaml: string; values: FormValues } | null>(null);
  const loaded = useRef<string | undefined>(undefined);
  const draftVersion = useRef(0);
  const contextVersion = useRef(0);
  const dirtyRef = useRef(false);

  const preset = creating ? undefined : presets.find(item => item.id === selected);
  const editing = Boolean(preset) && !creating;
  const editable = canManage && (creating || !preset?.redacted);
  const activeTab = TABS.find(item => item.id === tab) ?? TABS[0];
  const errors = useMemo(() => Object.fromEntries(issues.map(issue => [issue.path, issue.message])), [issues]);
  const unknownPaths = useMemo(() => collectUnknownPaths(values), [values]);
  const crawlerSources = useMemo(() => crawlerQuery.data?.sources ?? [], [crawlerQuery.data]);
  const copyDefaults = useMemo(() => crawlerQuery.data?.defaults ?? ['dmm', 'jav321'], [crawlerQuery.data]);
  const categories = useMemo(() => mediaTypes(values).flatMap(item => {
    const id = String(item.id ?? '').trim().toLowerCase();
    if (!id) return [];
    const detector = String(item.detector ?? '');
    return [{
      id, name: String(item.name ?? '').trim() || id,
      detail: detector === 'fallback' ? '默认兜底分类' : detector === 'cid' ? 'CID 内置识别' : '文件名识别',
    }];
  }), [values]);

  useEffect(() => {
    if (creating) return;
    if (!presets.length) { setSelected(''); return; }
    if (!presets.some(item => item.id === selected)) setSelected(presets[0].id);
  }, [creating, presets, selected]);

  useEffect(() => {
    if (creating || !preset) return;
    if (!canSyncPresetDraft(loaded.current, preset.id, dirtyRef.current)) return;
    const nextValues = cloneValues(preset.form_values ?? preset.form ?? {});
    const nextMode: PresetMode = preset.mode === 'yaml' ? 'yaml' : 'form';
    setName(preset.name);
    setConcurrency(preset.task_concurrency ?? 1);
    setMode(nextMode);
    setYaml(preset.content ?? '');
    setValues(nextValues);
    setIssues([]);
    dirtyRef.current = false;
    setDirty(false);
    yamlSource.current = preset.content && (nextMode === 'yaml' || preset.id === 'default')
      ? { yaml: preset.content, values: cloneValues(nextValues) } : null;
    if (loaded.current !== preset.id) { setTab('scanner'); loaded.current = preset.id; }
    const warnings = preset.crawler_warnings ?? [];
    if (warnings.length) setNotice(current => current.length ? current : warnings.map(text => ({ kind: 'warn' as const, text })));
  }, [creating, preset?.id, preset?.updated_at]);

  function markDirty() {
    draftVersion.current += 1;
    if (!dirtyRef.current) { dirtyRef.current = true; setDirty(true); }
  }

  function clearFeedback() {
    setIssues([]);
    setNotice(current => current.filter(item => item.kind === 'warn'));
  }

  function choose(id: string) {
    if (busy) return;
    contextVersion.current += 1;
    draftVersion.current += 1;
    dirtyRef.current = false;
    setDirty(false);
    setCreating(false);
    setSelected(id);
    setNotice([]);
    setIssues([]);
  }

  function startNew() {
    if (busy) return;
    const base = presets.find(item => item.id === 'default') ?? presets[0];
    const baseValues = cloneValues(base?.form_values ?? base?.form ?? {});
    const engines = getPath(baseValues, 'translator.translation_engines');
    if (!Array.isArray(engines) || engines.length === 0) {
      setPath(baseValues, 'translator.translation_engines', [{ name: 'google' }, { name: 'mymemory' }]);
    }
    if (!Array.isArray(getPath(baseValues, 'copywriting.copy_crawlers'))) {
      setPath(baseValues, 'copywriting.copy_crawlers', [...copyDefaults]);
    }
    contextVersion.current += 1;
    draftVersion.current += 1;
    dirtyRef.current = false;
    setDirty(false);
    setCreating(true);
    setSelected('');
    setValues(baseValues);
    setName('');
    setConcurrency(base?.task_concurrency ?? 1);
    setMode('form');
    setYaml('');
    setTab('scanner');
    setNotice([]);
    setIssues([]);
    yamlSource.current = null;
    loaded.current = 'new';
  }

  function setField(path: string, value: unknown) {
    setValues(previous => {
      const next = cloneValues(previous);
      setPath(next, path, value);
      return next;
    });
    markDirty();
    setIssues(current => current.filter(issue => issue.path !== path && !issue.path.startsWith(`${path}.`)));
    setNotice(current => current.filter(item => item.kind === 'warn'));
  }

  function touchYaml(value: string) {
    setYaml(value);
    yamlSource.current = null;
    markDirty();
    clearFeedback();
  }

  function patchMediaType(index: number, patch: Record<string, unknown>) {
    setValues(previous => {
      const next = cloneValues(previous);
      const types = mediaTypes(next);
      const current = { ...(types[index] ?? {}) };
      const oldId = String(current.id ?? '').trim().toLowerCase();
      const merged = { ...current, ...patch };
      if (patch.detector === 'fallback') merged.fallback = true;
      else if (patch.detector) merged.fallback = false;
      types[index] = merged;
      setPath(next, 'scanner.media_types', types);
      const nextId = String(merged.id ?? '').trim().toLowerCase();
      if (oldId !== nextId) {
        const selection = asRecord(getPath(next, 'crawler.selection'));
        if (oldId && nextId && !Array.isArray(selection[nextId]) && Array.isArray(selection[oldId])) selection[nextId] = selection[oldId];
        if (oldId) delete selection[oldId];
        if (nextId && !Array.isArray(selection[nextId])) selection[nextId] = [];
        setPath(next, 'crawler.selection', selection);
      }
      return next;
    });
    markDirty();
    clearFeedback();
  }

  function addMediaType() {
    setValues(previous => {
      const next = cloneValues(previous);
      const types = mediaTypes(next);
      types.push({ id: '', name: '', priority: 0, detector: 'regex', identifier_kind: 'dvdid', pattern: '', avid_format: '{avid}', fallback: false });
      setPath(next, 'scanner.media_types', types);
      return next;
    });
    markDirty();
    clearFeedback();
  }

  function removeMediaType(index: number) {
    setValues(previous => {
      const next = cloneValues(previous);
      const types = mediaTypes(next);
      const removed = types[index];
      types.splice(index, 1);
      setPath(next, 'scanner.media_types', types);
      const removedId = String(removed?.id ?? '').trim().toLowerCase();
      if (removedId) {
        const selection = asRecord(getPath(next, 'crawler.selection'));
        delete selection[removedId];
        setPath(next, 'crawler.selection', selection);
      }
      return next;
    });
    markDirty();
    clearFeedback();
  }

  async function changeMode(nextMode: PresetMode) {
    if (nextMode === mode || !editable || busy) return;
    setBusy(true);
    clearFeedback();
    try {
      if (nextMode === 'yaml') {
        const cached = yamlSource.current;
        if (cached && sameValues(values, cached.values)) {
          setYaml(cached.yaml);
        } else {
          const result = await request<{ content?: string; crawler_warnings?: string[] }>('/api/presets/convert', {
            method: 'POST', data: { mode: 'form', form: formForApi(values) },
          });
          const content = result.content ?? '';
          setYaml(content);
          yamlSource.current = { yaml: content, values: cloneValues(values) };
          if (result.crawler_warnings?.length) setNotice(result.crawler_warnings.map(text => ({ kind: 'warn' as const, text })));
        }
      } else {
        const cached = yamlSource.current;
        if (cached && cached.yaml === yaml) {
          setValues(cloneValues(cached.values));
        } else {
          const result = await request<{ form?: FormValues; crawler_warnings?: string[] }>('/api/presets/convert', {
            method: 'POST', data: { mode: 'yaml', content: yaml },
          });
          const form = cloneValues(result.form ?? {});
          setValues(form);
          yamlSource.current = { yaml, values: cloneValues(form) };
          if (result.crawler_warnings?.length) setNotice(result.crawler_warnings.map(text => ({ kind: 'warn' as const, text })));
        }
      }
      setMode(nextMode);
      markDirty();
    } catch (error) {
      setNotice([{ kind: 'error', text: errorMessage(error) }]);
    } finally {
      setBusy(false);
    }
  }

  async function save() {
    if (!editable || busy) return;
    const found = validatePreset(values, { name, taskConcurrency: concurrency });
    setIssues(found);
    if (found.length) {
      setNotice([{ kind: 'error', text: `请修正 ${found.length} 项后再保存。` }]);
      return;
    }
    if (mode === 'yaml' && !yaml.trim()) {
      setNotice([{ kind: 'error', text: 'YAML 内容不能为空' }]);
      return;
    }
    const savedContext = contextVersion.current;
    const savedVersion = draftVersion.current;
    setBusy(true);
    setNotice([]);
    try {
      if (mode === 'yaml') {
        await request('/api/presets/convert', { method: 'POST', data: { mode: 'yaml', content: yaml } });
      }
      const taskConcurrency = Math.max(1, Math.min(32, Number(concurrency) || 1));
      const body = mode === 'yaml'
        ? { name: name.trim(), mode: 'yaml', content: yaml, task_concurrency: taskConcurrency }
        : { name: name.trim(), mode: 'form', content: '', form: formForApi(values), task_concurrency: taskConcurrency };
      const saved = await request<Preset>(editing ? `${presetsPath}/${encodeURIComponent(preset!.id)}` : presetsPath, {
        method: editing ? 'PUT' : 'POST', data: body,
      });
      await query.refetch();
      const outcome = saveDraftOutcome({
        savedContext, currentContext: contextVersion.current, savedVersion, currentVersion: draftVersion.current,
      });
      if (outcome === 'keep-context') {
        // The editor moved on to another preset/new preset while the request
        // was running: keep that context instead of stealing selection.
        setNotice([{ kind: 'warn', text: '之前的预设已在后台保存；当前编辑未被覆盖。' }]);
        return;
      }
      if (outcome === 'keep-draft') {
        // Keep the newer draft and flag it unsaved instead of replaying the
        // stale response (or a refetch of the saved preset) over it.
        if (!editing) { loaded.current = saved.id; setCreating(false); setSelected(saved.id); }
        else loaded.current = saved.id;
        dirtyRef.current = true;
        setDirty(true);
        setNotice([
          ...(saved.crawler_warnings ?? []).map(text => ({ kind: 'warn' as const, text })),
          { kind: 'warn', text: '预设已保存，但保存期间继续编辑了草稿；当前草稿尚未保存，请再次保存。' },
        ]);
        return;
      }
      loaded.current = saved.id;
      setCreating(false);
      setSelected(saved.id);
      setIssues([]);
      setName(saved.name);
      setConcurrency(saved.task_concurrency ?? taskConcurrency);
      setMode(saved.mode === 'yaml' ? 'yaml' : 'form');
      setYaml(saved.content ?? '');
      const savedValues = cloneValues(saved.form_values ?? saved.form ?? values);
      setValues(savedValues);
      yamlSource.current = saved.mode === 'yaml' ? { yaml: saved.content ?? '', values: cloneValues(savedValues) } : null;
      dirtyRef.current = false;
      setDirty(false);
      setNotice([
        ...(saved.crawler_warnings ?? []).map(text => ({ kind: 'warn' as const, text })),
        { kind: 'ok', text: '预设已保存。' },
      ]);
    } catch (error) {
      setNotice([{ kind: 'error', text: errorMessage(error) }]);
    } finally {
      setBusy(false);
    }
  }

  async function removePreset() {
    if (!remove) return;
    setBusy(true);
    try {
      await request(`${presetsPath}/${encodeURIComponent(remove.id)}`, { method: 'DELETE' });
      setRemove(undefined);
      setSelected('');
      await query.refetch();
      setNotice([{ kind: 'ok', text: '预设已删除。' }]);
    } catch (error) {
      setNotice([{ kind: 'error', text: errorMessage(error) }]);
    } finally {
      setBusy(false);
    }
  }

  if (query.isError) return <Failure title="预设加载失败" error={query.error} retry={query.refetch} />;
  if (!query.data) return <State title="正在读取预设" mode="loading" />;

  return <section className="panel preset-manager" aria-label="刮削预设">
    <div className="section-heading"><div><h2>刮削预设</h2><p>逐项编辑扫描、网络、爬虫、整理和翻译设置；完整 YAML 保留在 config.yml 模式。</p></div>
      {canManage && <Button onClick={startNew} disabled={busy}><Plus size={16} aria-hidden />新建预设</Button>}</div>
    <div className="preset-layout">
      <ul className="preset-list" aria-label="预设列表">{presets.map(item => <li key={item.id}>
        <Button className={item.id === selected && !creating ? 'preset-current' : undefined} aria-pressed={item.id === selected && !creating}
          disabled={busy} onClick={() => choose(item.id)}>{item.name}<small>{item.id === 'default' ? '默认预设' : item.id} · {item.mode === 'form' ? '可视化表单' : 'config.yml'}{item.redacted ? ' · 敏感字段已隐藏' : ''}</small></Button>
      </li>)}</ul>
      {!presets.length && !creating && <State title="暂无预设" detail="新建预设后可开始刮削。"><FileCog size={22} aria-hidden /></State>}
      {(presets.length > 0 || creating) && <div className="preset-editor">
        <div className="section-heading"><h3>{creating ? '新建预设' : editing ? `编辑 ${preset!.name}` : '选择预设'}</h3>
          {editing && canManage && preset!.id !== 'default' && <Button onClick={() => setRemove(preset)} disabled={busy}><Trash2 size={15} aria-hidden />删除</Button>}</div>
        {preset?.redacted && <p className="notice">当前账号只能查看脱敏配置；管理员可编辑并保存。</p>}
        <div className="preset-meta">
          <label>预设名称<input value={name} readOnly={!editable} maxLength={80} onChange={event => { setName(event.target.value); markDirty(); setIssues(current => current.filter(issue => issue.path !== 'name')); setNotice(current => current.filter(item => item.kind === 'warn')); }} /></label>
          <label>任务并发<input type="number" min={1} max={32} value={concurrency} disabled={!editable} onChange={event => { setConcurrency(event.target.value === '' ? '' : Number(event.target.value)); markDirty(); setIssues(current => current.filter(issue => issue.path !== 'task_concurrency')); setNotice(current => current.filter(item => item.kind === 'warn')); }} /></label>
          <label>配置来源<select value={mode} disabled={!editable || busy} onChange={event => void changeMode(event.target.value as PresetMode)}>
            <option value="form">可视化表单</option><option value="yaml">config.yml</option>
          </select></label>
        </div>
        {errors.name && <p className="preset-field-error" role="alert">{errors.name}</p>}
        {errors.task_concurrency && <p className="preset-field-error" role="alert">{errors.task_concurrency}</p>}
        {preset?.mode === 'yaml' && mode === 'form' && <p className="notice">此预设原本以 config.yml 保存；以可视化表单存盘会重新生成 YAML，原有注释无法保留。未知配置项仍会保留。</p>}
        {busy && <p role="status">正在转换或保存，请稍候…</p>}
        {dirty && <p className="notice" role="status">有未保存的更改。</p>}
        {mode === 'form' ? <>
          <nav className="preset-tabs" aria-label="配置分类">{TABS.map(item => <button type="button" key={item.id} className="button preset-tab"
            aria-current={tab === item.id ? 'page' : undefined} onClick={() => setTab(item.id)}>{item.label}</button>)}</nav>
          <section className="preset-tab-panel" aria-label={activeTab.label}>
            <div className="preset-tab-intro"><strong>{activeTab.label}</strong><span>{activeTab.description}</span></div>
            {!!activeTab.fields.length && <div className="preset-fields">{activeTab.fields.map(field => <FieldControl key={field.path} field={field}
              value={getPath(values, field.path)} disabled={!editable} error={errors[field.path]}
              onChange={value => setField(field.path, value)} />)}</div>}
            {activeTab.extra === 'media-types' && <MediaTypesEditor types={mediaTypes(values)} disabled={!editable} errors={errors}
              onPatch={patchMediaType} onAdd={addMediaType} onRemove={removeMediaType} />}
            {activeTab.extra === 'proxy-free' && <ProxyFreeEditor value={getPath(values, 'network.proxy_free')} disabled={!editable}
              errors={errors} onChange={value => setField('network.proxy_free', value)} />}
            {activeTab.extra === 'selection' && <CrawlerSelectionEditor categories={categories}
              selection={selectionValues(values)} sources={crawlerSources} disabled={!editable} errors={errors}
              onChange={value => setField('crawler.selection', value)} />}
            {activeTab.extra === 'copy-crawlers' && <CopyCrawlersEditor value={getPath(values, 'copywriting.copy_crawlers')}
              sources={crawlerSources} defaults={copyDefaults} disabled={!editable}
              details={preset?.copy_crawler_details} allUnavailable={preset?.copy_crawler_all_unavailable}
              error={errors['copywriting.copy_crawlers']}
              onChange={value => setField('copywriting.copy_crawlers', value)} />}
            {activeTab.extra === 'translator-engine' && <TranslatorEnginesEditor engines={getPath(values, 'translator.translation_engines')}
              aiEnabled={getPath(values, 'translator.ai_enabled') === true} disabled={!editable} errors={errors}
              onChange={value => setField('translator.translation_engines', value)} />}
            {activeTab.extra === 'crop-engine' && <CropEngineEditor engine={getPath(values, 'summarizer.cover.crop.engine')}
              disabled={!editable} error={errors['summarizer.cover.crop.engine']}
              onChange={value => setField('summarizer.cover.crop.engine', value)} />}
          </section>
        </> : <label className="preset-yaml">配置 YAML
          <textarea rows={24} spellCheck={false} value={yaml} readOnly={!editable} onChange={event => touchYaml(event.target.value)} />
          <small>保存时保留注释与未知字段；切换到可视化表单会重新生成 YAML。服务端校验失败时会显示可读原因。</small>
        </label>}
        <UnknownFieldsPanel paths={unknownPaths} compact={preset?.mode === 'yaml' && mode === 'form'} />
        {issues.length > 0 && <div className="preset-errors" role="alert"><strong>请修正以下问题：</strong>
          <ul>{issues.map(issue => <li key={`${issue.path}-${issue.message}`}><span>{labelForPath(issue.path)}</span>：{issue.message}</li>)}</ul>
        </div>}
        {notice.map((item, index) => item.kind === 'error'
          ? <p key={index} className="error-text" role="alert">{item.text}</p>
          : <p key={index} className={item.kind === 'warn' ? 'notice' : undefined} role="status">{item.text}</p>)}
        {editable && <div className="actions"><Button className="primary" disabled={busy} onClick={() => void save()}><Save size={15} aria-hidden />保存预设</Button></div>}
        {preset?.form_text && <details className="preset-form-text"><summary>查看已保存的分类 YAML</summary>
          {Object.entries(preset.form_text).map(([section, text]) => <div key={section}><h4>{section}</h4><pre>{text}</pre></div>)}
        </details>}
      </div>}
    </div>
    {remove && <Confirm title="删除刮削预设" detail={`确定删除“${remove.name}”吗？引用它的任务将无法再使用该预设。`} label="确认删除"
      onClose={() => setRemove(undefined)} action={removePreset} />}
  </section>;
}
