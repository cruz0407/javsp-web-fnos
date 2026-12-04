import { useEffect, useRef, useState } from 'react';
import { useQueryClient } from '@tanstack/react-query';
import { useSearchParams } from 'react-router-dom';
import { post, request } from '../api';
import { useApi } from '../query';
import { Button, Failure, Header, Modal, State } from '../ui';
import { Confirm, formAction, QueryContent, segment, text, useCommand } from '../features/settings/controls';
import { AiAccessPanel } from '../features/assistant/AiAccess';
import { AssistantMarkdown } from '../features/assistant/Markdown';
import '../features/settings/migration.css';

const listPath = '/api/ai/conversations';
const phases: Record<string, string> = { thinking: '正在思考…', answering: '正在回复…', tools: '正在调用工具…', compressing: '正在整理上下文…' };
const statuses: Record<string, string> = {
  running: '生成中', completed: '已完成', stopped: '已停止', pending: '待确认', rejected: '已取消',
  executing: '执行中', failed: '失败', unknown: '结果未知',
};
const tools: Record<string, string> = { create_task: '创建整理任务', update_metadata: '更新影片资料', save_crawler: '保存爬虫', test_crawler: '测试爬虫' };
const suggestions = ['查看最近失败的刮削任务，分析原因', '列出可用爬虫和刮削预设', '帮我制作一个新的爬虫'];

type Connection = { enabled: boolean; provider: string; model: string };
type Summary = { id: string; title: string; status: string };
type Turn = { id: string; role: string; content: string; status?: string; phase?: string; reasoning_content?: string };
type Step = { id: string; turn_id?: string; tool: string; status: string; result?: unknown };
type PendingAction = Step & { arguments: unknown; error?: string };
type Conversation = Summary & { turns: Turn[]; actions: PendingAction[]; steps: Step[]; error?: string };

function Detail({ title, value, open }: { title: string; value: unknown; open?: boolean }) {
  return <details open={open}><summary>{title}</summary><pre>{typeof value === 'string' ? value : JSON.stringify(value, null, 2)}</pre></details>;
}

function Rename({ current, onClose, save }: { current: Summary; onClose: () => void; save: (title: string) => Promise<void> }) {
  const command = useCommand();
  return <Modal title="重命名对话" onClose={() => { if (!command.busy) onClose(); }}>
    <form className="migration-form" onSubmit={event => formAction(event, data => void command.run(async () => { await save(text(data, 'title').trim()); onClose(); }))}>
      <label>对话名称<input name="title" defaultValue={current.title} required maxLength={80} autoFocus /></label>{command.feedback}
      <div className="actions"><Button disabled={command.busy} onClick={onClose}>取消</Button><Button type="submit" className="primary" disabled={command.busy}>保存名称</Button></div>
    </form>
  </Modal>;
}

function Workspace() {
  const [params, setParams] = useSearchParams();
  const id = params.get('conversation');
  const connection = useApi<Connection>('/api/ai/settings');
  const history = useApi<Summary[]>(listPath);
  const path = id ? `${listPath}/${segment(id)}` : null;
  const current = useApi<Conversation>(path, data => data?.status === 'running' ? 500 : false);
  const client = useQueryClient();
  const [search, setSearch] = useState('');
  const [historyOpen, setHistoryOpen] = useState(false);
  const [drafts, setDrafts] = useState<Record<string, string>>({});
  const [dialog, showDialog] = useState<'rename' | 'delete' | PendingAction>();
  const [stopping, setStopping] = useState<string>();
  const command = useCommand();
  const input = useRef<HTMLTextAreaElement>(null);
  const log = useRef<HTMLDivElement>(null);
  const follow = useRef(true);
  const conversation = current.data;
  const running = conversation?.status === 'running';
  const draft = drafts[id ?? ''] ?? '';
  const lastAssistant = conversation?.turns.reduce<string | undefined>((last, turn) => turn.role === 'assistant' ? turn.id : last, undefined);
  const phase = conversation?.turns.at(-1)?.phase;
  const status = conversation?.status;

  useEffect(() => {
    if (id && status && status !== 'running') {
      setStopping(previous => previous === id ? undefined : previous);
      void client.invalidateQueries({ queryKey: [listPath] });
    }
  }, [client, id, status]);
  useEffect(() => {
    const element = log.current;
    if (element && follow.current) element.scrollTop = element.scrollHeight;
  }, [conversation]);

  function select(next?: string) {
    follow.current = true;
    setHistoryOpen(false);
    setParams(next ? { conversation: next } : {});
  }
  function setDraft(value: string) { setDrafts(previous => ({ ...previous, [id ?? '']: value })); }
  async function accept(next: Conversation) {
    const key = [`${listPath}/${segment(next.id)}`];
    await client.cancelQueries({ queryKey: key, exact: true });
    client.setQueryData(key, next);
  }
  function send(message: string) {
    if (!message.trim() || command.busy || running || !connection.data?.enabled || (id && !conversation)) return;
    void command.run(async () => {
      const next = await post<Conversation>('/api/ai/chat', { message: message.trim(), conversation_id: id });
      await accept(next);
      setDrafts(previous => ({ ...previous, [id ?? '']: '', [next.id]: '' }));
      follow.current = true;
      if (next.id !== id) select(next.id);
      void history.refetch();
    });
  }
  const toolName = (tool: string) => tools[tool] || tool;
  const historyItems = history.data?.filter(item => item.title.toLowerCase().includes(search.trim().toLowerCase()));
  const canSend = connection.data?.enabled && !connection.isError && !running && !command.busy && (!id || (conversation && !current.isError));
  return <>
    <Header title="AI 助手" description="查询影片资料、分析整理失败，并预览可执行操作。" />
    <AiAccessPanel />
    <div className="migration-chat">
      <section className="panel" aria-label="会话管理"><div className="section-heading"><h2>会话</h2><div className="actions">
        <Button className="migration-history-toggle" aria-expanded={historyOpen} aria-controls="migration-conversations" onClick={() => setHistoryOpen(previous => !previous)}>{historyOpen ? '收起会话' : '查看会话'}</Button>
        <Button disabled={command.busy} onClick={() => { select(); input.current?.focus(); }}>新建对话</Button>
      </div></div>
        <div className={`migration-stack migration-history-controls${historyOpen ? ' migration-history-open' : ''}`} id="migration-conversations">
          <label>搜索对话<input type="search" value={search} onChange={event => setSearch(event.target.value)} /></label>
          <QueryContent query={history} title="会话列表">{() => historyItems?.length ? <div className="migration-stack migration-history">{historyItems.map(item =>
            <Button key={item.id} aria-pressed={id === item.id} disabled={command.busy} onClick={() => select(item.id)}>{item.title}{item.status === 'running' && ' · 生成中'}</Button>)}</div>
            : <p>{search ? '没有匹配的会话' : '暂无历史会话'}</p>}</QueryContent>
        </div>
      </section>
      <section className="panel migration-section" aria-label="AI 对话">
        {connection.isError ? <Failure title="无法读取 AI 配置" error={connection.error} retry={connection.refetch} /> : connection.data ?
          <p className={connection.data.enabled ? undefined : 'notice'}>{connection.data.enabled ? `${connection.data.provider} · ${connection.data.model}` : '请在“AI 接入设置”中配置模型并启用助手。'}</p> : <p role="status">正在读取 AI 配置</p>}
        {id && !conversation && <QueryContent query={current} title="对话">{() => null}</QueryContent>}
        {conversation && <div className="section-heading"><h2>{conversation.title}</h2><div className="actions">
          <Button disabled={running || command.busy} onClick={() => showDialog('rename')}>重命名</Button>
          <Button disabled={running || command.busy} onClick={() => showDialog('delete')}>删除对话</Button>
        </div></div>}
        <div ref={log} className="migration-stack migration-log" role="log" aria-label="对话回复" onScroll={event => {
          const element = event.currentTarget;
          follow.current = element.scrollHeight - element.scrollTop - element.clientHeight < 80;
        }}>
          {!id && <State title="开始新对话" detail="发送番号、文件路径或需要诊断的问题。"><div className="actions">{suggestions.map(prompt =>
            <Button key={prompt} onClick={() => { setDraft(prompt); input.current?.focus(); }}>{prompt}</Button>)}</div></State>}
          {conversation?.turns.map(turn => {
            const steps = conversation.steps.filter(step => (step.turn_id ?? lastAssistant) === turn.id);
            const actions = conversation.actions.filter(action => (action.turn_id ?? lastAssistant) === turn.id);
            return <article key={turn.id} className={`migration-turn${turn.role === 'user' ? ' migration-turn-user' : ''}`}>
              <strong>{turn.role === 'user' ? '你' : 'JavSP'}</strong>
              {turn.reasoning_content && <details><summary>查看思考内容</summary><AssistantMarkdown value={turn.reasoning_content} /></details>}
              {steps.length > 0 && <details><summary>工具记录 · {steps.length}</summary>{steps.map(step =>
                <Detail key={step.id} title={`${toolName(step.tool)} · ${statuses[step.status] || step.status}`} value={step.result} />)}</details>}
              {turn.content && (turn.role === 'user' ? <div className="migration-turn-body">{turn.content}</div> : <AssistantMarkdown value={turn.content} />)}
              {turn.status === 'stopped' && <small>已停止生成</small>}
              {turn.status === 'failed' && <small>回复中断，已保留收到的内容。</small>}
              {actions.map(action => <div className="migration-stack notice" key={action.id}>
                <h3>{toolName(action.tool)} · {statuses[action.status] || action.status}</h3>
                {action.tool === 'save_crawler' && <p>保存的代码可由爬虫测试和整理任务执行。请先检查代码。</p>}
                <Detail title="查看操作内容" value={action.arguments} open={action.status === 'pending'} />
                {action.result != null && <Detail title="执行结果" value={action.result} />}
                {action.error && <p className="error-text" role="alert">{action.error}</p>}
                {action.status === 'pending' && !running && <div className="actions">
                  <Button className="primary" disabled={command.busy} onClick={() => showDialog(action)}>确认执行</Button>
                  <Button disabled={command.busy} onClick={() => void command.run(async () => {
                    await accept(await post<Conversation>(`${path}/actions/${segment(action.id)}`, { approve: false }));
                  })}>取消操作</Button>
                </div>}
              </div>)}
              {turn.role !== 'user' && turn.content && turn.status !== 'running' && <Button onClick={() => void command.run(async () => {
                await navigator.clipboard.writeText(turn.content); return '已复制回复';
              })}>复制回复</Button>}
            </article>;
          })}
        </div>
        {current.isError && conversation && <Failure title="对话连接中断" error={current.error} retry={current.refetch} />}
        {conversation?.error && <p className="error-text" role="alert">{conversation.error}</p>}
        {running && <p role="status">{stopping === id ? '正在停止生成…' : phase ? phases[phase] ?? '正在处理…' : '正在连接模型…'}</p>}
        {command.feedback}
        <form className="migration-stack" onSubmit={event => { event.preventDefault(); send(draft); }}>
          <label>向 AI 发送消息<textarea ref={input} value={draft} rows={3} maxLength={12000} onChange={event => setDraft(event.target.value)}
            onKeyDown={event => { if (event.key === 'Enter' && !event.shiftKey && !event.nativeEvent.isComposing) { event.preventDefault(); event.currentTarget.form?.requestSubmit(); } }}
            placeholder="输入番号或描述遇到的问题" /></label>
          <div className="actions"><Button type="submit" className="primary" disabled={!canSend || !draft.trim()}>发送</Button>
            {running && <Button disabled={command.busy || stopping === id || conversation.actions.some(action => action.status === 'executing')} onClick={() => void command.run(async () => {
              await post(`${path}/stop`); setStopping(id ?? undefined); await current.refetch();
            })}>停止生成</Button>}
            <small>Enter 发送 · Shift + Enter 换行</small></div>
        </form>
      </section>
    </div>
    {dialog === 'rename' && conversation && <Rename current={conversation} onClose={() => showDialog(undefined)} save={async title => {
      await accept(await request<Conversation>(path!, { method: 'PATCH', data: { title } })); await history.refetch();
    }} />}
    {dialog === 'delete' && conversation && <Confirm title="删除对话" detail={`永久删除“${conversation.title}”的对话记录。`} label="确认删除对话" onClose={() => showDialog(undefined)} action={async () => {
      await request(path!, { method: 'DELETE' }); select(); client.removeQueries({ queryKey: [path], exact: true }); await history.refetch();
    }} />}
    {typeof dialog === 'object' && <Confirm title="执行 AI 建议" detail={`确认执行“${toolName(dialog.tool)}”。请先检查对话中的操作内容。`} label="确认执行操作" onClose={() => showDialog(undefined)} action={async () => {
      await accept(await post<Conversation>(`${path}/actions/${segment(dialog.id)}`, { approve: true }));
    }} />}
  </>;
}

export default function Assistant({ canManage }: { canManage: boolean }) {
  return <div className="migration-page">{canManage ? <Workspace /> : <><Header title="AI 助手" /><State title="权限不足" detail="只有管理员可以使用 AI 助手。" /></>}</div>;
}
