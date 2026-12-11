import { useRef, useState } from 'react';
import type { FormEvent } from 'react';
import { useMutation } from '@tanstack/react-query';
import { FolderSearch, RefreshCw, Sparkles } from 'lucide-react';
import { errorMessage, post, taskUrl } from '../api';
import { client, useApi, useTask } from '../query';
import type { Preset, ScanInput, ScanResult, ScanSubmission, SmartGapPlan, Task } from '../types';
import { Button, Facts, Failure, Modal, State } from '../ui';
import { PathBrowser } from './PathBrowser';
import { refreshRecords } from './TaskInspector';
import { targetPreview } from '../features/scrape/model';

const policyLabels: Record<string, string> = { never: '保留已有文件', always: '允许覆盖已有文件', larger: '体积更大时覆盖', newer: '修改时间更新时覆盖' };
const sourcePathStorageKey = 'javsp.scrape.source-path';

function storedSourcePath() {
  try { return localStorage.getItem(sourcePathStorageKey)?.trim() ?? ''; } catch { return ''; }
}

function rememberSourcePath(value: string) {
  const path = value.trim();
  if (!path) return;
  try { localStorage.setItem(sourcePathStorageKey, path); } catch { /* 隐私模式或存储禁用时不影响提交 */ }
}

function Form({ presets, docker, previous, onSubmitted, plain = false }: {
  presets: Preset[]; docker: boolean; previous?: Task; onSubmitted?: (submission: ScanSubmission) => void; plain?: boolean;
}) {
  const pathInput = useRef<HTMLInputElement>(null);
  const busy = useRef(false);
  const planning = useRef(false);
  const applying = useRef(false);
  const [path, setPath] = useState(previous?.input_directory ?? storedSourcePath());
  const [preset, setPreset] = useState<Preset | undefined>(presets.find(value => value.id === previous?.preset_id) ?? presets[0]);
  const [confirm, setConfirm] = useState<ScanInput>();
  const [browse, setBrowse] = useState(false);
  const [planFor, setPlanFor] = useState<ScanInput>();
  function recordSubmission(response: ScanResult, payload: ScanInput) {
    const next = { response, payload, submittedAt: Date.now() };
    const task = response.tasks[0];
    if (task) client.setQueryData([taskUrl(task.id)], task);
    rememberSourcePath(payload.input_directory);
    onSubmitted?.(next);
    void refreshRecords();
  }
  const scan = useMutation({
    mutationFn: (payload: ScanInput) => post<ScanResult>('/api/tasks', payload),
    onSuccess: recordSubmission,
    onSettled: () => { busy.current = false; },
  });
  const applyPlan = useMutation({
    mutationFn: (payload: { plan: SmartGapPlan; input: ScanInput }) =>
      post<ScanResult>('/api/tasks/smart', { plan_id: payload.plan.plan_id }),
    onSuccess: (response, payload) => {
      recordSubmission(response, payload.input);
      setPlanFor(undefined);
      plan.reset();
    },
    onSettled: () => { applying.current = false; busy.current = false; },
  });
  const plan = useMutation({
    mutationFn: (payload: ScanInput) => post<SmartGapPlan>('/api/tasks/plan', payload),
    onSettled: () => { planning.current = false; },
  });
  const config = preset?.form_values?.summarizer;
  const target = targetPreview(path, config);
  const blocked = !preset || !path.trim() || scan.isPending || plan.isPending || applyPlan.isPending;

  function start(value: ScanInput) {
    if (busy.current) return;
    busy.current = true;
    scan.mutate(value);
  }
  function openPlan() {
    if (!preset || !path.trim() || scan.isPending || plan.isPending || applyPlan.isPending || busy.current || planning.current) return;
    planning.current = true;
    const value: ScanInput = { input_directory: path.trim(), preset_id: preset.id, skip_scraped: true };
    setPlanFor(value);
    plan.reset();
    plan.mutate(value);
  }
  function closePlan() {
    if (scan.isPending || applyPlan.isPending || applying.current) return;
    planning.current = false;
    setPlanFor(undefined);
    plan.reset();
  }
  function submit(event: FormEvent<HTMLFormElement>) {
    event.preventDefault();
  }
  function openFullConfirm() {
    if (!preset || !path.trim() || scan.isPending || plan.isPending || applyPlan.isPending || busy.current) return;
    setConfirm({ input_directory: path.trim(), preset_id: preset.id, skip_scraped: false });
  }
  function choose(value: string) {
    setPath(value);
    rememberSourcePath(value);
    setBrowse(false);
    scan.reset();
    closePlan();
    requestAnimationFrame(() => pathInput.current?.focus());
  }
  return <form className={plain ? 'organize-form' : 'panel organize-form'} aria-label="整理表单" onSubmit={submit}>
    {!plain && <h2>源文件与预设</h2>}
    {previous && <p className="notice">已带入原任务路径与预设，请核对。{(previous.metadata_override || previous.backfill) && '原任务包含人工资料。智能刮削保留有效 NFO；全量刮削不会继承旧任务中的人工字段。'}</p>}
    <div className="path-field"><label htmlFor="source-path">源路径</label><div className="input-actions"><input ref={pathInput} id="source-path" value={path} required placeholder="服务端的视频文件或目录" onChange={event => { setPath(event.target.value); scan.reset(); closePlan(); }} />
      <Button onClick={() => setBrowse(true)}><FolderSearch size={16} aria-hidden />选择路径</Button></div></div>
    <label>预设<select value={preset?.id ?? ''} required onChange={event => { setPreset(presets.find(value => value.id === event.target.value)); scan.reset(); closePlan(); }}>
      {presets.map(value => <option value={value.id} key={value.id}>{value.name}</option>)}
    </select></label>
    {!preset && <p>没有可用预设，请先在工作台的“刮削预设”中创建。</p>}
    {target && <p className="destination"><span>目标路径</span><code>{target}</code></p>}
    <p className="organize-hint">提交后留在工作台查看后台进度。智能刮削先只读检查本地 NFO、标题/简介、海报/横图/剧照与影片预览，显示缺口计划后只提交需要修复的影片；全量刮削会重新获取资料，待检查或暂缓项会在后台终止本次扫描并给出原因。</p>
    <div className="actions">
      <Button className="primary" disabled={blocked} onClick={openPlan}><Sparkles size={16} aria-hidden />智能刮削</Button>
      <Button disabled={blocked} onClick={openFullConfirm}><RefreshCw size={16} aria-hidden />全量刮削</Button>
    </div>
    {scan.isPending && <p role="status">正在提交刮削…</p>}
    {scan.isError && <p role="alert" className="error-text">提交失败：{errorMessage(scan.error)}。可修改路径后重试。</p>}
    {planFor && <Modal title="智能刮削缺口计划" onClose={closePlan} className="smart-plan-modal">
      <Facts values={[
        ['源路径', planFor.input_directory],
        ['检查方式', '仅本地文件，未联网'],
        ...(plan.data ? [['需修复', `${plan.data.submit_total} 部`], ['跳过', `${plan.data.skip_total} 部`]] as [string, string][] : []),
      ]} />
      {plan.isPending && <p role="status">正在检查本地缺失，不会联网…</p>}
      {plan.isError && <p role="alert" className="error-text">缺口检查失败：{errorMessage(plan.error)}</p>}
      {applyPlan.isError && <p role="alert" className="error-text">创建修复任务失败：{errorMessage(applyPlan.error)}</p>}
      {plan.data && <>
        <p className="organize-hint">只提交需要修复的影片，完整影片保持原样；已有人工简介或只读目录会明确标注并跳过写入。</p>
        {!!Object.keys(plan.data.gap_counts ?? {}).length && <p className="smart-plan-summary">缺口：{Object.entries(plan.data.gap_counts ?? {}).map(([gap, count]) => `${gap} ${count}`).join(' · ')}</p>}
        <ul className="smart-plan-list">
          {plan.data.items.map(item => <li key={item.path}>
            <div className="section-heading">
              <strong>{item.name || item.path.split(/[\\/]/).pop() || item.path}</strong>
              <span className="smart-plan-chips">
                <span className={`chip ${['review', 'deferred'].includes(item.state) ? 'warning' : ''}`}>{item.label || item.state}</span>
                {item.readonly && <span className="chip warning">只读</span>}
                {item.manual_plot && <span className="chip">人工简介保护</span>}
                {item.manual_title && <span className="chip">人工标题保护</span>}
              </span>
            </div>
            <p className="smart-plan-gaps">缺口：{item.gaps?.length ? item.gaps.join(' · ') : '无'}</p>
            <p className="smart-plan-actions">预计：{item.actions?.length ? item.actions.join(' · ') : '跳过'}</p>
            {item.reason && <p className="smart-plan-reason">{item.reason}</p>}
          </li>)}
        </ul>
        {plan.data.truncated && <p className="organize-hint">计划展示前 {plan.data.items.length} 部，共 {plan.data.items_total} 部；提交时仍只处理需要修复的影片。</p>}
      </>}
      <div className="actions">
        <Button disabled={applyPlan.isPending} onClick={closePlan}>取消</Button>
        {!plan.isError && (!plan.data || plan.data.submit_total > 0) && <Button className="primary" disabled={!plan.data || applyPlan.isPending} onClick={() => {
          if (!plan.data || !planFor || applying.current) return;
          applying.current = true;
          busy.current = true;
          applyPlan.mutate({ plan: plan.data, input: planFor });
        }}>{applyPlan.isPending ? '正在创建修复任务…' : plan.data ? `只提交需修复项（${plan.data.submit_total}）` : '等待检查…'}</Button>}
        {plan.data?.submit_total === 0 && <Button className="primary" onClick={closePlan}>全部完整，无需处理</Button>}
      </div>
    </Modal>}
    {confirm && preset && <Modal title="确认全量刮削" onClose={() => { if (!scan.isPending) setConfirm(undefined); }}>
      <Facts values={[['源路径', confirm.input_directory], ['预设', preset.name], ['覆盖策略', policyLabels[config?.existing_file_policy || ''] || config?.existing_file_policy || '未报告']]} />
      <p>本次会重新获取影片资料，并按预设的冲突策略覆盖已有文件。{(previous?.metadata_override || previous?.backfill) && '旧任务中的人工字段不会被继承。'}</p>
      <p className="notice">待检查或暂缓项会在后台终止本次扫描，不会创建子任务；可在扫描卡片查看原因。</p>
      <div className="actions"><Button disabled={scan.isPending} onClick={() => setConfirm(undefined)}>取消</Button>
        <Button className="primary" disabled={scan.isPending} onClick={() => { const value = confirm; setConfirm(undefined); start(value); }}>确认全量刮削</Button></div>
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
