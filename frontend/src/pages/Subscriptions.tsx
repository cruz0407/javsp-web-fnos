import { useState } from 'react';
import type { FormEvent } from 'react';
import { useMutation, useQueryClient } from '@tanstack/react-query';
import { Heart, RefreshCw } from 'lucide-react';
import { Link } from 'react-router-dom';
import { errorMessage, httpLink, post, request } from '../api';
import { useApi } from '../query';
import type { Actor, Subscription, Subscriptions as SubscriptionList } from '../types';
import { Button, CatalogCard, Failure, Modal, State } from '../ui';

const endpoint = '/api/subscriptions';
const resultLabels = { unchecked: '尚未检查', ok: '检查成功', empty: '暂无作品', error: '检查失败' };

function SubscribeForm({ refresh }: { refresh: () => Promise<void> }) {
  const [kind, setKind] = useState<Subscription['kind']>('film');
  const [filmInput, setFilmInput] = useState('');
  const [actorInput, setActorInput] = useState('');
  const [actorQuery, setActorQuery] = useState('');
  const [selected, setSelected] = useState('');
  const query = useApi<{ items: Actor[] }>(actorQuery && kind === 'actor' ? `${endpoint}/actors?${new URLSearchParams({ query: actorQuery })}` : null);
  const add = useMutation({ mutationFn: (input: { kind: Subscription['kind']; value: string }) => post<Subscription>(endpoint, input), onSuccess: async () => {
    setSelected('');
    setActorInput('');
    setFilmInput('');
    setActorQuery('');
    await refresh();
  } });
  function submit(event: FormEvent<HTMLFormElement>) {
    event.preventDefault();
    const input = String(new FormData(event.currentTarget).get('lookup') ?? '').trim();
    if (kind === 'film') {
      if (input) add.mutate({ kind, value: input });
    } else if (input) {
      setSelected('');
      if (input === actorQuery) void query.refetch();
      else setActorQuery(input);
    }
  }
  return <section className="panel subscribe-form">
    <div className="section-heading"><h2>添加订阅</h2><Heart size={18} aria-hidden /></div>
    <div className="segments" role="group" aria-label="订阅类型">
      {(['film', 'actor'] as const).map(value => <Button key={value} aria-pressed={value === kind} onClick={() => { setKind(value); add.reset(); }}>{value === 'film' ? '单片' : '演员'}</Button>)}
    </div>
    <form key={kind} onSubmit={submit}>
      <label>{kind === 'film' ? '影片番号' : '演员名称'}
        <input name="lookup" required maxLength={120} value={kind === 'actor' ? actorInput : filmInput}
          onChange={event => { if (kind === 'actor') { setActorInput(event.target.value); setActorQuery(''); setSelected(''); } else setFilmInput(event.target.value); }}
          placeholder={kind === 'film' ? '如 ABC-123' : '输入姓名或别名'} />
      </label>
      <Button className="primary" type="submit" disabled={add.isPending || (kind === 'actor' && query.isFetching)}>{kind === 'film' ? '订阅影片' : '搜索演员'}</Button>
    </form>
    {query.isError && <p className="error-text" role="alert">{errorMessage(query.error)}</p>}
    {kind === 'actor' && query.data && (query.data.items.length ? <div className="actor-choices">
      <fieldset><legend>选择演员</legend>{query.data.items.map(actor => <label key={actor.id} className="actor-choice">
        <input type="radio" name="actor" value={actor.id} checked={selected === actor.id} onChange={() => setSelected(actor.id)} />
        <span>{actor.name} <small>{actor.id}</small></span>{httpLink(actor.url) && <a href={httpLink(actor.url)} target="_blank" rel="noreferrer">资料 ↗</a>}
      </label>)}</fieldset>
      <Button className="primary" disabled={!selected || add.isPending} onClick={() => add.mutate({ kind, value: selected })}>订阅选中演员</Button>
    </div> : <p role="status">未找到演员。可试试其他姓名或别名。</p>)}
    {add.isError && <p className="error-text" role="alert">{errorMessage(add.error)}</p>}
  </section>;
}

function SubscriptionItem({ item, refresh }: { item: Subscription; refresh: () => Promise<void> }) {
  const [confirm, setConfirm] = useState(false);
  const path = `${endpoint}/${encodeURIComponent(item.id)}`;
  const change = useMutation({ mutationFn: (action: 'toggle' | 'remove') => action === 'remove'
    ? request(path, { method: 'DELETE' }) : request(path, { method: 'PATCH', data: { paused: !item.paused } }), onSuccess: refresh });
  const waiting = item.items.filter(film => !film.owned);
  const owned = item.items.filter(film => film.owned);
  const source = httpLink(item.source_url);
  return <section className="panel subscription-item">
    <div className="section-heading"><div><h3>{item.name}</h3><span>{item.kind === 'film' ? '单片' : '演员'} · {item.refreshing ? '正在检查' : item.paused ? '已暂停' : resultLabels[item.last_result]}</span></div>
      <div className="actions"><Button disabled={change.isPending} onClick={() => change.mutate('toggle')}>{item.paused ? '恢复' : '暂停'}</Button>
        <Button disabled={change.isPending} onClick={() => setConfirm(true)}>取消订阅</Button></div>
    </div>
    {item.last_checked_at && <p>最近检查 {new Date(item.last_checked_at).toLocaleString('zh-CN', { hour12: false })}{source && <> · <a target="_blank" rel="noreferrer" href={source}>来源资料 ↗</a></>}</p>}
    {!item.last_checked_at && source && <a target="_blank" rel="noreferrer" href={source}>来源资料 ↗</a>}
    {item.last_error && <p role="alert" className="error-text">{item.last_error}</p>}
    {change.isError && <p role="alert" className="error-text">{errorMessage(change.error)}</p>}
    <div className="subscription-results">
      <section><h4>待入库 <small>{waiting.length}</small></h4>{waiting.length ? <div className="poster-grid poster-row">{waiting.map(film => <CatalogCard key={film.code} item={film} organize />)}</div>
        : item.kind === 'film' && !owned.length ? <Link className="button" to={`/organize?${new URLSearchParams({ code: item.value })}`}>手动整理 {item.value}</Link> : <p>暂无待入库影片。</p>}</section>
      <section><h4>已入库 <small>{owned.length}</small></h4>{owned.length ? <div className="poster-grid poster-row">{owned.map(film => <CatalogCard key={film.code} item={film} />)}</div> : <p>暂无匹配的馆藏。</p>}</section>
    </div>
    {confirm && <Modal title="取消订阅？" onClose={() => setConfirm(false)}><p>停止跟踪 {item.name} 的入库与更新。</p>
      <div className="actions"><Button onClick={() => setConfirm(false)}>返回</Button><Button className="primary" onClick={() => { setConfirm(false); change.mutate('remove'); }}>确认取消订阅</Button></div>
    </Modal>}
  </section>;
}

export default function Subscriptions() {
  const cache = useQueryClient();
  const query = useApi<SubscriptionList>(endpoint, value => value?.refreshing ? 2500 : false);
  const refresh = () => cache.invalidateQueries({ predicate: query => query.queryKey[0] === endpoint });
  const trigger = useMutation({ mutationFn: () => post<{ refreshing: boolean }>(`${endpoint}/refresh`), onSuccess: refresh });
  const updating = trigger.isPending || query.data?.refreshing;
  return <>
    <div className="section-heading subscription-heading">
      <div><h2>订阅管理</h2><p>单片或演员订阅会定期检查待入库影片；刷新会立即提交全部启用订阅。</p></div>
      <Button onClick={() => trigger.mutate()} disabled={updating || !query.data?.items.some(item => !item.paused)}>
        <RefreshCw size={16} aria-hidden />{updating ? '正在刷新…' : '刷新订阅'}</Button>
    </div>
    {trigger.isError && <p role="alert" className="error-text">{errorMessage(trigger.error)}</p>}
    {query.isError ? <Failure title="订阅加载失败" error={query.error} retry={query.refetch} /> : !query.data ? <State title="正在读取订阅" mode="loading" /> : <>
      <SubscribeForm refresh={refresh} />
      {query.data.items.length ? <div className="subscriptions-list">{query.data.items.map(item => <SubscriptionItem key={item.id} item={item} refresh={refresh} />)}</div>
        : <State title="暂无订阅" detail="添加单片或演员以跟踪入库。" />}
    </>}
  </>;
}
