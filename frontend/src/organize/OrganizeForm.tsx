import { useRef, useState } from 'react';
import type { FormEvent } from 'react';
import { useMutation } from '@tanstack/react-query';
import { Check, FolderSearch } from 'lucide-react';
import { useNavigate } from 'react-router-dom';
import { errorMessage, post } from '../api';
import { useApi, useTask } from '../query';
import type { Inspection, Preset, ScanInput, ScanResult, Task } from '../types';
import { Button, Facts, Failure, Modal, State, taskRoute } from '../ui';
import { PathBrowser } from './PathBrowser';
import { Decisions, refreshRecords } from './TaskInspector';

const policyLabels: Record<string, string> = { never: '保留已有文件', always: '允许覆盖已有文件', larger: '体积更大时覆盖', newer: '修改时间更新时覆盖' };

function Form({ presets, docker, previous }: { presets: Preset[]; docker: boolean; previous?: Task }) {
  const navigate = useNavigate();
  const pathInput = useRef<HTMLInputElement>(null);
  const [path, setPath] = useState(previous?.input_directory ?? '');
  const [files, setFiles] = useState(previous?.input_files?.join('\n') ?? '');
  const [preset, setPreset] = useState<Preset | undefined>(presets.find(value => value.id === previous?.preset_id) ?? presets[0]);
  const [skip, setSkip] = useState(true);
  const [confirm, setConfirm] = useState(false);
  const [browse, setBrowse] = useState(false);
  const inspection = useMutation({ mutationFn: async (payload: ScanInput) => {
    const { input_directory, input_files, preset_id } = payload;
    const result = await post<Inspection>('/api/scrape-status', { path: input_directory, input_files, preset_id });
    if (result.error) throw new Error(result.error);
    return { result, payload };
  } });
  const scan = useMutation({
    mutationFn: (payload: ScanInput) => post<ScanResult>('/api/tasks', payload),
    onSuccess: response => {
      void refreshRecords();
      const submission = response.stopping ? '原扫描正在退出，暂未创建新任务。' : response.reused ? '同范围已有扫描，已打开原任务。' : '已提交扫描，可在任务中查看进度。';
      navigate(taskRoute(response.tasks[0].id), { state: { submission } });
    },
  });
  const config = preset?.form_values?.summarizer;
  const data = inspection.data;
  const risk = Boolean(data?.result.counts?.review || data?.result.counts?.deferred);
  const reviewed = data && data.result.items.length > 0 && (data.payload.skip_scraped || !risk);
  function resetCheck() { inspection.reset(); scan.reset(); }
  function checkPath(event?: FormEvent<HTMLFormElement>) {
    event?.preventDefault();
    if (!preset || !path.trim()) return;
    const selection = files.split(/\r?\n/).map(value => value.trim()).filter(Boolean);
    scan.reset();
    inspection.mutate({ input_directory: path.trim(), preset_id: preset.id, skip_scraped: skip, ...(selection.length ? { input_files: selection } : {}) });
  }
  function choose(value: string) {
    setPath(value);
    setFiles('');
    setBrowse(false);
    resetCheck();
    requestAnimationFrame(() => pathInput.current?.focus());
  }
  return <form className="panel organize-form" aria-label="整理表单" onSubmit={checkPath}>
    <h2>源文件与预设</h2>
    {previous && <p className="notice">已带入原任务路径与文件清单，请核对路径和预设。{(previous.metadata_override || previous.backfill) && '原任务包含人工资料。增量模式保留有效 NFO。关闭增量后，重新刮削不会继承旧任务中的人工字段。'}</p>}
    <div className="path-field"><label htmlFor="source-path">源路径</label><div className="input-actions"><input ref={pathInput} id="source-path" value={path} required placeholder="服务端的视频文件或目录" onChange={event => { setPath(event.target.value); resetCheck(); }} />
      <Button onClick={() => setBrowse(true)}><FolderSearch size={16} aria-hidden />选择路径</Button></div></div>
    <label>预设<select value={preset?.id ?? ''} required onChange={event => { setPreset(presets.find(value => value.id === event.target.value)); resetCheck(); }}>
      {presets.map(value => <option value={value.id} key={value.id}>{value.name}</option>)}
    </select></label>
    {!preset && <p>没有可用预设，请先在工作台的“刮削预设”中创建。</p>}
    <details open={files.length > 0 || undefined}><summary>指定文件清单（可选）</summary><label>一个绝对路径一行<textarea rows={3} value={files} placeholder="留空时检查整个源路径" onChange={event => { setFiles(event.target.value); resetCheck(); }} /></label></details>
    <label className="check"><input type="checkbox" checked={skip} onChange={event => { setSkip(event.target.checked); resetCheck(); }} />智能增量 · 保留已完成资料，优先补全</label>
    {config && <section className="destination"><h3>目标路径预览</h3><code>{config.move_files === false ? '源文件所在目录' : config.path?.output_folder_pattern || '预设未报告目录模板'}</code>
      <span className="chip">{policyLabels[config.existing_file_policy || ''] || config.existing_file_policy || '覆盖策略未报告'}</span></section>}
    <div className="actions"><Button type="submit" disabled={!preset || inspection.isPending || scan.isPending}><FolderSearch size={16} aria-hidden />检查路径</Button>
      <Button className="primary" disabled={!reviewed || scan.isPending} onClick={() => setConfirm(true)}><Check size={16} aria-hidden />确认并提交</Button></div>
    {inspection.isPending && <p role="status">正在检查源文件与 NFO…</p>}
    {inspection.isError && <Failure title="路径检查失败" error={inspection.error} retry={checkPath} />}
    {data && <section className="inspection" aria-live="polite"><h3>检查结果 · {data.result.total} 个视频</h3><Decisions items={data.result.items} />
      {risk && <p className="notice">{skip ? '增量模式会保留待检查或暂缓的原文件。' : '先解决待检查或暂缓项，或恢复增量模式后重新检查。'}</p>}</section>}
    {scan.isError && <p className="error-text" role="alert">{errorMessage(scan.error)}</p>}
    {scan.isPending && <p role="status">正在提交扫描…</p>}
    {confirm && reviewed && <Modal title="确认整理扫描" onClose={() => setConfirm(false)}>
      <Facts values={[[ '源路径', data.result.path ], [ '预设', preset?.name ], [ '检查范围', `${data.result.total} 个视频` ]]} />
      <p>{skip ? '增量模式会保留已有有效资料，并跳过待检查的文件。' : '重新获取资料，并应用预设的冲突策略。'}</p>
      <div className="actions"><Button onClick={() => setConfirm(false)}>取消</Button><Button className="primary" onClick={() => { setConfirm(false); scan.mutate(data.payload); }}>提交扫描</Button></div>
    </Modal>}
    {browse && <PathBrowser docker={docker} kind="any" historyKey="scrape" initialPath={path} close={() => setBrowse(false)} choose={choose} />}
  </form>;
}

export function OrganizeForm({ id }: { id?: string }) {
  const presets = useApi<Preset[]>('/api/presets');
  const runtime = useApi<{ docker: boolean }>('/api/runtime');
  const previous = useTask(id);
  const failed = [presets, runtime, previous].find(query => query.isError);
  if (failed) return <Failure title="读取整理配置失败" error={failed.error} retry={failed.refetch} />;
  if (!presets.data || !runtime.data || (id && !previous.data)) return <State title="正在读取预设" mode="loading" />;
  return <Form key={id ?? ''} presets={presets.data} docker={runtime.data.docker} previous={previous.data} />;
}
