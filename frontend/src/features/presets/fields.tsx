import { useEffect, useId, useMemo, useState } from 'react';
import { AlertTriangle, ArrowDown, ArrowUp, Plus, Trash2, X } from 'lucide-react';
import { Button } from '../../ui';
import type { FieldDef } from './model';
import { NAMING_VARIABLES, PROXY_SITES, asRecord, asStringList } from './model';

function FieldMessage({ id, error, description }: { id: string; error?: string; description?: string }) {
  return <>
    {description && <small className="preset-help">{description}</small>}
    {error && <span className="preset-field-error" id={`${id}-error`} role="alert">{error}</span>}
  </>;
}

function inputId(path: string) {
  return `preset-${path.replace(/[^a-z0-9_-]+/gi, '-')}`;
}

export function FieldControl({ field, value, disabled, error, onChange }: {
  field: FieldDef; value: unknown; disabled: boolean; error?: string; onChange: (value: unknown) => void;
}) {
  const id = inputId(field.path);
  const describedBy = error ? `${id}-error` : undefined;
  const onChangeEvent = (next: unknown) => onChange(next);
  if (field.kind === 'boolean') {
    return <div className="preset-field preset-field-check">
      <label className="preset-check" htmlFor={id}>
        <input id={id} type="checkbox" checked={value === true} disabled={disabled} onChange={event => onChangeEvent(event.target.checked)} />
        <span>{field.label}</span>
      </label>
      <FieldMessage id={id} error={error} description={field.description} />
    </div>;
  }
  if (field.kind === 'tags') {
    return <div className={`preset-field${field.wide ? ' preset-wide' : ''}`}>
      <label htmlFor={id}>{field.label}</label>
      <TagEditor id={id} label={field.label} value={asStringList(value)} disabled={disabled} onChange={onChangeEvent} placeholder="输入值后按回车或添加" />
      <FieldMessage id={id} error={error} description={field.description} />
    </div>;
  }
  if (field.kind === 'enum-checkboxes') {
    const selected = new Set(asStringList(value));
    return <fieldset className={`preset-field preset-wide preset-choice-group${error ? ' preset-invalid' : ''}`}>
      <legend>{field.label}</legend>
      <div className="preset-choice-list">{field.items?.map(item => <label className="preset-check" key={item}>
        <input type="checkbox" disabled={disabled} checked={selected.has(item)} onChange={event => {
          const next = new Set(selected);
          if (event.target.checked) next.add(item); else next.delete(item);
          onChangeEvent([...next]);
        }} /><span>{field.itemLabels?.[item] ?? item}</span><code>{item}</code>
      </label>)}</div>
      <FieldMessage id={id} error={error} description={field.description} />
    </fieldset>;
  }
  if (field.kind === 'fixed-values') {
    const defaults = field.defaults ?? [];
    const current = Array.isArray(value) ? value.map(item => String(item ?? '')) : [];
    const values = defaults.map((fallback, index) => current[index] !== undefined ? current[index] : fallback);
    return <fieldset className={`preset-field preset-wide preset-choice-group${error ? ' preset-invalid' : ''}`}>
      <legend>{field.label}</legend>
      <div className="preset-fixed-values">{values.map((item, index) => <label key={index}>{field.itemLabels?.[String(index)] ?? `第 ${index + 1} 项`}
        <input value={item} disabled={disabled} onChange={event => {
          const next = [...values];
          next[index] = event.target.value;
          onChangeEvent(next);
        }} />
      </label>)}</div>
      <FieldMessage id={id} error={error} description={field.description} />
    </fieldset>;
  }
  if (field.kind === 'select') {
    const options = field.options ?? [];
    const known = options.some(option => option.value === value);
    return <label className={`preset-field${field.wide ? ' preset-wide' : ''}${error ? ' preset-invalid' : ''}`} htmlFor={id}>
      <span>{field.label}</span>
      <select id={id} value={value == null ? '' : String(value)} disabled={disabled} aria-invalid={Boolean(error)} aria-describedby={describedBy}
        onChange={event => onChangeEvent(event.target.value)}>
        {!known && value != null && value !== '' && <option value={String(value)}>{String(value)}（当前值）</option>}
        {options.map(option => <option key={option.value} value={option.value}>{option.label}</option>)}
      </select>
      <FieldMessage id={id} error={error} description={field.description} />
    </label>;
  }
  if (field.kind === 'integer') {
    return <label className={`preset-field${field.wide ? ' preset-wide' : ''}${error ? ' preset-invalid' : ''}`} htmlFor={id}>
      <span>{field.label}</span>
      <input id={id} type="number" step={1} min={field.min} max={field.max} value={value == null ? '' : String(value)} disabled={disabled}
        aria-invalid={Boolean(error)} aria-describedby={describedBy}
        onChange={event => onChangeEvent(event.target.value === '' ? '' : Number(event.target.value))} />
      <FieldMessage id={id} error={error} description={field.description} />
    </label>;
  }
  const placeholder = field.placeholder ?? (field.kind === 'duration' ? 'PT10S' : field.kind === 'bytesize' ? '232MiB' : undefined);
  return <label className={`preset-field${field.wide ? ' preset-wide' : ''}${error ? ' preset-invalid' : ''}`} htmlFor={id}>
    <span>{field.label}</span>
    <input id={id} type="text" value={value == null ? '' : String(value)} disabled={disabled} placeholder={placeholder}
      aria-invalid={Boolean(error)} aria-describedby={describedBy}
      onChange={event => onChangeEvent(event.target.value)} />
    {field.kind === 'naming' && <span className="preset-variable-hint">{NAMING_VARIABLES.slice(0, 6).map(name => <code key={name}>{`{${name}}`}</code>)}</span>}
    <FieldMessage id={id} error={error} description={field.description} />
  </label>;
}

function TagEditor({ id, label, value, disabled, onChange, placeholder }: {
  id: string; label: string; value: string[]; disabled: boolean; onChange: (value: string[]) => void; placeholder?: string;
}) {
  const [entry, setEntry] = useState('');
  function add() {
    const next = entry.trim();
    if (!next) return;
    if (!value.includes(next)) onChange([...value, next]);
    setEntry('');
  }
  return <div className="preset-tags">
    <div className="preset-tag-list">{value.length ? value.map((item, index) => <span className="preset-tag" key={`${item}-${index}`}>
      <code>{item}</code>
      {!disabled && <button type="button" aria-label={`删除 ${item}`} onClick={() => onChange(value.filter((_, position) => position !== index))}><X size={12} aria-hidden /></button>}
    </span>) : <small>暂无</small>}</div>
    {!disabled && <div className="preset-tag-add">
      <input id={id} value={entry} placeholder={placeholder} aria-label={`添加${label}`}
        onChange={event => setEntry(event.target.value)}
        onKeyDown={event => { if (event.key === 'Enter') { event.preventDefault(); add(); } }} />
      <Button onClick={add} disabled={!entry.trim()} aria-label={`添加${label}`}><Plus size={15} aria-hidden />添加</Button>
    </div>}
  </div>;
}

function errorFor(errors: Record<string, string>, path: string) {
  return errors[path];
}

function fieldErrorPrefix(errors: Record<string, string>, prefix: string) {
  return Object.entries(errors).filter(([path]) => path === prefix || path.startsWith(`${prefix}.`)).map(([, message]) => message);
}

export function MediaTypesEditor({ types, disabled, errors, onPatch, onAdd, onRemove }: {
  types: Record<string, unknown>[];
  disabled: boolean;
  errors: Record<string, string>;
  onPatch: (index: number, patch: Record<string, unknown>) => void;
  onAdd: () => void;
  onRemove: (index: number) => void;
}) {
  return <div className="preset-media-types">
    <div className="preset-custom-head"><div><h4>分类规则</h4><p>扫描器按优先级从文件名识别编号，并将命中分类交给同名爬虫列表。</p></div>
      {!disabled && <Button onClick={onAdd}><Plus size={15} aria-hidden />添加自定义分类</Button>}</div>
    {!types.length && <p className="notice">至少需要一个兜底影片分类。</p>}
    {types.map((type, index) => {
      const prefix = `scanner.media_types.${index}`;
      const id = String(type.id ?? '');
      const detector = String(type.detector ?? 'regex');
      const name = String(type.name ?? '');
      const identifierKind = String(type.identifier_kind ?? 'dvdid');
      const itemErrors = fieldErrorPrefix(errors, prefix);
      return <article className="preset-media-rule" key={`${id || 'new'}-${index}`}>
        <header className="preset-media-head"><div><strong>{name || id || '未命名分类'}</strong><code>{id || '未填写 ID'}</code></div>
          {!disabled && <Button className="preset-icon-button" aria-label={`删除分类 ${name || id || index + 1}`} onClick={() => onRemove(index)}><Trash2 size={15} aria-hidden /></Button>}
        </header>
        <div className="preset-fields">
          <label className={errorFor(errors, `${prefix}.id`) ? 'preset-field preset-invalid' : 'preset-field'}>
            <span>分类 ID</span>
            <input value={id} disabled={disabled} maxLength={40} placeholder="my_source" aria-invalid={Boolean(errorFor(errors, `${prefix}.id`))}
              onChange={event => onPatch(index, { id: event.target.value.trim().toLowerCase() })} />
            {errorFor(errors, `${prefix}.id`) && <span className="preset-field-error" role="alert">{errorFor(errors, `${prefix}.id`)}</span>}
          </label>
          <label className={errorFor(errors, `${prefix}.name`) ? 'preset-field preset-invalid' : 'preset-field'}>
            <span>分类名称</span>
            <input value={name} disabled={disabled} maxLength={80} placeholder="例如 My Source"
              onChange={event => onPatch(index, { name: event.target.value })} />
            {errorFor(errors, `${prefix}.name`) && <span className="preset-field-error" role="alert">{errorFor(errors, `${prefix}.name`)}</span>}
          </label>
          <label className={errorFor(errors, `${prefix}.priority`) ? 'preset-field preset-invalid' : 'preset-field'}>
            <span>优先级</span>
            <input type="number" step={1} value={type.priority == null ? '' : String(type.priority)} disabled={disabled}
              onChange={event => onPatch(index, { priority: event.target.value === '' ? '' : Number(event.target.value) })} />
            {errorFor(errors, `${prefix}.priority`) && <span className="preset-field-error" role="alert">{errorFor(errors, `${prefix}.priority`)}</span>}
          </label>
          <label className="preset-field"><span>识别方式</span>
            <select value={detector} disabled={disabled} onChange={event => {
              const next = event.target.value;
              onPatch(index, next === 'cid'
                ? { detector: 'cid', fallback: false, identifier_kind: 'cid' }
                : next === 'fallback' ? { detector: 'fallback', fallback: true } : { detector: next, fallback: false });
            }}>
              <option value="regex">正则识别</option><option value="cid">CID 编号</option><option value="fallback">默认兜底</option>
            </select>
          </label>
          <label className="preset-field"><span>编号类型</span>
            <select value={identifierKind} disabled={disabled || detector === 'cid'} onChange={event => onPatch(index, { identifier_kind: event.target.value })}>
              <option value="dvdid">DVDID</option><option value="cid">CID</option>
            </select>
          </label>
        </div>
        {detector === 'regex' && <div className="preset-fields">
          <label className={`preset-field preset-wide${errorFor(errors, `${prefix}.pattern`) ? ' preset-invalid' : ''}`}>
            <span>文件名识别规则</span>
            <input value={String(type.pattern ?? '')} disabled={disabled} placeholder={'(?P<avid>[A-Z]+-\\d+)'}
              onChange={event => onPatch(index, { pattern: event.target.value })} />
            {errorFor(errors, `${prefix}.pattern`) && <span className="preset-field-error" role="alert">{errorFor(errors, `${prefix}.pattern`)}</span>}
          </label>
          <label className={`preset-field${errorFor(errors, `${prefix}.avid_format`) ? ' preset-invalid' : ''}`}>
            <span>番号格式</span>
            <input value={String(type.avid_format ?? '')} disabled={disabled} placeholder="{avid}"
              onChange={event => onPatch(index, { avid_format: event.target.value })} />
            {errorFor(errors, `${prefix}.avid_format`) && <span className="preset-field-error" role="alert">{errorFor(errors, `${prefix}.avid_format`)}</span>}
          </label>
        </div>}
        {!!itemErrors.length && <p className="preset-card-error" role="alert">{itemErrors.join('；')}</p>}
      </article>;
    })}
    {errors['scanner.media_types'] && <p className="preset-field-error" role="alert">{errors['scanner.media_types']}</p>}
  </div>;
}

function ProxyRow({ name, url, disabled, error, onRename, onUrl, onRemove }: {
  name: string; url: string; disabled: boolean; error?: string;
  onRename: (next: string) => void; onUrl: (next: string) => void; onRemove: () => void;
}) {
  const [key, setKey] = useState(name);
  useEffect(() => setKey(name), [name]);
  return <div className="preset-map-row">
    <label className={error ? 'preset-field preset-invalid' : 'preset-field'}><span>站点</span>
      <input value={key} disabled={disabled} list="preset-proxy-sites" placeholder="javdb"
        onChange={event => setKey(event.target.value)} onBlur={() => { if (key.trim() !== name) onRename(key.trim()); }} />
    </label>
    <label className="preset-field"><span>地址</span>
      <input value={url} disabled={disabled} placeholder="https://example.com"
        onChange={event => onUrl(event.target.value)} />
    </label>
    {!disabled && <Button className="preset-icon-button" aria-label={`删除免代理站点 ${name || key}`} onClick={onRemove}><Trash2 size={15} aria-hidden /></Button>}
    {error && <p className="preset-field-error preset-wide" role="alert">{error}</p>}
  </div>;
}

export function ProxyFreeEditor({ value, disabled, errors, onChange }: {
  value: unknown; disabled: boolean; errors: Record<string, string>; onChange: (value: Record<string, string>) => void;
}) {
  const entries = Object.entries(asRecord(value)).map(([site, address]) => [site, String(address ?? '')] as const);
  const [newSite, setNewSite] = useState('');
  function add() {
    const site = newSite.trim();
    if (!site || entries.some(([name]) => name === site)) return;
    onChange({ ...Object.fromEntries(entries), [site]: '' });
    setNewSite('');
  }
  return <div className="preset-custom-block">
    <div className="preset-custom-head"><div><h4>免代理站点</h4><p>网站打不开时可在这里更换地址；留空或删除会回退到全局配置。</p></div></div>
    <datalist id="preset-proxy-sites">{PROXY_SITES.map(site => <option key={site} value={site} />)}</datalist>
    <div className="preset-map-list">{entries.map(([site, address]) => <ProxyRow key={site} name={site} url={address} disabled={disabled}
      error={errors[`network.proxy_free.${site}`]} onRename={next => {
        if (!next || next === site || entries.some(([name]) => name === next)) return;
        const nextValue = Object.fromEntries(entries.map(([name, item]) => [name === site ? next : name, item]));
        onChange(nextValue);
      }} onUrl={next => onChange(Object.fromEntries(entries.map(([name, item]) => [name, name === site ? next : item])))}
      onRemove={() => onChange(Object.fromEntries(entries.filter(([name]) => name !== site)))} />)}
      {!entries.length && <small>暂无免代理站点。</small>}
    </div>
    {!disabled && <div className="preset-tag-add"><input value={newSite} placeholder="输入站点名，例如 javdb" aria-label="新免代理站点名称"
      onChange={event => setNewSite(event.target.value)} onKeyDown={event => { if (event.key === 'Enter') { event.preventDefault(); add(); } }} />
      <Button onClick={add} disabled={!newSite.trim()}><Plus size={15} aria-hidden />添加站点</Button></div>}
    {errors['network.proxy_free'] && <p className="preset-field-error" role="alert">{errors['network.proxy_free']}</p>}
  </div>;
}

export type SourceOption = {
  name: string; label: string; kind: string;
  available: boolean; copy_capable: boolean; reason?: string;
  effective?: string; conflict?: boolean; explicit?: boolean; origin?: string;
  warning?: string; short_sha256?: string;
  versions?: Record<string, { exists?: boolean; available?: boolean; copy_capable?: boolean; short_sha256?: string; reason?: string }>;
};

const KIND_LABELS: Record<string, string> = {
  legacy: '内置接口', built_in: '内置', fix: '修复版', custom: '自定义', missing: '缺失',
};

function sourceInfo(sources: SourceOption[], name: string): SourceOption {
  return sources.find(item => item.name === name) ?? {
    name, label: name, kind: 'missing', available: false, copy_capable: false,
    reason: '未注册或文件缺失',
  };
}

function versionLabel(source: SourceOption): string {
  if (source.conflict) return source.effective === 'custom' ? '同名冲突 · 当前自定义' : '同名冲突 · 当前内置';
  if (source.effective === 'custom') return '当前自定义';
  if (source.effective) return `当前${KIND_LABELS[source.effective] ?? source.effective}`;
  return '';
}

function SourcePicker({ options, selected, disabled, label, placeholder, requireCopy = false, onPick }: {
  options: SourceOption[]; selected: string[]; disabled: boolean; label: string; placeholder: string;
  requireCopy?: boolean; onPick: (name: string) => void;
}) {
  const [query, setQuery] = useState('');
  const [open, setOpen] = useState(false);
  const [active, setActive] = useState(0);
  const listId = useId();
  const normalized = query.trim().toLowerCase();
  const choices = useMemo(() => options.filter(option => {
    if (!normalized) return true;
    return `${option.label} ${option.name} ${option.kind}`.toLowerCase().includes(normalized);
  }).slice(0, 40), [options, normalized]);
  const unavailable = (option: SourceOption) => selected.includes(option.name)
    || !option.available || (requireCopy && !option.copy_capable);
  const enabledIndexes = choices.map((option, index) => unavailable(option) ? -1 : index).filter(index => index >= 0);

  useEffect(() => {
    setActive(current => enabledIndexes.includes(current) ? current : (enabledIndexes[0] ?? 0));
  }, [choices, enabledIndexes.join(','), open]);

  function pick(option?: SourceOption) {
    if (!option || unavailable(option)) return;
    onPick(option.name);
    setQuery('');
    setOpen(true);
  }

  function move(delta: number) {
    if (!enabledIndexes.length) return;
    const position = enabledIndexes.indexOf(active);
    const next = position < 0 ? 0 : (position + delta + enabledIndexes.length) % enabledIndexes.length;
    setActive(enabledIndexes[next]);
  }

  return <div className="preset-source-picker" onBlur={event => {
    if (!event.currentTarget.contains(event.relatedTarget as Node | null)) setOpen(false);
  }}>
    <input role="combobox" aria-label={label} aria-autocomplete="list" aria-expanded={open}
      aria-controls={listId} aria-activedescendant={open && choices[active] ? `${listId}-${active}` : undefined}
      value={query} placeholder={placeholder} disabled={disabled} autoComplete="off"
      onFocus={() => setOpen(true)}
      onChange={event => { setQuery(event.target.value); setOpen(true); }}
      onKeyDown={event => {
        if (event.key === 'ArrowDown') { event.preventDefault(); setOpen(true); move(1); }
        else if (event.key === 'ArrowUp') { event.preventDefault(); setOpen(true); move(-1); }
        else if (event.key === 'Enter' && open) { event.preventDefault(); pick(choices[active]); }
        else if (event.key === 'Escape') { event.preventDefault(); setOpen(false); }
      }} />
    {open && !disabled && <ul className="preset-source-options" id={listId} role="listbox" aria-label={`${label}候选`}>
      {choices.length ? choices.map((option, index) => {
        const blocked = unavailable(option);
        const reason = selected.includes(option.name) ? '已添加'
          : !option.available ? (option.reason || '不可用')
            : requireCopy && !option.copy_capable ? '不支持抓取简介' : '';
        return <li key={option.name} id={`${listId}-${index}`} role="option" aria-selected={index === active}
          aria-disabled={blocked} className={`${index === active ? 'is-active' : ''}${blocked ? ' is-blocked' : ''}`}
          onMouseDown={event => event.preventDefault()} onClick={() => pick(option)}>
          <span><strong>{option.label}</strong><code>{option.name}</code></span>
          <small>{KIND_LABELS[option.kind] ?? option.kind}{versionLabel(option) ? ` · ${versionLabel(option)}` : ''}{reason ? ` · ${reason}` : ''}</small>
        </li>;
      }) : <li className="is-empty" role="presentation">没有匹配的来源</li>}
    </ul>}
  </div>;
}

function CrawlerGroup({ category, label, detail, names, sources, disabled, error, onChange }: {
  category: string; label: string; detail?: string; names: string[]; sources: SourceOption[];
  disabled: boolean; error?: string; onChange: (names: string[]) => void;
}) {
  function add(name: string) {
    if (names.includes(name)) return;
    onChange([...names, name]);
  }
  return <section className="preset-crawler-group">
    <header><div><strong>{label}</strong><code>{category}</code></div>{detail && <small>{detail}</small>}</header>
    <div className="preset-tag-list">{names.length ? names.map((name, index) => {
      const source = sourceInfo(sources, name);
      return <span className={`preset-tag${source.available ? '' : ' preset-tag-missing'}`} key={`${name}-${index}`}
        title={[source.reason, source.warning, source.short_sha256 ? `版本 ${source.short_sha256}` : ''].filter(Boolean).join(' · ') || name}>
        <span>{source.label}</span><code>{name}</code>
        {source.conflict && <em>{source.effective === 'custom' ? '自定义' : '内置'}</em>}
        {!source.available && <em>{KIND_LABELS[source.kind] ?? source.kind}</em>}
        {!disabled && <button type="button" aria-label={`删除 ${label} 的爬虫 ${name}`} onClick={() => onChange(names.filter((_, position) => position !== index))}><X size={12} aria-hidden /></button>}
      </span>;
    }) : <small>未选择任何爬虫</small>}</div>
    {!disabled && <>
      <SourcePicker options={sources} selected={names} disabled={disabled} label={`为 ${label} 添加爬虫`}
        placeholder="搜索友好名称或爬虫标识" onPick={add} />
      <small className="preset-help">来源来自已注册的内置、修复版和自定义爬虫；停用或缺失项会标注且不可选。</small>
    </>}
    {error && <p className="preset-field-error" role="alert">{error}</p>}
  </section>;
}

export function CrawlerSelectionEditor({ categories, selection, sources, disabled, errors, onChange }: {
  categories: { id: string; name: string; detail: string }[];
  selection: Record<string, string[]>;
  sources: SourceOption[];
  disabled: boolean;
  errors: Record<string, string>;
  onChange: (selection: Record<string, string[]>) => void;
}) {
  const known = new Set(categories.map(category => category.id));
  const orphan = Object.keys(selection).filter(key => !known.has(key));
  return <div className="preset-custom-block">
    <div className="preset-custom-head"><div><h4>爬虫选择</h4><p>同一项资料有多个来源时，优先使用排在前面的来源；搜索后按上下键选择、回车添加。</p></div></div>
    {categories.map(category => <CrawlerGroup key={category.id} category={category.id} label={category.name || category.id} detail={category.detail}
      names={selection[category.id] ?? []} sources={sources} disabled={disabled}
      error={errors[`crawler.selection.${category.id}`]}
      onChange={names => onChange({ ...selection, [category.id]: names })} />)}
    {orphan.map(category => <CrawlerGroup key={category} category={category} label={`未匹配分类：${category}`} detail="保存时会被忽略；请先在影片分类中创建该 ID。"
      names={selection[category] ?? []} sources={sources} disabled={disabled}
      error={errors[`crawler.selection.${category}`]}
      onChange={names => onChange({ ...selection, [category]: names })} />)}
    {!categories.length && <p className="notice">请先在“影片分类”中创建分类，再选择爬虫。</p>}
    {errors['crawler.selection'] && <p className="preset-field-error" role="alert">{errors['crawler.selection']}</p>}
  </div>;
}

export function CopyCrawlersEditor({ value, sources, defaults, details, allUnavailable, disabled, error, onChange }: {
  value: unknown; sources: SourceOption[]; defaults: string[]; disabled: boolean;
  details?: SourceOption[]; allUnavailable?: boolean;
  error?: string; onChange: (value: string[]) => void;
}) {
  const resolved = details?.length ? details : sources;
  const names = asStringList(value);
  const move = (index: number, delta: number) => {
    const target = index + delta;
    if (target < 0 || target >= names.length) return;
    const next = [...names];
    [next[index], next[target]] = [next[target], next[index]];
    onChange(next);
  };
  return <div className="preset-custom-block preset-copy-crawlers">
    <div className="preset-custom-head"><div><h4>文案爬虫</h4>
      <p>按从上到下的顺序尝试；首个“同片且简介非空”的来源生效。不可达、未命中、空简介或错片会跳过并继续下一项。</p></div>
      {!disabled && <Button className="preset-icon-button" aria-label="恢复默认文案爬虫" title="恢复 DMM/FANZA → Jav321"
        onClick={() => onChange([...defaults])}>默认</Button>}
    </div>
    {allUnavailable && <p className="notice" role="alert">当前保存的文案来源全部不可用：开启抓取后不会请求任何可用来源，请先修复或切换版本。</p>}
    {names.length ? <ol className="preset-copy-chain">{names.map((name, index) => {
      const source = sourceInfo(resolved, name);
      return <li className={`preset-copy-row${source.available && source.copy_capable ? '' : ' preset-invalid'}`} key={`${name}-${index}`}>
        <header>
          <div><strong>#{index + 1} {source.label}</strong><code>{name}</code>
            <small>{KIND_LABELS[source.effective || source.kind] ?? KIND_LABELS[source.kind] ?? source.kind}
              {source.short_sha256 ? ` · ${source.short_sha256}` : ''}
              {source.conflict ? ` · ${source.effective === 'custom' ? '自定义生效' : '内置生效'}` : ''}
              {index === 0 ? ' · 首选' : index === names.length - 1 ? ' · 最后备选' : ''}</small>
            {source.warning && <small className="preset-help">{source.warning}</small>}</div>
          <div className="preset-engine-actions">
            <Button className="preset-icon-button" aria-label={`上移第 ${index + 1} 个文案爬虫`} disabled={disabled || index === 0} onClick={() => move(index, -1)}><ArrowUp size={14} aria-hidden /></Button>
            <Button className="preset-icon-button" aria-label={`下移第 ${index + 1} 个文案爬虫`} disabled={disabled || index === names.length - 1} onClick={() => move(index, 1)}><ArrowDown size={14} aria-hidden /></Button>
            <Button className="preset-icon-button" aria-label={`删除第 ${index + 1} 个文案爬虫`} disabled={disabled} onClick={() => onChange(names.filter((_, position) => position !== index))}><Trash2 size={14} aria-hidden /></Button>
          </div>
        </header>
        {(!source.available || !source.copy_capable) && <p className="preset-card-error">{source.reason || (source.copy_capable ? '当前不可用' : '该爬虫未声明简介字段，运行时会跳过')}</p>}
        {source.versions && source.conflict && <p className="preset-help">可在「资料来源」页比较并切换内置 / 自定义版本；保存预设不会改写用户脚本。</p>}
      </li>;
    })}</ol> : <p className="notice" role="status">文案爬虫列表为空：即使开启“抓取日文简介”，也不会请求任何来源。保存后旧预设将不再沿用 DMM/FANZA → Jav321 默认。</p>}
    {!disabled && <SourcePicker options={sources} selected={names} disabled={disabled} label="添加文案爬虫"
      placeholder="搜索支持简介的已注册来源" requireCopy onPick={name => onChange(names.includes(name) ? names : [...names, name])} />}
    {error && <p className="preset-field-error" role="alert">{error}</p>}
  </div>;
}

const ENGINE_OPTIONS = [
  { value: '', label: '不翻译（禁用引擎）' },
  { value: 'google', label: 'Google 翻译' },
  { value: 'mymemory', label: 'MyMemory（日译中）' },
  { value: 'bing', label: '必应翻译' },
  { value: 'baidu', label: '百度翻译' },
  { value: 'claude', label: 'Claude' },
  { value: 'openai', label: 'OpenAI 兼容接口' },
];

const ENGINE_FIELDS: Record<string, { key: string; label: string; type?: string; placeholder?: string }[]> = {
  google: [], mymemory: [],
  bing: [{ key: 'api_key', label: 'API 密钥', type: 'password' }],
  baidu: [{ key: 'app_id', label: '应用 ID' }, { key: 'api_key', label: 'API 密钥', type: 'password' }],
  claude: [{ key: 'api_key', label: 'API 密钥', type: 'password' }],
  openai: [
    { key: 'url', label: '接口地址', placeholder: 'https://api.openai.com/v1/chat/completions' },
    { key: 'api_key', label: 'API 密钥', type: 'password' },
    { key: 'model', label: '模型名称', placeholder: 'gpt-4o-mini' },
  ],
};

const ENGINE_ADD_OPTIONS = ENGINE_OPTIONS.filter(option => option.value);
const ENGINE_LABELS = Object.fromEntries(ENGINE_OPTIONS.map(option => [option.value, option.label]));

export function TranslatorEnginesEditor({ engines, aiEnabled, disabled, errors, onChange }: {
  engines: unknown; aiEnabled: boolean; disabled: boolean; errors: Record<string, string>; onChange: (value: Record<string, unknown>[]) => void;
}) {
  const list = Array.isArray(engines) ? engines.map(asRecord) : [];
  const locked = disabled || aiEnabled;
  const [addName, setAddName] = useState('google');

  function patch(index: number, next: Record<string, unknown>) {
    onChange(list.map((engine, position) => position === index ? next : engine));
  }
  function move(index: number, delta: number) {
    const target = index + delta;
    if (target < 0 || target >= list.length) return;
    const next = [...list];
    [next[index], next[target]] = [next[target], next[index]];
    onChange(next);
  }
  function remove(index: number) {
    onChange(list.filter((_, position) => position !== index));
  }
  function add() {
    onChange([...list, { name: addName }]);
  }

  return <div className="preset-custom-block">
    <div className="preset-custom-head"><div><h4>翻译引擎梯队</h4>
      <p>按从上到下的顺序尝试；超时、报错、空或无效译文时才降级到下一项。</p></div></div>
    {list.length ? <div className="preset-engine-chain">{list.map((engine, index) => {
      const name = String(engine.name ?? '');
      const prefix = `translator.translation_engines.${index}`;
      const fields = ENGINE_FIELDS[name] ?? [];
      return <article className={`preset-engine-row${errors[prefix] || errors[`${prefix}.name`] ? ' preset-invalid' : ''}`} key={`${name || 'empty'}-${index}`}>
        <header className="preset-engine-head">
          <div><strong>#{index + 1} {index === 0 ? '首选' : index === list.length - 1 ? '最后备选' : '备选'}</strong>
            <small>{ENGINE_LABELS[name] ?? name ?? '未选择引擎'}</small></div>
          <div className="preset-engine-actions">
            <Button className="preset-icon-button" aria-label={`上移第 ${index + 1} 个翻译引擎`} disabled={locked || index === 0} onClick={() => move(index, -1)}><ArrowUp size={14} aria-hidden /></Button>
            <Button className="preset-icon-button" aria-label={`下移第 ${index + 1} 个翻译引擎`} disabled={locked || index === list.length - 1} onClick={() => move(index, 1)}><ArrowDown size={14} aria-hidden /></Button>
            <Button className="preset-icon-button" aria-label={`删除第 ${index + 1} 个翻译引擎`} disabled={locked} onClick={() => remove(index)}><Trash2 size={14} aria-hidden /></Button>
          </div>
        </header>
        <div className="preset-fields">
          <label className={`preset-field${errors[`${prefix}.name`] ? ' preset-invalid' : ''}`}>
            <span>翻译引擎</span>
            <select value={name} disabled={locked} onChange={event => {
              const next = event.target.value;
              if (next !== name) patch(index, { name: next });
            }}>
              {ENGINE_ADD_OPTIONS.map(option => <option key={option.value} value={option.value}>{option.label}</option>)}
              {name && !ENGINE_ADD_OPTIONS.some(option => option.value === name) && <option value={name}>{name}（当前值）</option>}
            </select>
            {errors[`${prefix}.name`] && <span className="preset-field-error" role="alert">{errors[`${prefix}.name`]}</span>}
          </label>
          {fields.map(field => <label className={`preset-field${errors[`${prefix}.${field.key}`] ? ' preset-invalid' : ''}`} key={field.key}>
            <span>{field.label}</span>
            <input type={field.type ?? 'text'} value={String(engine[field.key] ?? '')} disabled={locked} placeholder={field.placeholder}
              autoComplete="off" onChange={event => patch(index, { ...engine, [field.key]: event.target.value })} />
            {errors[`${prefix}.${field.key}`] && <span className="preset-field-error" role="alert">{errors[`${prefix}.${field.key}`]}</span>}
          </label>)}
        </div>
      </article>;
    })}</div> : <p className="notice">未配置翻译引擎；未启用 AI 翻译时不会翻译。</p>}
    {!locked && <div className="preset-engine-add">
      <select aria-label="要添加的翻译引擎" value={addName} onChange={event => setAddName(event.target.value)}>
        {ENGINE_ADD_OPTIONS.map(option => <option key={option.value} value={option.value}>{option.label}</option>)}
      </select>
      <Button onClick={add}><Plus size={14} aria-hidden />添加引擎</Button>
    </div>}
    {aiEnabled && <p className="preset-help">AI 翻译已启用，下方引擎梯队暂不生效。</p>}
    {errors['translator.translation_engines'] && <p className="preset-field-error" role="alert">{errors['translator.translation_engines']}</p>}
  </div>;
}

export function CropEngineEditor({ engine, disabled, error, onChange }: {
  engine: unknown; disabled: boolean; error?: string; onChange: (value: Record<string, unknown> | null) => void;
}) {
  const current = asRecord(engine);
  const name = String(current.name ?? '');
  return <div className="preset-custom-block">
    <div className="preset-custom-head"><div><h4>封面裁剪引擎</h4><p>留空禁用图像识别裁剪；目前支持 Slimeface。</p></div></div>
    <label className={`preset-field${error ? ' preset-invalid' : ''}`}>
      <span>裁剪引擎</span>
      <select value={name} disabled={disabled} onChange={event => onChange(event.target.value ? { ...current, name: event.target.value } : null)}>
        <option value="">禁用裁剪</option><option value="slimeface">Slimeface</option>
        {name && name !== 'slimeface' && <option value={name}>{name}（当前值）</option>}
      </select>
      {error && <span className="preset-field-error" role="alert">{error}</span>}
    </label>
  </div>;
}

export function UnknownFieldsPanel({ paths, compact = false }: { paths: string[]; compact?: boolean }) {
  if (!paths.length) return null;
  return <details className="preset-unknown" open={false}>
    <summary><AlertTriangle size={15} aria-hidden />检测到 {paths.length} 个未知配置项，保存时会原样保留</summary>
    <p>当前编辑器不识别以下键，值不会显示。可切换 config.yml 模式查看或编辑原始 YAML。</p>
    <ul>{paths.map(path => <li key={path}><code>{path}</code></li>)}</ul>
    {compact && <p>使用可视化表单保存会重新生成 YAML，原有注释无法保留。</p>}
  </details>;
}
