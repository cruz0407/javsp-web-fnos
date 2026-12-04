import { useEffect, useId, useState } from 'react';
import { useQueryClient } from '@tanstack/react-query';
import { useSearchParams } from 'react-router-dom';
import { post, request } from '../../api';
import { useApi } from '../../query';
import { Button, State } from '../../ui';
import { Confirm, formAction, put, QueryContent, segment, text, useCommand } from '../settings/controls';
import './ai-access.css';

const settingsPath = '/api/ai/settings';
const skillsPath = '/api/ai/skills';
const providers = {
  compatible: { label: 'OpenAI 兼容服务', url: '' },
  openai: { label: 'OpenAI', url: 'https://api.openai.com/v1' },
  deepseek: { label: 'DeepSeek', url: 'https://api.deepseek.com/v1' },
  ollama: { label: 'Ollama', url: 'http://127.0.0.1:11434/v1' },
  anthropic: { label: 'Anthropic', url: 'https://api.anthropic.com/v1' },
};
const contextFields = [
  ['context_tokens', '最长上下文（Token）', 8192, 1048576], ['max_output_tokens', '最大输出长度（Token）', 256, 65536],
  ['history_messages', '保留原文的近期消息数', 2, 40], ['max_rounds', '每次分析最多轮数', 1, 12],
  ['max_tool_calls', '每次分析最多工具调用数', 1, 24],
] as const;
const searchFields = [
  ['search_results', '最多搜索结果数', 1, 20], ['search_pages', '最多读取网页数', 1, 8],
  ['search_page_chars', '每页最多提取字符数', 1000, 32000], ['search_timeout', '搜索与网页请求超时（秒）', 5, 60],
] as const;
const numbers = [...contextFields, ...searchFields];
type NumericField = typeof numbers[number][0];
export type AiSettingsData = Record<NumericField, number> & {
  enabled: boolean; provider: keyof typeof providers; model: string; base_url: string; has_api_key: boolean; timeout: number;
  system_prompt: string; default_system_prompt: string; search_enabled: boolean; search_provider: string; search_url: string; temperature: number | null;
};
type AiPayload = Record<NumericField, number> & {
  enabled: boolean; provider: string; model: string; base_url: string; api_key: string | null; clear_api_key: boolean;
  timeout: number; system_prompt: string; search_enabled: boolean; search_provider: string; search_url: string; temperature: number | null;
};

function connection(data: FormData) {
  return { provider: text(data, 'provider'), base_url: text(data, 'base_url').trim(), api_key: text(data, 'api_key') || null,
    clear_api_key: data.has('clear_api_key'), timeout: Number(text(data, 'timeout')) };
}

function payload(data: FormData): AiPayload {
  const numeric = Object.fromEntries(numbers.map(([key]) => [key, Number(text(data, key))])) as Record<NumericField, number>;
  return { ...connection(data), ...numeric,
    enabled: data.has('enabled'), model: text(data, 'model').trim(), system_prompt: text(data, 'system_prompt').trim(),
    search_enabled: data.has('search_enabled'), search_provider: text(data, 'search_provider'), search_url: text(data, 'search_url').trim(),
    temperature: data.get('temperature') === '' ? null : Number(text(data, 'temperature')) };
}

export function AiAccessForm({ settings }: { settings: AiSettingsData }) {
  const command = useCommand();
  const client = useQueryClient();
  const [models, setModels] = useState<string[]>([]);
  const [prompt, setPrompt] = useState(settings.system_prompt);
  const [provider, setProvider] = useState(settings.provider);
  const [address, setAddress] = useState(settings.base_url);
  const [clear, setClear] = useState<AiPayload>();
  const [revision, setRevision] = useState(0);
  const [savedMessage, setSavedMessage] = useState('');
  const modelOptions = 'migration-ai-models';
  async function save(data: AiPayload) {
    const next = await put<AiSettingsData>(settingsPath, data);
    client.setQueryData([settingsPath], next);
    setPrompt(next.system_prompt);
    setProvider(next.provider);
    setAddress(next.base_url);
    setModels([]);
    setRevision(current => current + 1);
    setSavedMessage('AI 配置已保存');
  }
  function runTest(form: HTMLFormElement | null, target: 'test' | 'models' | 'test-search') {
    if (!form?.reportValidity()) return;
    const data = new FormData(form);
    void command.run(async () => {
      if (target === 'models') {
        const result = await post<{ models: string[] }>('/api/ai/models', connection(data));
        setModels(result.models);
        return `已读取 ${result.models.length} 个模型，也可手动填写模型名称。`;
      }
      return (await post<{ message: string }>(`/api/ai/${target}`, payload(data))).message;
    });
  }
  const numeric = ([key, label, min, max]: typeof numbers[number]) => <label key={key}>{label}<input name={key} type="number" required min={min} max={max} defaultValue={settings[key]} /></label>;
  return <>
    <form key={revision} className="migration-stack" onSubmit={event => formAction(event, data => {
      const body = payload(data);
      setSavedMessage('');
      if (body.clear_api_key) setClear(body);
      else void command.run(() => save(body));
    })}>
      <fieldset className="migration-stack" disabled={command.busy}>
        <h3>模型连接</h3>
        <label className="check"><input name="enabled" type="checkbox" defaultChecked={settings.enabled} />启用 AI 刮削</label>
        <small>保存后可使用 AI 助手，并在刮削预设中选择 AI 翻译。</small>
        <div className="migration-grid">
          <label>模型服务商<select name="provider" value={provider} onChange={event => {
            const next = event.target.value as AiSettingsData['provider'];
            if (!address || Object.values(providers).some(option => option.url === address)) setAddress(providers[next].url);
            setProvider(next); setModels([]);
          }}>{Object.entries(providers).map(([id, option]) => <option key={id} value={id}>{option.label}</option>)}</select></label>
          <label>模型 API 地址<input name="base_url" type="url" maxLength={2048} value={address} onChange={event => { setAddress(event.target.value); setModels([]); }} placeholder="https://api.example.com/v1" /></label>
          <label>模型名称<input name="model" list={modelOptions} maxLength={200} defaultValue={settings.model} placeholder="获取后选择，或手动填写模型 ID" /></label>
          <datalist id={modelOptions}>{models.map(model => <option key={model} value={model} />)}</datalist>
          <label>API 密钥<input name="api_key" type="password" maxLength={4096} autoComplete="new-password" onChange={() => setModels([])} placeholder={settings.has_api_key ? '留空保留已保存密钥' : '填写模型服务提供的密钥'} /></label>
          <label>请求超时（秒）<input name="timeout" type="number" min={10} max={120} defaultValue={settings.timeout} required /></label>
        </div>
        <p className={settings.has_api_key ? 'ai-access-key-state' : 'ai-access-key-state notice'} role="status">
          {settings.has_api_key ? '已保存 API 密钥，留空即可保留。' : '尚未保存 API 密钥，需要密钥的模型服务请先填写。'}
        </p>
        <label className="check"><input name="clear_api_key" type="checkbox" disabled={!settings.has_api_key} onChange={() => setModels([])} />清除已保存的 API 密钥</label>
        <div className="actions"><Button onClick={event => runTest(event.currentTarget.form, 'models')}>获取模型列表</Button><Button onClick={event => runTest(event.currentTarget.form, 'test')}>测试模型连接</Button></div>
        <fieldset className="migration-stack"><legend>联网搜索</legend>
          <label className="check"><input name="search_enabled" type="checkbox" defaultChecked={settings.search_enabled} />允许 AI 联网搜索</label>
          <div className="migration-grid">
            <label>搜索提供商<select name="search_provider" defaultValue={settings.search_provider}><option value="bing">Bing RSS</option><option value="searxng">SearXNG</option></select></label>
            <label>SearXNG 服务地址<input name="search_url" type="url" maxLength={2048} defaultValue={settings.search_url} placeholder="https://search.example.com" /></label>
            {searchFields.map(numeric)}
          </div><p>使用自建 SearXNG 时需开启 JSON 输出。</p><div className="actions"><Button onClick={event => runTest(event.currentTarget.form, 'test-search')}>测试联网搜索</Button></div>
        </fieldset>
        <fieldset className="migration-stack"><legend>上下文与生成参数</legend><div className="migration-grid">{contextFields.map(numeric)}
          <label>采样温度<input name="temperature" type="number" min={0} max={1} step="any" defaultValue={settings.temperature ?? ''} placeholder="留空使用模型默认值" /></label></div>
          <p>较长的对话会自动生成摘要。完整聊天记录仍可查看。</p>
        </fieldset>
        <fieldset className="migration-stack"><legend>预设提示词</legend><label>预设提示词<textarea name="system_prompt" rows={5} maxLength={12000} value={prompt} onChange={event => setPrompt(event.target.value)} /></label>
          <div className="actions"><Button onClick={() => setPrompt(settings.default_system_prompt)}>恢复默认提示词</Button></div>
        </fieldset>
        <div className="actions"><Button type="submit" className="primary">保存 AI 配置</Button></div>
      </fieldset>
    </form>
    {command.feedback}{savedMessage && <p role="status">{savedMessage}</p>}
    {clear && <Confirm title="清除 AI 密钥" detail="保存后会移除原有连接密钥。使用需要密钥的模型时，请重新填写。" label="确认清除密钥" onClose={() => setClear(undefined)} action={() => save(clear)} />}
  </>;
}

type Skill = { name: string; description: string };
const starterSkill = '---\nname: my-skill\ndescription: 描述技能的用途和触发场景\n---\n\n# 技能说明\n';

export function SkillsPanel({ embedded = false }: { embedded?: boolean }) {
  const skills = useApi<Skill[]>(skillsPath);
  const command = useCommand();
  const [source, edit] = useState<string>();
  const [remove, setRemove] = useState<Skill>();
  return <section className={embedded ? 'ai-access-skills' : 'panel'}><div className="section-heading"><h2>项目 Skills</h2><Button disabled={command.busy} onClick={() => edit(starterSkill)}>添加 Skill</Button></div>
    <p>AI 处理任务时可参考这些说明。</p>
    <QueryContent query={skills} title="Skills">{items => items.length ? items.map(skill => <article key={skill.name} className="migration-item">
      <div><strong>{skill.name}</strong><p>{skill.description}</p></div><div className="actions"><Button disabled={command.busy} onClick={() => void command.run(async () => {
        const result = await request<{ source: string }>(`${skillsPath}/${segment(skill.name)}`);
        edit(result.source);
      })}>编辑 {skill.name}</Button><Button disabled={command.busy} onClick={() => setRemove(skill)}>删除 {skill.name}</Button></div>
    </article>) : <State title="暂无 Skills" />}</QueryContent>
    {source != null && <form className="migration-stack" onSubmit={event => {
      event.preventDefault();
      void command.run(async () => { await put(skillsPath, { source }); edit(undefined); await skills.refetch(); return 'Skill 已保存'; });
    }}><label>SKILL.md<textarea className="migration-config" rows={9} maxLength={32000} required value={source} onChange={event => edit(event.target.value)} /></label>
      <div className="actions"><Button type="submit" className="primary" disabled={command.busy}>保存 Skill</Button><Button disabled={command.busy} onClick={() => edit(undefined)}>取消编辑</Button></div>
    </form>}
    <div className="actions"><Button disabled={command.busy} onClick={() => void command.run(async () => {
      await post(`${skillsPath}/restore-defaults`); await skills.refetch(); return '已恢复移除的内置 Skills';
    })}>恢复已移除的内置 Skills</Button></div>
    {command.feedback}
    {remove && <Confirm title="删除 Skill" detail={`删除“${remove.name}”并停止在新对话中提供此技能。`} label="确认删除 Skill" onClose={() => setRemove(undefined)} action={async () => {
      await request(`${skillsPath}/${segment(remove.name)}`, { method: 'DELETE' }); await skills.refetch();
    }} />}
  </section>;
}

export function AiAccessPanel() {
  const query = useApi<AiSettingsData>(settingsPath);
  const [params] = useSearchParams();
  const focused = params.get('section') === 'ai-access';
  const [open, setOpen] = useState(focused);
  const id = useId();
  const body = `${id}-body`;
  const enabled = query.data?.enabled === true;
  useEffect(() => {
    if (focused) setOpen(true);
  }, [focused]);
  useEffect(() => {
    if (query.isError || (query.data && !query.data.enabled)) setOpen(true);
  }, [query.isError, query.data]);
  return <section className="panel ai-access-panel" aria-labelledby={`${id}-title`}>
    <div className="ai-access-heading">
      <div><h2 id={`${id}-title`}>AI 接入设置</h2><p>配置支持工具调用的模型。保存后立即用于 AI 助手，已有配置和密钥会保留。</p></div>
      <div className="actions">
        {query.data && <span className={enabled ? 'chip' : 'chip warning'}>{enabled ? '已启用' : '未启用'}</span>}
        <Button aria-expanded={open} aria-controls={body} onClick={() => setOpen(value => !value)}>{open ? '收起设置' : '展开设置'}</Button>
      </div>
    </div>
    {open && <div id={body} className="ai-access-body">
      <QueryContent query={query} title="AI 配置">{data => <><AiAccessForm settings={data} /><SkillsPanel embedded /></>}</QueryContent>
    </div>}
  </section>;
}
