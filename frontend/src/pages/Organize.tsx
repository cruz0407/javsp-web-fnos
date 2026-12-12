import { useState } from 'react';
import { ArrowLeft } from 'lucide-react';
import { Link, useLocation, useParams, useSearchParams } from 'react-router-dom';
import { activeTask, useApi } from '../query';
import { taskUrl } from '../api';
import type { Task, TaskList } from '../types';
import { Button, Failure, Header, State, SyncPanel, stateLabel, taskRoute } from '../ui';
import { workbenchSnapshot } from '../features/scrape/model';
import { OrganizeForm } from '../organize/OrganizeForm';
import { TaskInspector } from '../organize/TaskInspector';
import { CoverEditor } from '../organize/CoverEditor';
import { coverEditorAvailable } from '../organize/cover-scope';

function Records({ selected }: { selected?: string }) {
  const [offset, setOffset] = useState(0);
  const query = useApi<TaskList>(`/api/tasks?view=manual&limit=12&offset=${offset}`,
    value => value?.items.some(activeTask) ? 4000 : false);
  const data = query.data;
  return <section className="panel records"><div className="section-heading"><h2>整理记录</h2><Button onClick={() => void query.refetch()}>刷新</Button></div>
    {query.isError ? <Failure title="整理记录加载失败" error={query.error} retry={query.refetch} /> : !data ? <State title="正在读取记录" mode="loading" /> : !data.items.length ? <p>暂无整理记录。</p> : <>
      <ul>{data.items.map(task => <li key={task.id}><Link to={taskRoute(task.id)} aria-current={task.id === selected ? 'true' : undefined}>
        <strong>{task.name || task.file_name || task.id}</strong><span className={`chip ${task.status === 'failed' ? 'warning' : ''}`}>{stateLabel(task.status)}</span>
      </Link></li>)}</ul>
      {data.total > data.limit && <div className="actions"><Button disabled={data.offset === 0} onClick={() => setOffset(data.offset - data.limit)}>上一页</Button>
        <Button disabled={data.offset + data.limit >= data.total} onClick={() => setOffset(data.offset + data.limit)}>下一页</Button></div>}
    </>}
  </section>;
}

function TaskCoverEditor({ id }: { id: string }) {
  const task = useApi<Task>(taskUrl(id));
  return coverEditorAvailable(task.data) ? <CoverEditor key={id} taskId={id} /> : null;
}

export default function Organize({ taskView = false }: { taskView?: boolean }) {
  const { id } = useParams();
  const location = useLocation();
  const state = location.state as { submission?: string; workbench?: unknown } | null;
  const [params] = useSearchParams();
  const code = params.get('code');
  const previous = taskView ? workbenchSnapshot(state?.workbench) : undefined;
  return <>
    {taskView && <nav className="task-detail-return" aria-label="返回工作台">
      <Link className="button" to="/scrape" state={previous ? { restoreWorkbench: previous } : undefined}>
        <ArrowLeft size={16} aria-hidden />返回整理与刮削</Link>
    </nav>}
    <Header title={taskView ? '整理任务' : '整理'} description={taskView ? '查看扫描判断、封面、剧照与实际输出。' : '选择路径与预设，提交后台扫描并在工作台查看进度。'}>
      {taskView ? <Link className="button primary" to="/organize">新建整理</Link> : <Link className="button" to="/presets">管理预设</Link>}
    </Header>
    {state?.submission && <p className="notice" role="status">{state.submission}</p>}
    {code && !taskView && <p className="notice">待整理影片：<strong>{code}</strong>。请填写对应的源文件路径。</p>}
    <div className="organize-layout"><div>{taskView && id ? <TaskInspector key={id} id={id} /> : <OrganizeForm id={id} />}</div>
      <aside><Records selected={taskView ? id : undefined} /><SyncPanel />{taskView && id && <TaskCoverEditor key={id} id={id} />}</aside></div>
  </>;
}
