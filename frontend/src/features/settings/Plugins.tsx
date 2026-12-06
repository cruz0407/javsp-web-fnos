import { useRef, useState } from 'react';
import { errorMessage } from '../../api';
import { useApi } from '../../query';
import { Button, State } from '../../ui';
import { dateTime, put, QueryContent, segment, useCommand } from './controls';
import { isZipFile, marketEntryState, marketPath } from './plugin-contract';
import type { InstallPreflight, MarketEntry, MarketIndex } from './plugin-contract';
import { confirmInstall, marketPreflight, uploadPreflight } from './plugin-install';

const path = '/api/sakura/plugins';
const capabilityLabels = { metadata: '元数据', ranking: '榜单', actor_movies: '演员作品', network: '联网权限' } as const;
type Capability = keyof typeof capabilityLabels;
type Flags = Record<Capability, boolean>;

type Board = { source: string; board: string; name: string; periods: string[]; default_period: string };
type SettingsError = { loc: (string | number)[]; type: string; msg: string };
type SchemaNode = {
  type?: string; title?: string; description?: string; default?: unknown; enum?: unknown[];
  anyOf?: SchemaNode[]; format?: string; writeOnly?: boolean; 'x-sensitive'?: boolean;
};
type SettingsSchema = { properties?: Record<string, SchemaNode>; required?: string[]; title?: string };
type PluginSummary = {
  id: string; display_name: string; version?: string | null; description?: string | null;
  author?: string | null; homepage?: string | null; mounted: boolean; configured: boolean;
  compatible: boolean; error_code?: string | null; error?: string | null;
  missing_files: string[]; config: Flags; capabilities: Flags;
  diagnostics: { boards: Board[]; unsupported: string[]; ignored_jobs: number; python_version?: string | null; settings_errors: SettingsError[] };
};
type PluginList = {
  root: string; config_file: string; required_files: string[]; revision: string; plugins: PluginSummary[];
};
type PluginDetail = PluginSummary & {
  revision: string; root: string; config_file: string; required_files: string[];
  settings: Record<string, unknown>; settings_hidden: boolean;
  settings_summary: { field_count: number; types: Record<string, number> };
  sensitive: string[]; sensitive_set: string[];
  settings_schema: SettingsSchema | null; settings_errors: SettingsError[];
};
type SaveResult = { ok: boolean; revision: string; config: Flags };

function unwrap(node: SchemaNode): SchemaNode {
  const candidates = node.anyOf?.filter(item => item.type !== 'null') ?? [];
  if (candidates.length !== 1) return node;
  return {
    ...candidates[0], title: node.title ?? candidates[0].title,
    description: node.description ?? candidates[0].description,
  };
}

function sensitiveField(node: SchemaNode) {
  return node.format === 'password' || node.writeOnly === true || node['x-sensitive'] === true
    || (node.anyOf?.some(sensitiveField) ?? false);
}

function fieldKind(node: SchemaNode) {
  const value = unwrap(node);
  if (value.enum?.length) return 'select';
  if (value.type === 'boolean') return 'boolean';
  if (value.type === 'integer' || value.type === 'number') return 'number';
  if (value.type === 'string') return 'text';
  return 'json';
}

function fieldLabel(name: string, node: SchemaNode) {
  return node.title || unwrap(node).title || name;
}

function initialValues(detail: PluginDetail) {
  const values: Record<string, unknown> = {};
  for (const [name, node] of Object.entries(detail.settings_schema?.properties ?? {})) {
    if (sensitiveField(node)) continue;
    if (name in detail.settings) values[name] = detail.settings[name];
    else if (node.default !== undefined) values[name] = node.default;
    else values[name] = fieldKind(node) === 'json' ? '' : fieldKind(node) === 'boolean' ? false : '';
  }
  return values;
}

function initialJson(detail: PluginDetail) {
  return detail.settings_hidden ? '{}' : JSON.stringify(detail.settings, null, 2);
}

function Toggle({ name, label, checked, disabled, hint, onChange }: {
  name: string; label: string; checked: boolean; disabled: boolean; hint: string;
  onChange: (checked: boolean) => void;
}) {
  return <label className="plugin-toggle">
    <input type="checkbox" name={name} checked={checked} disabled={disabled} onChange={event => onChange(event.currentTarget.checked)} />
    <span><strong>{label}</strong><small>{hint}</small></span>
  </label>;
}

function PluginEditor({ plugin, onSaved }: { plugin: PluginSummary; onSaved: () => Promise<unknown> }) {
  const detail = useApi<PluginDetail>(`${path}/${segment(plugin.id)}`);
  return <QueryContent query={detail} title="插件配置">
    {data => <PluginForm detail={data} onSaved={async () => { await detail.refetch(); await onSaved(); }} />}
  </QueryContent>;
}

function PluginForm({ detail, onSaved }: { detail: PluginDetail; onSaved: () => Promise<unknown> }) {
  const command = useCommand();
  const [flags, setFlags] = useState<Flags>({ ...detail.config });
  const [values, setValues] = useState<Record<string, unknown>>(() => initialValues(detail));
  const [secrets, setSecrets] = useState<Record<string, string>>({});
  const [jsonText, setJsonText] = useState(() => initialJson(detail));
  const properties = detail.settings_schema?.properties;
  const required = new Set(detail.settings_schema?.required ?? []);
  const hasSchema = Boolean(properties && Object.keys(properties).length);

  function toggle(name: Capability, checked: boolean) {
    setFlags(current => ({ ...current, [name]: checked }));
  }

  function capabilityDisabled(name: Capability) {
    if (name === 'network') return !flags.network && !detail.compatible;
    return !flags[name] && (!detail.compatible || !detail.capabilities[name]);
  }

  function fieldValue(name: string, node: SchemaNode) {
    const kind = fieldKind(node);
    const raw = values[name];
    if (kind === 'boolean') return Boolean(raw);
    if (kind === 'select') {
      const options = unwrap(node).enum ?? [];
      const candidate = options.find(item => String(item) === String(raw ?? ''));
      if (candidate === undefined) throw new Error(`${fieldLabel(name, node)} 的选项无效`);
      return candidate;
    }
    if (kind === 'number') {
      if (raw === '' || raw == null) {
        if (required.has(name)) throw new Error(`${fieldLabel(name, node)} 不能为空`);
        return null;
      }
      const number = Number(raw);
      if (!Number.isFinite(number)) throw new Error(`${fieldLabel(name, node)} 必须是数字`);
      return number;
    }
    if (kind === 'json') {
      if (typeof raw !== 'string' || !raw.trim()) return null;
      try {
        return JSON.parse(raw);
      } catch {
        throw new Error(`${fieldLabel(name, node)} 必须是 JSON`);
      }
    }
    return String(raw ?? '');
  }

  function payload() {
    const settings: Record<string, unknown> = {};
    let mode: 'merge' | 'replace' = 'merge';
    if (hasSchema) {
      for (const [name, node] of Object.entries(properties!)) {
        if (sensitiveField(node)) {
          const value = secrets[name]?.trim();
          if (value) settings[name] = value;
          continue;
        }
        settings[name] = fieldValue(name, node);
      }
    } else {
      let parsed: unknown;
      try {
        parsed = JSON.parse(jsonText || '{}');
      } catch {
        throw new Error('自定义设置必须是 JSON 对象');
      }
      if (!parsed || typeof parsed !== 'object' || Array.isArray(parsed)) throw new Error('自定义设置必须是 JSON 对象');
      Object.assign(settings, parsed);
      mode = detail.settings_hidden ? 'merge' : 'replace';
    }
    return { revision: detail.revision, ...flags, settings, settings_mode: mode };
  }

  async function save() {
    await put<SaveResult>(`${path}/${segment(detail.id)}`, payload());
    setSecrets({});
    if (!hasSchema) setJsonText(detail.settings_hidden ? '{}' : JSON.stringify(JSON.parse(jsonText || '{}'), null, 2));
    await onSaved();
    return '已保存，下一次插件调用生效。';
  }

  return <div className="plugin-editor">
    {!detail.compatible && detail.error && <p className="error-text" role="alert">{detail.error}</p>}
    {detail.settings_hidden && <p className="notice">现有自定义设置不回传浏览器（{detail.settings_summary.field_count} 个字段）。留空或未填字段保留旧值，只有你显式填写的字段会更新。</p>}
    {detail.settings_errors.length > 0 && <div className="error-text" role="alert"><p>当前自定义设置未通过插件校验：</p><ul>
      {detail.settings_errors.map((item, index) => <li key={index}>{item.loc.join('.') || '设置'}：{item.msg}</li>)}
    </ul></div>}
    <fieldset className="plugin-toggles"><legend>能力与权限</legend>
      {(Object.keys(capabilityLabels) as Capability[]).map(name => <Toggle key={name} name={name}
        label={capabilityLabels[name]} checked={flags[name]} disabled={capabilityDisabled(name)}
        hint={name === 'network' ? (detail.compatible ? '允许插件发起联网请求' : '插件不可兼容，无法开启')
          : detail.capabilities[name] ? '插件已声明' : '插件未声明'} onChange={checked => toggle(name, checked)} />)}
    </fieldset>
    {hasSchema ? <fieldset className="plugin-fields"><legend>自定义设置</legend>
      {Object.entries(properties!).map(([name, node]) => {
        const kind = fieldKind(node);
        const label = fieldLabel(name, node);
        const sensitive = sensitiveField(node);
        const requiredMark = required.has(name) ? ' *' : '';
        const description = node.description || unwrap(node).description;
        return <div className="plugin-field" key={name}>
          {sensitive ? <label>{label}{requiredMark}
            <input type="password" aria-label={label} autoComplete="new-password"
              placeholder={detail.sensitive_set.includes(name) ? '已设置，留空保留' : '未设置'}
              value={secrets[name] ?? ''} onChange={event => { const value = event.currentTarget.value; setSecrets(current => ({ ...current, [name]: value })); }} />
          </label> : kind === 'boolean' ? <label className="plugin-checkbox">
            <input type="checkbox" aria-label={label} checked={Boolean(values[name])}
              onChange={event => { const checked = event.currentTarget.checked; setValues(current => ({ ...current, [name]: checked })); }} />
            <span>{label}{requiredMark}</span>
          </label> : kind === 'select' ? <label>{label}{requiredMark}
            <select aria-label={label} value={String(values[name] ?? '')}
              onChange={event => { const value = event.currentTarget.value; setValues(current => ({ ...current, [name]: value })); }}>
              {(unwrap(node).enum ?? []).map(option => <option key={String(option)} value={String(option)}>{String(option)}</option>)}
            </select>
          </label> : kind === 'number' ? <label>{label}{requiredMark}
            <input type="number" step="any" aria-label={label} value={String(values[name] ?? '')}
              onChange={event => { const value = event.currentTarget.value; setValues(current => ({ ...current, [name]: value })); }} />
          </label> : kind === 'json' ? <label>{label}{requiredMark}
            <textarea aria-label={label} value={String(values[name] ?? '')}
              onChange={event => { const value = event.currentTarget.value; setValues(current => ({ ...current, [name]: value })); }} />
          </label> : <label>{label}{requiredMark}
            <input aria-label={label} value={String(values[name] ?? '')}
              onChange={event => { const value = event.currentTarget.value; setValues(current => ({ ...current, [name]: value })); }} />
          </label>}
          {description && <small>{description}</small>}
          {sensitive && <small>敏感值不会回传浏览器；留空保留已保存值，填写后替换。</small>}
        </div>;
      })}
    </fieldset> : <fieldset className="plugin-fields"><legend>自定义设置</legend>
      <p>该插件未声明设置字段。现有值不会回传浏览器，请只填写要新增或更新的 JSON 字段；未填写字段和旧值保留。</p>
      <label>插件设置 JSON
        <textarea aria-label="插件设置 JSON" spellCheck={false} value={jsonText} onChange={event => setJsonText(event.currentTarget.value)} />
      </label>
    </fieldset>}
    {detail.diagnostics.boards.length > 0 && <p className="plugin-meta">榜单：{detail.diagnostics.boards.map(board => board.name).join('、')}</p>}
    {detail.diagnostics.unsupported.length > 0 && <p className="plugin-meta">不支持的扩展：{detail.diagnostics.unsupported.join('、')}</p>}
    {detail.diagnostics.ignored_jobs > 0 && <p className="plugin-meta">已忽略 {detail.diagnostics.ignored_jobs} 个定时任务。</p>}
    {command.feedback}
    <div className="actions"><Button className="primary" disabled={command.busy} onClick={() => void command.run(save)}>保存插件配置</Button></div>
  </div>;
}

function PluginCard({ plugin, onSaved }: { plugin: PluginSummary; onSaved: () => Promise<unknown> }) {
  const [open, setOpen] = useState(false);
  return <article className="plugin-card">
    <div className="plugin-head">
      <div>
        <h3>{plugin.display_name}</h3>
        <p className="plugin-meta"><code>{plugin.id}</code>{plugin.version ? ` · v${plugin.version}` : ''}{plugin.author ? ` · ${plugin.author}` : ''}</p>
      </div>
      <div className="actions"><Button aria-expanded={open} onClick={() => setOpen(value => !value)}>{open ? '收起配置' : '配置'}</Button></div>
    </div>
    <div className="plugin-meta">
      <span className={plugin.compatible ? 'media-badge' : 'media-badge plugin-badge-error'}>{plugin.compatible ? '兼容' : '不兼容'}</span>
      <span className="media-badge">{plugin.configured ? '已登记' : '未登记'}</span>
      {!plugin.mounted && <span className="media-badge plugin-badge-error">目录缺失</span>}
      {Object.entries(capabilityLabels).map(([name, label]) => plugin.capabilities[name as Capability]
        ? <span key={name} className="media-badge">{label}</span> : null)}
    </div>
    {plugin.description && <p>{plugin.description}</p>}
    {plugin.error && <p className="error-text" role="alert">{plugin.error}</p>}
    {plugin.missing_files.length > 0 && <p className="error-text">缺少文件：{plugin.missing_files.join('、')}</p>}
    {plugin.diagnostics.boards.length > 0 && <p className="plugin-meta">榜单：{plugin.diagnostics.boards.map(board => board.name).join('、')}</p>}
    {plugin.diagnostics.unsupported.length > 0 && <p className="plugin-meta">不支持的扩展：{plugin.diagnostics.unsupported.join('、')}</p>}
    {plugin.diagnostics.ignored_jobs > 0 && <p className="plugin-meta">已忽略 {plugin.diagnostics.ignored_jobs} 个定时任务。</p>}
    {open && <PluginEditor plugin={plugin} onSaved={onSaved} />}
  </article>;
}

function InstallReview({ result, busy, onCancel, onConfirm }: {
  result: InstallPreflight; busy: boolean; onCancel: () => void; onConfirm: () => void;
}) {
  const update = result.action === 'update';
  const compatible = result.compatibility.ok;
  return <section className="plugin-review" aria-label="插件安装预检">
    <div>
      <h3>{update ? '确认更新插件' : '确认安装插件'}</h3>
      <p className="plugin-meta"><strong>{result.plugin.name}</strong><code>{result.plugin.id}</code>
        <span className="media-badge">v{result.plugin.version}</span>
        <span className="media-badge">{result.installed ? '已安装' : '未安装'}</span>
      </p>
    </div>
    {result.plugin.description && <p>{result.plugin.description}</p>}
    {compatible ? <p className="plugin-review-ok" role="status">兼容性检查通过，可以{update ? '更新' : '安装'}。</p>
      : <div className="plugin-install-error" role="alert">
        <p>该插件当前不可安装：</p>
        <ul>{result.compatibility.reasons.map((reason, index) => <li key={`${index}-${reason}`}>{reason}</li>)}</ul>
      </div>}
    <div className="actions">
      <Button disabled={busy} onClick={onCancel}>取消</Button>
      <Button className="primary" disabled={busy || !compatible} onClick={onConfirm}>
        {busy ? '正在安装…' : update ? '确认更新' : '确认安装'}
      </Button>
    </div>
  </section>;
}

function PluginInstaller({ onInstalled }: { onInstalled: () => Promise<unknown> }) {
  const input = useRef<HTMLInputElement>(null);
  const [file, setFile] = useState<File>();
  const [review, setReview] = useState<InstallPreflight>();
  const [busy, setBusy] = useState(false);
  const [dragging, setDragging] = useState(false);
  const [error, setError] = useState<string>();
  const [notice, setNotice] = useState<string>();

  function choose() {
    if (!busy) input.current?.click();
  }

  async function preflight(next: File) {
    setFile(next);
    setReview(undefined);
    setError(undefined);
    setNotice(undefined);
    if (!isZipFile(next)) {
      setError('请选择 .zip 格式的插件包。');
      return;
    }
    setBusy(true);
    try {
      setReview(await uploadPreflight(next));
    } catch (reason) {
      setError(errorMessage(reason));
    } finally {
      setBusy(false);
    }
  }

  function cancel() {
    setReview(undefined);
    setFile(undefined);
    setError(undefined);
    setNotice('已取消，未安装插件。');
  }

  async function confirm(result: InstallPreflight) {
    setBusy(true);
    setError(undefined);
    setNotice(undefined);
    try {
      await confirmInstall(result.token);
      setReview(undefined);
      setFile(undefined);
      await onInstalled();
      setNotice(result.action === 'update' ? '插件已更新，插件列表已刷新。' : '插件已安装，插件列表已刷新。');
    } catch (reason) {
      setError(errorMessage(reason));
    } finally {
      setBusy(false);
    }
  }

  return <div className="plugin-install">
    <div className="plugin-install-head">
      <h3>安装 ZIP 插件</h3>
      <p className="plugin-meta">先上传预检，确认后才写入；桌面可拖拽，手机端点按选择文件。</p>
    </div>
    <div className={`plugin-dropzone${dragging ? ' is-dragging' : ''}`}
      onDragEnter={event => { event.preventDefault(); setDragging(true); }}
      onDragOver={event => { event.preventDefault(); setDragging(true); }}
      onDragLeave={() => setDragging(false)}
      onDrop={event => {
        event.preventDefault();
        setDragging(false);
        const next = event.dataTransfer.files[0];
        if (next) void preflight(next);
      }}
      onClick={choose}>
      <p><strong>{busy ? '正在预检插件包…' : '拖入 ZIP 插件包'}</strong></p>
      <p className="plugin-meta">支持 .zip；预检会显示插件名称、版本与兼容性诊断。</p>
      <Button disabled={busy} onClick={event => { event.stopPropagation(); choose(); }}>选择 ZIP 文件</Button>
      <input className="sr-only" ref={input} type="file" tabIndex={-1}
        accept=".zip,application/zip,application/x-zip-compressed" aria-label="选择插件 ZIP 文件"
        onChange={event => {
          const next = event.currentTarget.files?.[0];
          event.currentTarget.value = '';
          if (next) void preflight(next);
        }} />
    </div>
    {error && <div className="plugin-install-error" role="alert">
      <p>{error}</p>
      {file && !review && !busy && <div className="actions"><Button onClick={() => void preflight(file)}>重试预检</Button></div>}
    </div>}
    {review && <InstallReview result={review} busy={busy} onCancel={cancel} onConfirm={() => void confirm(review)} />}
    {notice && <p role="status">{notice}</p>}
  </div>;
}

function MarketCard({ entry, loading, disabled, onPreflight }: {
  entry: MarketEntry; loading: boolean; disabled: boolean; onPreflight: (entry: MarketEntry) => void;
}) {
  const state = marketEntryState(entry);
  return <article className="plugin-card plugin-market-card">
    <div className="plugin-head">
      <div>
        <h3>{entry.name}</h3>
        <p className="plugin-meta">
          <code>{entry.plugin_id}</code>
          <span className="media-badge">v{entry.version}</span>
          {entry.source && <span className="media-badge">{entry.source}</span>}
          {state.installedVersion && <span className="media-badge">已装 v{state.installedVersion}</span>}
          <span className={state.action === 'update' ? 'media-badge plugin-badge-update' : 'media-badge'}>{state.label}</span>
        </p>
      </div>
      {state.action && <div className="actions">
        <Button disabled={disabled || loading} onClick={() => onPreflight(entry)}>
          {loading ? '正在预检…' : state.action === 'update' ? '更新' : '安装'}
        </Button>
      </div>}
    </div>
    {entry.description && <p>{entry.description}</p>}
  </article>;
}

function PluginMarket({ onInstalled }: { onInstalled: () => Promise<unknown> }) {
  const [draft, setDraft] = useState('');
  const [search, setSearch] = useState('');
  const market = useApi<MarketIndex>(marketPath(search));
  const [review, setReview] = useState<InstallPreflight>();
  const [loadingId, setLoadingId] = useState<string>();
  const [retryEntry, setRetryEntry] = useState<MarketEntry>();
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState<string>();
  const [notice, setNotice] = useState<string>();

  async function preflight(entry: MarketEntry) {
    setReview(undefined);
    setRetryEntry(entry);
    setError(undefined);
    setNotice(undefined);
    setLoadingId(entry.plugin_id);
    try {
      setReview(await marketPreflight(entry));
    } catch (reason) {
      setError(errorMessage(reason));
    } finally {
      setLoadingId(undefined);
    }
  }

  async function confirm(result: InstallPreflight) {
    setBusy(true);
    setError(undefined);
    setNotice(undefined);
    try {
      await confirmInstall(result.token);
      setReview(undefined);
      await Promise.all([market.refetch(), onInstalled()]);
      setNotice(result.action === 'update' ? '插件已更新，插件列表已刷新。' : '插件已安装，插件列表已刷新。');
    } catch (reason) {
      setError(errorMessage(reason));
    } finally {
      setBusy(false);
    }
  }

  return <div className="plugin-market">
    <form className="plugin-market-search" role="search"
      onSubmit={event => { event.preventDefault(); setSearch(draft.trim()); }}>
      <label>搜索插件市场
        <input value={draft} onChange={event => setDraft(event.currentTarget.value)} placeholder="插件名称或 ID" />
      </label>
      <Button type="submit">搜索</Button>
      {(search || draft) && <Button onClick={() => { setDraft(''); setSearch(''); }}>清除</Button>}
    </form>
    {market.isError && <p className="plugin-meta" role="status">插件市场索引读取失败；仍可切换到“已安装”手动安装 ZIP。</p>}
    <QueryContent query={market} title="插件市场">{data => <>
      <div className="plugin-market-meta">
        <span>来源 <code>{data.source}</code></span>
        {data.updated_at && <span>索引更新于 {dateTime(data.updated_at)}</span>}
      </div>
      {data.entries.length
        ? <div className="plugin-market-list">{data.entries.map(entry => <MarketCard key={entry.plugin_id}
          entry={entry} loading={loadingId === entry.plugin_id} disabled={busy} onPreflight={entry => void preflight(entry)} />)}</div>
        : <State title="没有匹配的插件" detail="换个关键词，或切换到“已安装”手动安装 ZIP。" />}
    </>}</QueryContent>
    {error && <div className="plugin-install-error" role="alert">
      <p>{error}</p>
      {!busy && <div className="actions">
        {review ? <Button onClick={() => void confirm(review)}>重试确认</Button>
          : retryEntry ? <Button onClick={() => void preflight(retryEntry)}>重试预检</Button> : null}
      </div>}
    </div>}
    {review && <InstallReview result={review} busy={busy} onCancel={() => { setReview(undefined); setRetryEntry(undefined); setError(undefined); setNotice('已取消，未安装插件。'); }}
      onConfirm={() => void confirm(review)} />}
    {notice && <p role="status">{notice}</p>}
  </div>;
}

type PluginTab = 'installed' | 'market';

export function Plugins() {
  const plugins = useApi<PluginList>(path);
  const [tab, setTab] = useState<PluginTab>('installed');
  return <section className="panel plugin-manager">
    <div className="section-heading"><h2>插件管理</h2>
      <div className="plugin-tabs" role="tablist" aria-label="插件管理分类">
        <button type="button" role="tab" className="button" id="plugin-tab-installed"
          aria-controls="plugin-panel-installed" aria-selected={tab === 'installed'}
          onClick={() => setTab('installed')}>已安装</button>
        <button type="button" role="tab" className="button" id="plugin-tab-market"
          aria-controls="plugin-panel-market" aria-selected={tab === 'market'}
          onClick={() => setTab('market')}>插件市场</button>
      </div>
    </div>
    {tab === 'installed' && <div className="plugin-tabpanel" role="tabpanel"
      id="plugin-panel-installed" aria-labelledby="plugin-tab-installed">
      <div className="section-heading plugin-installed-heading">
        <h3>已安装插件</h3>
        <Button disabled={!plugins.data || plugins.isError} onClick={() => void plugins.refetch()}>重新检查</Button>
      </div>
      <PluginInstaller onInstalled={plugins.refetch} />
      {plugins.data && <div className="plugin-paths">
        <p>挂载目录 <code>{plugins.data.root}</code></p>
        <p>配置文件 <code>{plugins.data.config_file}</code></p>
        <p>每个插件目录需要 {plugins.data.required_files.map((name, index) => <span key={name}><code>{name}</code>{index < plugins.data!.required_files.length - 1 ? ' 和 ' : ''}</span>)}。</p>
      </div>}
      <QueryContent query={plugins} title="插件列表">{data => data.plugins.length
        ? <div className="plugin-list">{data.plugins.map(plugin => <PluginCard key={plugin.id} plugin={plugin} onSaved={plugins.refetch} />)}</div>
        : <State title="尚未挂载插件" detail="把插件包放到挂载目录后点击“重新检查”。插件目录中需要 manifest.json 和 __init__.py。" />}</QueryContent>
    </div>}
    {tab === 'market' && <div className="plugin-tabpanel" role="tabpanel"
      id="plugin-panel-market" aria-labelledby="plugin-tab-market"><PluginMarket onInstalled={plugins.refetch} /></div>}
  </section>;
}
