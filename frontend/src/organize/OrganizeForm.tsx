import { useRef, useState } from 'react';
import type { FormEvent } from 'react';
import { useMutation } from '@tanstack/react-query';
import { FolderSearch, Play } from 'lucide-react';
import { errorMessage, post, taskUrl } from '../api';
import { client, useApi, useTask } from '../query';
import type { Preset, ScanInput, ScanResult, ScanSubmission, Task } from '../types';
import { Button, Facts, Failure, Modal, State } from '../ui';
import { PathBrowser } from './PathBrowser';
import { ScanFeedback } from './ScanFeedback';
import { refreshRecords } from './TaskInspector';

const policyLabels: Record<string, string> = { never: '保留已有文件', always: '允许覆盖已有文件', larger: '体积更大时覆盖', newer: '修改时间更新时覆盖' };

function Form({ presets, docker, previous, onSubmitted, plain = false }: {
  presets: Preset[]; docker: boolean; previous?: Task; onSubmitted?: (submission: ScanSubmission) => void; plain?: boolean;
}) {
  const pathInput = useRef<HTMLInputElement>(null);
  const busy = useRef(false);
  const [path, setPath] = useState(previous?.input_directory ?? '');
  const [files, setFiles] = useState(previous?.input_files?.join('\n') ?? '');
  const [preset, setPreset] = useState<Preset | undefined>(presets.find(value => value.id === previous?.preset_id) ?? presets[0]);
  const [skip, setSkip] = useState(true);
  const [confirm, setConfirm] = useState<ScanInput>();
  const [browse, setBrowse] = useState(false);
  const [submission, setSubmission] = useState<ScanSubmission>();
  const scan = useMutation({
    mutationFn: (payload: ScanInput) => post<ScanResult>('/api/tasks', payload),
    onSuccess: (response, payload) => {
      const next = { response, payload, submittedAt: Date.now() };
      const task = response.tasks[0];
      if (task) client.setQueryData([taskUrl(task.id)], task);
      setSubmission(next);
      onSubmitted?.(next);
      void refreshRecords();
    },
    onSettled: () => { busy.current = false; },
  });
  const config = preset?.form_values?.summarizer;

  function start(value: ScanInput) {
    if (busy.current) return;
    busy.current = true;
    scan.mutate(value);
  }
  function submit(event: FormEvent<HTMLFormElement>) {
    event.preventDefault();
    if (!preset || !path.trim() || scan.isPending || busy.current) return;
    const chosen = files.split(/\r?\n/).map(value => value.trim()).filter(Boolean);
    const value: ScanInput = { input_directory: path.trim(), preset_id: preset.id, skip_scraped: skip, ...(chosen.length ? { input_files: chosen } : {}) };
    if (!skip) { setConfirm(value); return; }
    start(value);
  }
  function choose(value: string) {
    setPath(value);
    setFiles('');
    setBrowse(false);
    setSubmission(undefined);
    scan.reset();
    requestAnimationFrame(() => pathInput.current?.focus());
  }
  return <form className={plain ? 'organize-form' : 'panel organize-form'} aria-label="整理表单" onSubmit={submit}>
    {!plain && <h2>源文件与预设</h2>}
    {previous && <p className="notice">已带入原任务路径与文件清单，请核对路径和预设。{(previous.metadata_override || previous.backfill) && '原任务包含人工资料。增量模式保留有效 NFO。关闭增量后，重新刮削不会继承旧任务中的人工字段。'}</p>}
    <div className="path-field"><label htmlFor="source-path">源路径</label><div className="input-actions"><input ref={pathInput} id="source-path" value={path} required placeholder="服务端的视频文件或目录" onChange={event => { setPath(event.target.value); scan.reset(); }} />
      <Button onClick={() => setBrowse(true)}><FolderSearch size={16} aria-hidden />选择路径</Button></div></div>
    <label>预设<select value={preset?.id ?? ''} required onChange={event => { setPreset(presets.find(value => value.id === event.target.value)); scan.reset(); }}>
      {presets.map(value => <option value={value.id} key={value.id}>{value.name}</option>)}
    </select></label>
    {!preset && <p>没有可用预设，请先在工作台的“刮削预设”中创建。</p>}
    <details open={files.length > 0 || undefined}><summary>指定文件清单（可选）</summary><label>一个绝对路径一行<textarea rows={3} value={files} placeholder="留空时扫描整个源路径" onChange={event => { setFiles(event.target.value); scan.reset(); }} /></label></details>
    <label className="check"><input type="checkbox" checked={skip} onChange={event => { setSkip(event.target.checked); scan.reset(); }} />智能增量 · 保留已完成资料，优先补全</label>
    {config && <section className="destination"><h3>目标路径预览</h3><code>{config.move_files === false ? '源文件所在目录' : config.path?.output_folder_pattern || '预设未报告目录模板'}</code>
      <span className="chip">{policyLabels[config.existing_file_policy || ''] || config.existing_file_policy || '覆盖策略未报告'}</span></section>}
    <p className="organize-hint">提交后留在工作台查看后台进度。关闭智能增量会重新获取资料；待检查或暂缓项会在后台终止本次扫描并给出原因。</p>
    <div className="actions"><Button type="submit" className="primary" disabled={!preset || !path.trim() || scan.isPending}><Play size={16} aria-hidden />提交扫描</Button></div>
    {scan.isPending && <p role="status">正在提交扫描…</p>}
    {scan.isError && <p role="alert" className="error-text">提交失败：{errorMessage(scan.error)}。可修改路径后重试。</p>}
    {!onSubmitted && submission && <ScanFeedback submission={submission} />}
    {confirm && preset && <Modal title="确认强制重刮" onClose={() => { if (!scan.isPending) setConfirm(undefined); }}>
      <Facts values={[['源路径', confirm.input_directory], ['预设', preset.name], ['覆盖策略', policyLabels[config?.existing_file_policy || ''] || config?.existing_file_policy || '未报告']]} />
      <p>本次会重新获取影片资料，并按预设的冲突策略覆盖已有文件。</p>
      <p className="notice">待检查或暂缓项会在后台终止本次扫描，不会创建子任务；可在扫描卡片查看原因。</p>
      <div className="actions"><Button disabled={scan.isPending} onClick={() => setConfirm(undefined)}>取消</Button>
        <Button className="primary" disabled={scan.isPending} onClick={() => { const value = confirm; setConfirm(undefined); start(value); }}>确认强制重刮</Button></div>
    </Modal>}
    {browse && <PathBrowser docker={docker} kind="any" historyKey="scrape" initialPath={path} close={() => setBrowse(false)} choose={choose} />}
  </form>;
}

export function OrganizeForm({ id, onSubmitted, plain = false }: { id?: string; onSubmitted?: (submission: ScanSubmission) => void; plain?: boolean }) {
  const presets = useApi<Preset[]>('/api/presets');
  const runtime = useApi<{ docker: boolean }>('/api/runtime');
  const previous = useTask(id);
  const failed = [presets, runtime, previous].find(query => query.isError);
  if (failed) return <Failure title="读取整理配置失败" error={failed.error} retry={failed.refetch} />;
  if (!presets.data || !runtime.data || (id && !previous.data)) return <State title="正在读取预设" mode="loading" />;
  return <Form key={id ?? ''} presets={presets.data} docker={runtime.data.docker} previous={previous.data} onSubmitted={onSubmitted} plain={plain} />;
}
