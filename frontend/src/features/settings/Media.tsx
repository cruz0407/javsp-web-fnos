import { useState } from 'react';
import { useQueryClient } from '@tanstack/react-query';
import { post, request } from '../../api';
import { useApi } from '../../query';
import { Button, State } from '../../ui';
import { Confirm, dateTime, formAction, put, QueryContent, segment, text, useCommand } from './controls';

const path = '/api/media-servers';
type Server = {
  id: string; name: string; type: 'emby' | 'jellyfin'; url: string; external_url: string;
  api_key_set: boolean; auto_scan: boolean; auto_scan_delay: number; libraries: string[];
};
type Library = { id: string; name: string };

function ServerForm({ current, close, reload }: { current?: Server; close: () => void; reload: () => Promise<void> }) {
  const command = useCommand();
  const [choices, setChoices] = useState<Library[]>([]);
  const [selected, select] = useState(current?.libraries ?? []);
  const [remove, setRemove] = useState(false);
  const [type, setType] = useState(current?.type ?? 'emby');
  const [name, setName] = useState(current?.name ?? 'Emby');
  const destination = current ? `${path}/${segment(current.id)}` : path;
  function payload(data: FormData) {
    return { server_id: current?.id ?? null, name: name.trim(), type, url: text(data, 'url').trim(), external_url: text(data, 'external_url').trim(),
      api_key: text(data, 'api_key'), auto_scan: data.has('auto_scan'), auto_scan_delay: Number(text(data, 'auto_scan_delay')), libraries: selected };
  }
  return <>
    <form className="migration-stack" onSubmit={event => formAction(event, data => void command.run(async () => {
      await (current ? put(destination, payload(data)) : post(destination, payload(data)));
      await reload(); close();
    }))}>
      <h3>{current ? '编辑媒体服务器' : '添加媒体服务器连接'}</h3>
      <fieldset className="migration-stack" disabled={command.busy}><div className="migration-grid">
        <label>名称<input value={name} onChange={event => setName(event.target.value)} maxLength={80} required /></label>
        <label>类型<select value={type} onChange={event => {
          const next = event.target.value as Server['type'];
          if (!current && (name === 'Emby' || name === 'Jellyfin')) setName(next === 'emby' ? 'Emby' : 'Jellyfin');
          setType(next); setChoices([]); select([]);
        }}><option value="emby">Emby</option><option value="jellyfin">Jellyfin</option></select></label>
        <label>服务地址<input name="url" type="url" defaultValue={current?.url} maxLength={512} required onChange={() => { setChoices([]); select([]); }} /></label>
        <label>外部播放地址<input name="external_url" type="url" defaultValue={current?.external_url} maxLength={512} /></label>
        <label>API 密钥<input name="api_key" type="password" autoComplete="new-password" maxLength={512} placeholder={current?.api_key_set ? '留空保留已保存密钥' : undefined} /></label>
        <label>自动扫描延迟（秒）<input name="auto_scan_delay" type="number" min={0} max={86400} step={1} defaultValue={current?.auto_scan_delay ?? 0} required /></label>
      </div><label className="check"><input name="auto_scan" type="checkbox" defaultChecked={current?.auto_scan} />整理完成后自动扫描媒体库</label>
        <div className="actions"><Button onClick={event => {
          const form = event.currentTarget.form;
          if (!form?.reportValidity()) return;
          const body = payload(new FormData(form));
          void command.run(async () => {
            const result = await post<{ libraries: Library[] }>(`${path}/libraries`, body);
            setChoices(result.libraries);
            select(previous => previous.filter(id => result.libraries.some(library => library.id === id)));
            return `读取到 ${result.libraries.length} 个媒体库。`;
          });
        }}>验证并读取媒体库</Button></div>
        <fieldset className="migration-stack"><legend>管理的媒体库</legend>{choices.length ? choices.map(library => <label key={library.id} className="check">
          <input type="checkbox" checked={selected.includes(library.id)} onChange={event => {
            const checked = event.target.checked;
            select(previous => checked ? [...previous, library.id] : previous.filter(id => id !== library.id));
          }} />{library.name}</label>) : <p>{selected.length ? `已选 ${selected.length} 个媒体库，读取连接后可更改。` : '验证连接后选择媒体库。'}</p>}</fieldset>
        <div className="actions"><Button type="submit" className="primary">保存媒体服务器</Button>{current && <Button onClick={() => setRemove(true)}>删除媒体服务器</Button>}<Button onClick={close}>取消编辑</Button></div>
      </fieldset>{command.feedback}
    </form>
    {remove && current && <Confirm title="删除媒体服务器" detail={`移除“${current.name}”的连接和自动扫描设置。`} label="确认删除媒体服务器" onClose={() => setRemove(false)} action={async () => {
      await request(destination, { method: 'DELETE' }); await reload(); close();
    }} />}
  </>;
}

export function MediaServers() {
  const servers = useApi<Server[]>(path);
  const [editor, edit] = useState<Server | null>();
  const command = useCommand();
  return <section className="panel"><div className="section-heading"><h2>媒体服务器</h2><Button disabled={!servers.data || servers.isError || editor !== undefined} onClick={() => edit(null)}>添加媒体服务器</Button></div>
    <p>连接 Emby 或 Jellyfin，管理媒体库并设置整理后扫描。</p>
    <QueryContent query={servers} title="媒体服务器">{items => items.length ? items.map(server => <article className="migration-item" key={server.id}>
      <div><strong>{server.name}</strong><p>{server.type === 'emby' ? 'Emby' : 'Jellyfin'} · {server.url}</p><p>{server.api_key_set ? '密钥已配置' : '密钥未配置'} · {server.libraries.length} 个媒体库{server.auto_scan && ' · 自动扫描已开启'}</p></div>
      <div className="actions"><Button onClick={() => edit(server)}>编辑 {server.name}</Button><Button disabled={command.busy} onClick={() => void command.run(async () => {
        const result = await post<{ message?: string }>(`${path}/${segment(server.id)}/sync`);
        return result.message || '媒体库扫描已启动';
      })}>同步媒体库</Button></div>
    </article>) : <State title="还没有媒体服务器" />}</QueryContent>
    {command.feedback}
    {editor !== undefined && <ServerForm key={editor?.id ?? 'new'} current={editor ?? undefined} close={() => edit(undefined)} reload={async () => { await servers.refetch(); }} />}
  </section>;
}

type SyncStatus = { domains?: number; cookies?: number; last_sync_at?: string; next_sync_at?: string; last_error?: string };
type CookieSettings = { enabled: boolean; server_url: string; uuid: string; crypto_type: string; has_password: boolean; sync_interval_minutes: number; sync: SyncStatus };
type CookiePayload = Omit<CookieSettings, 'has_password' | 'sync'> & { password: string; clear_password: boolean };
const cookiePath = '/api/cookiecloud';

function CookieForm({ settings }: { settings: CookieSettings }) {
  const client = useQueryClient();
  const command = useCommand();
  const [clear, setClear] = useState<CookiePayload>();
  const [reset, setReset] = useState(0);
  function payload(data: FormData): CookiePayload {
    return { enabled: data.has('enabled'), server_url: text(data, 'server_url').trim(), uuid: text(data, 'uuid').trim(),
      crypto_type: text(data, 'crypto_type'), password: text(data, 'password'), clear_password: data.has('clear_password'),
      sync_interval_minutes: Number(text(data, 'sync_interval_minutes')) };
  }
  async function save(data: CookiePayload) {
    const next = await put<CookieSettings>(cookiePath, data);
    client.setQueryData([cookiePath], next);
    setReset(previous => previous + 1);
    return 'CookieCloud 配置已保存';
  }
  return <>
    <form className="migration-stack" key={reset} onSubmit={event => formAction(event, data => {
      const body = payload(data);
      if (body.clear_password) setClear(body); else void command.run(() => save(body));
    })}>
      <fieldset className="migration-stack" disabled={command.busy}>
        <label className="check"><input type="checkbox" name="enabled" defaultChecked={settings.enabled} />启用 CookieCloud 同步</label>
        <div className="migration-grid">
          <label>服务地址<input name="server_url" type="url" defaultValue={settings.server_url} maxLength={2048} /></label>
          <label>UUID<input name="uuid" defaultValue={settings.uuid} maxLength={512} autoComplete="off" /></label>
          <label>加密类型<select name="crypto_type" defaultValue={settings.crypto_type}><option value="auto">自动识别</option><option value="legacy">CryptoJS（动态 IV）</option><option value="aes-128-cbc-fixed">AES-128-CBC（固定 IV）</option></select></label>
          <label>密码<input name="password" type="password" autoComplete="new-password" maxLength={2048} placeholder={settings.has_password ? '留空保留已保存密码' : undefined} /></label>
          <label>同步间隔（分钟）<input name="sync_interval_minutes" type="number" min={1} max={1440} required defaultValue={settings.sync_interval_minutes} /></label>
        </div><label className="check"><input type="checkbox" name="clear_password" />清除已保存密码</label>
        <div className="actions"><Button type="submit" className="primary">保存 CookieCloud 配置</Button><Button onClick={event => {
          const form = event.currentTarget.form;
          if (!form?.reportValidity()) return;
          const body = payload(new FormData(form));
          void command.run(async () => {
            const result = await post<{ domains: number; cookies: number }>(`${cookiePath}/test`, body);
            return `连接成功：${result.domains} 个站点，${result.cookies} 条 Cookie。`;
          });
        }}>测试连接</Button><Button disabled={!settings.enabled} onClick={() => void command.run(async () => {
          const result = await post<{ sync: SyncStatus }>(`${cookiePath}/sync`);
          client.setQueryData([cookiePath], { ...settings, sync: result.sync });
          return '同步完成';
        })}>立即同步</Button></div>
      </fieldset>
    </form>
    <p role="status">最近同步：{settings.sync?.last_sync_at ? `${dateTime(settings.sync.last_sync_at)}（${settings.sync.domains ?? 0} 个站点、${settings.sync.cookies ?? 0} 条 Cookie）` : '尚未同步'} · 下次：{!settings.enabled ? '已停用' : settings.sync?.next_sync_at ? dateTime(settings.sync.next_sync_at) : '等待同步'}</p>
    {settings.sync?.last_error && <p role="alert" className="error-text">{settings.sync.last_error}</p>}{command.feedback}
    {clear && <Confirm title="清除 CookieCloud 密码" detail="保存后会移除密钥，需要再次填写密码才能启用同步。" label="确认清除密码" onClose={() => setClear(undefined)} action={async () => { await save(clear); }} />}
  </>;
}

export function CookieCloud() {
  const cookie = useApi<CookieSettings>(cookiePath, data => data?.enabled ? 10_000 : false);
  return <section className="panel"><h2>CookieCloud</h2><p>从 CookieCloud 拉取站点登录信息供爬虫使用。浏览器上传间隔由扩展设置。</p>
    <QueryContent query={cookie} title="CookieCloud 配置">{data => <CookieForm settings={data} />}</QueryContent></section>;
}
