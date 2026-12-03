import { useState } from 'react';
import { useQueryClient } from '@tanstack/react-query';
import { post, request } from '../../api';
import { useApi } from '../../query';
import { Button, State } from '../../ui';
import { Confirm, formAction, put, QueryContent, segment, text, useCommand } from '../settings/controls';

const downloadersPath = '/api/downloaders';
const mappingsPath = '/api/path-mappings';
const policyPath = '/api/downloads/settings';
type Downloader = { id: string; name: string; url: string; username: string; password_set: boolean };
type Mapping = { id: string; source_path: string; target_path: string };
type Mappings = { mappings: Mapping[] };
type Rule = { id: string; tags: string; category: string; enabled: boolean; preset_id: string };
type Policy = {
  takeover_enabled: boolean; takeover_tags: string; takeover_category: string; auto_remove: boolean;
  download_limit_kib: number; upload_limit_kib: number; ratio_limit: number; seeding_time_limit: number; inactive_seeding_time_limit: number;
  auto_scrape_rules: Rule[]; limit_applied_count?: number; limit_apply_errors?: string[];
};
type Preset = { id: string; name: string };

function DownloaderForm({ current, close, refresh }: { current?: Downloader; close: () => void; refresh: () => Promise<void> }) {
  const command = useCommand();
  const path = current ? `${downloadersPath}/${segment(current.id)}` : downloadersPath;
  const [removing, setRemoving] = useState(false);
  const payload = (data: FormData) => ({ name: text(data, 'name').trim(), url: text(data, 'url').trim(), username: text(data, 'username').trim(), password: text(data, 'password') });
  return <>
    <form className="migration-stack" onSubmit={event => formAction(event, data => void command.run(async () => {
      await (current ? put(path, payload(data)) : post(path, payload(data))); await refresh(); close();
    }))}>
      <h3>{current ? '编辑下载器' : '添加 qBittorrent 下载器'}</h3>
      <fieldset className="migration-stack" disabled={command.busy}><div className="migration-grid">
        <label>名称<input name="name" required maxLength={80} defaultValue={current?.name} /></label>
        <label>服务地址<input name="url" type="url" required placeholder="http://qbittorrent:8080" defaultValue={current?.url} /></label>
        <label>用户名<input name="username" required defaultValue={current?.username} autoComplete="off" /></label>
        <label>密码<input name="password" type="password" autoComplete="new-password" placeholder={current?.password_set ? '留空保留已保存密码' : undefined} /></label>
      </div><div className="actions"><Button type="submit" className="primary">保存下载器</Button><Button onClick={event => {
        const form = event.currentTarget.form;
        if (!form?.reportValidity()) return;
        const body = payload(new FormData(form));
        void command.run(async () => {
          const result = await post<{ version: string }>(`${path}/test`, body);
          return `连接成功，qBittorrent ${result.version}`;
        });
      }}>测试连接</Button>
        {current && <Button onClick={() => setRemoving(true)}>删除下载器</Button>}<Button onClick={close}>取消编辑</Button></div>
      </fieldset>{command.feedback}
    </form>
    {removing && current && <Confirm title="删除下载器" detail={`删除“${current.name}”的连接配置。`} label="确认删除下载器" onClose={() => setRemoving(false)} action={async () => {
      await request(path, { method: 'DELETE' }); await refresh(); close();
    }} />}
  </>;
}

function DownloadersPanel() {
  const query = useApi<Downloader[]>(downloadersPath);
  const client = useQueryClient();
  const [editing, edit] = useState<Downloader | null>();
  return <section className="panel"><div className="section-heading"><h2>下载器</h2><Button disabled={editing !== undefined || !query.data || query.isError} onClick={() => edit(null)}>添加下载器</Button></div>
    <p>连接 qBittorrent 后，下载管理可读取任务进度。</p>
    <QueryContent query={query} title="下载器">{items => items.length ? items.map(item => <article className="migration-item" key={item.id}>
      <div><strong>{item.name}</strong><p>{item.url} · {item.username} · {item.password_set ? '密码已配置' : '未配置密码'}</p></div>
      <Button onClick={() => edit(item)}>编辑 {item.name}</Button>
    </article>) : <State title="还没有下载器" />}</QueryContent>
    {editing !== undefined && <DownloaderForm key={editing?.id ?? 'new'} current={editing ?? undefined} close={() => edit(undefined)} refresh={async () => {
      await client.invalidateQueries({ queryKey: [downloadersPath] });
      await client.invalidateQueries({ queryKey: ['/api/downloads'] });
    }} />}
  </section>;
}

function MappingEditor({ initial }: { initial: Mappings }) {
  const [rows, setRows] = useState(initial.mappings);
  const client = useQueryClient();
  const command = useCommand();
  function change(id: string, key: 'source_path' | 'target_path', value: string) {
    setRows(previous => previous.map(row => row.id === id ? { ...row, [key]: value } : row));
  }
  return <form className="migration-stack" onSubmit={event => {
    event.preventDefault();
    void command.run(async () => {
      const mappings = rows.map(({ source_path, target_path }) => ({ source_path: source_path.trim(), target_path: target_path.trim() }));
      if (mappings.some(row => !row.source_path || !row.target_path)) throw new Error('请完整填写每条路径映射');
      const next = await put<Mappings>(mappingsPath, { mappings });
      client.setQueryData([mappingsPath], next);
      setRows(next.mappings);
      return '路径映射已保存';
    });
  }}>
    <fieldset className="migration-stack" disabled={command.busy}>
      {!rows.length && <p>尚未添加映射。两边路径相同时不需要设置。</p>}
      {rows.map((row, index) => <fieldset key={row.id} className="migration-stack"><legend>路径映射 {index + 1}</legend><div className="migration-grid">
        <label>下载器保存路径<input value={row.source_path} onChange={event => change(row.id, 'source_path', event.target.value)} placeholder="/downloads" required maxLength={1024} /></label>
        <label>JavSP WEB 路径<input value={row.target_path} onChange={event => change(row.id, 'target_path', event.target.value)} placeholder="/video" required maxLength={1024} /></label></div>
        <div className="actions"><Button onClick={() => setRows(previous => previous.filter(item => item.id !== row.id))}>移除映射 {index + 1}</Button></div>
      </fieldset>)}
      <div className="actions"><Button disabled={rows.length >= 100} onClick={() => setRows(previous => [...previous, { id: crypto.getRandomValues(new Uint32Array(3)).join('-'), source_path: '', target_path: '' }])}>添加映射</Button>
        <Button type="submit" className="primary">保存路径映射</Button></div>
    </fieldset>{command.feedback}
  </form>;
}

const limits = [
  ['download_limit_kib', '下载限速 (KiB/s)'], ['upload_limit_kib', '上传限速 (KiB/s)'],
  ['ratio_limit', '分享率上限'], ['seeding_time_limit', '做种分钟'], ['inactive_seeding_time_limit', '非活跃分钟'],
] as const;

function PolicyEditor({ initial, presets }: { initial: Policy; presets: Preset[] }) {
  const [rules, setRules] = useState(initial.auto_scrape_rules);
  const [pending, setPending] = useState<Policy>();
  const [result, setResult] = useState<Policy>();
  const client = useQueryClient();
  const command = useCommand();
  function change(rule: Rule, data: Partial<Rule>) {
    setRules(previous => previous.map(item => item.id === rule.id ? { ...item, ...data } : item));
  }
  async function save(policy: Policy) {
    const next = await put<Policy>(policyPath, policy);
    client.setQueryData([policyPath], next);
    setRules(next.auto_scrape_rules);
    setResult(next);
    void client.invalidateQueries({ queryKey: ['/api/downloads'] });
  }
  return <>
    <form className="migration-stack" onSubmit={event => formAction(event, data => {
      const next = { ...Object.fromEntries(limits.map(([key]) => [key, Number(text(data, key))])),
        takeover_enabled: data.has('takeover_enabled'), takeover_tags: text(data, 'takeover_tags').trim(), takeover_category: text(data, 'takeover_category').trim(),
        auto_remove: data.has('auto_remove'), auto_scrape_rules: rules.map(rule => ({ ...rule, tags: rule.tags.trim(), category: rule.category.trim() })),
      } as Policy;
      if (next.takeover_enabled || next.auto_remove || rules.some(rule => rule.enabled)) setPending(next);
      else void command.run(() => save(next));
    })}>
      <fieldset className="migration-stack" disabled={command.busy}>
        <label className="check"><input type="checkbox" name="takeover_enabled" defaultChecked={initial.takeover_enabled} />启用下载任务接管</label>
        <div className="migration-grid"><label>接管标签<input name="takeover_tags" maxLength={512} defaultValue={initial.takeover_tags} placeholder="逗号分隔，留空匹配全部" /></label>
          <label>接管分类<input name="takeover_category" maxLength={256} defaultValue={initial.takeover_category} placeholder="留空匹配全部" /></label>
          {limits.map(([key, label]) => <label key={key}>{label}<input name={key} type="number" required min={-1} max={key === 'ratio_limit' ? 100000 : 10000000} step={key === 'ratio_limit' ? 'any' : 1} defaultValue={initial[key]} /><small>−1 表示不限</small></label>)}
        </div>
        <label className="check"><input type="checkbox" name="auto_remove" defaultChecked={initial.auto_remove} />达到限制后自动删种（保留文件）</label>
        <div className="section-heading"><h3>下载完成后自动刮削</h3><Button disabled={rules.length >= 100 || !presets.length} onClick={() => void command.run(async () => {
          const check = await post<{ ok: boolean; message: string; issues: string[] }>('/api/downloads/auto-scrape/path-check', { tags: '', category: '' });
          if (!check.ok) throw new Error(`路径映射检查失败：${check.issues.join('；')}`);
          setRules(previous => [...previous, { id: crypto.getRandomValues(new Uint32Array(3)).join('-'), tags: '', category: '', preset_id: presets[0].id, enabled: true }]);
          return [check.message, ...check.issues].join(' ');
        })}>添加规则</Button></div>
        <p>按列表顺序匹配，执行首条启用规则指定的预设。</p>
        {!rules.length && <p>尚未添加自动刮削规则。</p>}
        {rules.map((rule, index) => <fieldset key={rule.id} className="migration-stack"><legend>规则 {index + 1}</legend>
          <label className="check"><input type="checkbox" checked={rule.enabled} onChange={event => change(rule, { enabled: event.target.checked })} />启用此规则</label>
          <div className="migration-grid">
            <label>命中标签<input maxLength={512} value={rule.tags} onChange={event => change(rule, { tags: event.target.value })} /></label>
            <label>命中分类<input maxLength={256} value={rule.category} onChange={event => change(rule, { category: event.target.value })} /></label>
            <label>刮削预设<select required value={rule.preset_id} onChange={event => change(rule, { preset_id: event.target.value })}>
              {!presets.some(item => item.id === rule.preset_id) && <option value={rule.preset_id}>{rule.preset_id}（已失效）</option>}
              {presets.map(item => <option key={item.id} value={item.id}>{item.name}</option>)}
            </select></label>
          </div><div className="actions"><Button onClick={() => setRules(previous => previous.filter(item => item.id !== rule.id))}>移除规则 {index + 1}</Button></div>
        </fieldset>)}
        <div className="actions"><Button type="submit" className="primary">保存全局策略</Button></div>
      </fieldset>{command.feedback}
      {result && <p role="status">策略已保存，已应用至 {result.limit_applied_count ?? 0} 个任务。</p>}
      {!!result?.limit_apply_errors?.length && <p role="alert" className="error-text">部分限速未应用：{result.limit_apply_errors.join('；')}</p>}
    </form>
    {pending && <Confirm title="保存下载策略" detail="保存会向接管范围内的下载任务应用限速。若启用了自动删种或自动刮削，后台会按规则执行。" label="确认保存策略" onClose={() => setPending(undefined)} action={() => save(pending)} />}
  </>;
}

function PolicyPanel() {
  const policy = useApi<Policy>(policyPath);
  const presets = useApi<Preset[]>('/api/presets');
  return <section className="panel migration-section" id="download-policy"><h2>接管与做种策略</h2>
    <QueryContent query={policy} title="下载策略">{data => <QueryContent query={presets} title="刮削预设">{items => <PolicyEditor initial={data} presets={items} />}</QueryContent>}</QueryContent>
  </section>;
}

export function DownloadSettings() {
  const mappings = useApi<Mappings>(mappingsPath);
  return <><DownloadersPanel /><section className="panel"><h2>路径映射</h2><p>下载器和 JavSP WEB 看到的文件路径不同时，设置对应关系。</p>
    <QueryContent query={mappings} title="路径映射">{data => <MappingEditor initial={data} />}</QueryContent>
  </section><PolicyPanel /></>;
}
