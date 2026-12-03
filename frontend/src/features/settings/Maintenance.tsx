import { useState } from 'react';
import { useQueryClient } from '@tanstack/react-query';
import { post } from '../../api';
import { useApi } from '../../query';
import { Button, Failure } from '../../ui';
import { Confirm, formAction, put, QueryContent, text, useCommand } from './controls';

const path = '/api/update';
const activeJobs: Record<string, boolean> = { scheduled: true, downloading: true, restarting: true };
type Preferences = { check_enabled: boolean; auto_update: boolean; experience_program: boolean; check_interval_hours: number };
type Check = { available?: boolean; checked_at?: string; target?: string; error?: string };
type Job = { status: string; message?: string };
type Update = { current: string; channel: string; settings: Preferences; result: Check; job: Partial<Job>; capability: { supported: boolean; reason?: string }; activation?: Job; activation_error?: string };

function UpdateForm({ data, retry, staleError }: { data: Update; retry: () => unknown; staleError?: unknown }) {
  const client = useQueryClient();
  const command = useCommand();
  const [confirm, setConfirm] = useState<Preferences | 'apply'>();
  const [savingChannel, setSavingChannel] = useState('');
  const busy = activeJobs[data.job.status ?? ''] === true;
  const result = data.result;
  const status = result.error ? `检查失败：${result.error}` : result.available ? `可安装版本：${result.target || '新版本'}` : result.checked_at ? '当前已是最新版本' : '尚未检查';
  async function save(body: Preferences) {
    const next = await put<Update>(`${path}/settings`, body);
    client.setQueryData([path], next);
    setSavingChannel(next.activation_error ? `更新渠道已保存，安装失败：${next.activation_error}` : next.activation ? '更新渠道已保存' : '更新设置已保存');
  }
  return <>
    <div className="actions"><span className="chip">当前 {data.current}</span><span className="chip">{data.channel === 'bata' ? '体验版' : '正式版'}</span></div>
    <p role="status">{status}</p>
    {data.job.message && <p className={busy ? 'notice' : undefined} role="status">{data.job.message}</p>}
    {busy && <p>更新期间服务可能短暂断开，页面会持续读取安装进度。</p>}
    {data.capability.reason && <p>{data.capability.reason}</p>}
    {staleError != null && <Failure title="暂时无法读取更新状态" error={staleError} retry={retry} />}
    <form className="migration-stack" onSubmit={event => formAction(event, fields => {
      const next = { check_enabled: fields.has('check'), auto_update: fields.has('auto'), experience_program: fields.has('experience'), check_interval_hours: Number(text(fields, 'interval')) };
      if (next.experience_program !== data.settings.experience_program || (next.auto_update && !data.settings.auto_update)) setConfirm(next);
      else void command.run(() => save(next));
    })}>
      <fieldset className="migration-stack" disabled={command.busy || busy}>
        <label className="check"><input type="checkbox" name="check" defaultChecked={data.settings.check_enabled} />自动检查更新</label>
        <label className="check"><input type="checkbox" name="auto" defaultChecked={data.settings.auto_update} />发现新版本后自动更新</label>
        <label className="check"><input type="checkbox" name="experience" defaultChecked={data.settings.experience_program} />加入体验计划</label>
        <p>保存不同的更新渠道会立即尝试安装对应版本。</p>
        <label>检查间隔（小时）<input name="interval" type="number" min={1} max={168} required defaultValue={data.settings.check_interval_hours} /></label>
        <div className="actions"><Button type="submit" className="primary">保存更新设置</Button>
          <Button onClick={() => void command.run(async () => {
            const next = await post<Check>(`${path}/check`);
            client.setQueryData<Update>([path], previous => previous && { ...previous, result: next });
            if (next.error) throw new Error(next.error);
          })}>立即检查</Button>
          <Button disabled={!data.capability.supported || !result.available || staleError != null} onClick={() => setConfirm('apply')}>立即更新</Button>
        </div>
      </fieldset>
    </form>
    {savingChannel && <p role="status">{savingChannel}</p>}{command.feedback}
    {confirm && <Confirm title={confirm === 'apply' ? '安装软件更新' : '更改更新设置'} detail={confirm === 'apply'
      ? '确认安装更新。安装过程中服务会短暂重启。'
      : '切换更新渠道可能立即安装，启用自动更新后服务可在发现新版本时重启。'}
      label={confirm === 'apply' ? '确认安装' : '确认保存更新设置'} onClose={() => setConfirm(undefined)} action={async () => {
        if (confirm !== 'apply') { await save(confirm); return; }
        const job = await post<Job>(`${path}/apply`);
        if (job.status === 'scheduled') client.setQueryData<Update>([path], previous => previous && { ...previous, job });
        else setSavingChannel(job.message || '当前已是最新版本');
        void retry();
      }} />}
  </>;
}

function Configuration() {
  const configPath = '/api/config';
  const config = useApi<{ content: string; crawler_warnings?: string[] }>(configPath);
  const [pending, setPending] = useState<string>();
  const [message, setMessage] = useState('');
  return <section className="panel"><h2>配置文件</h2><p>编辑全局 config.yml。保存前会校验 YAML 及配置项。</p>
    <QueryContent query={config} title="配置文件">{data => <form key={data.content} className="migration-stack" onSubmit={event => formAction(event, fields => setPending(text(fields, 'content')))}>
      <label>config.yml<textarea name="content" className="migration-config" defaultValue={data.content} spellCheck={false} rows={14} required /></label>
      {!!data.crawler_warnings?.length && <ul>{data.crawler_warnings.map(warning => <li key={warning}>{warning}</li>)}</ul>}
      <div className="actions"><Button type="submit" className="primary">保存配置文件</Button></div>
    </form>}</QueryContent>
    {message && <p role="status">{message}</p>}
    {pending != null && <Confirm title="保存全局配置" detail="这会替换全局 config.yml，并影响后续整理任务。" label="确认保存配置" onClose={() => setPending(undefined)} action={async () => {
      await put(configPath, { content: pending });
      await config.refetch(); setMessage('配置文件已保存');
    }} />}
  </section>;
}

export function Maintenance() {
  const update = useApi<Update>(path, data => activeJobs[data?.job.status ?? ''] ? 1500 : false);
  return <><section className="panel"><h2>软件更新</h2><p>管理应用版本与更新检查。</p>
    {update.data ? <UpdateForm data={update.data} staleError={update.error} retry={update.refetch} />
      : <QueryContent query={update} title="更新状态">{() => null}</QueryContent>}</section><Configuration /></>;
}
