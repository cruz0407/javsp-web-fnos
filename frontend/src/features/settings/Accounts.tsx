import { useState } from 'react';
import { request } from '../../api';
import { useApi } from '../../query';
import type { User } from '../../types';
import { Button, Modal, State } from '../../ui';
import { Confirm, dateTime, formAction, put, QueryContent, segment, text, useCommand } from './controls';

const path = '/api/users';
type Account = User & { created_at?: string };

function UserEditor({ account, close, refresh, self }: { account: Account | null; close: () => void; refresh: () => Promise<unknown>; self: boolean }) {
  const command = useCommand();
  const [pending, confirm] = useState<() => Promise<void>>();
  return <Modal title={account ? '编辑用户' : '添加用户'} onClose={() => { if (!command.busy) close(); }}>
    <form className="migration-form" onSubmit={event => formAction(event, data => {
      const username = text(data, 'username').trim();
      const password = text(data, 'password');
      const password_confirm = text(data, 'password_confirm');
      const role = text(data, 'role');
      const body = { username, password: password || null, password_confirm: password_confirm || null, role };
      const run = async () => {
        if (!username) throw new Error('请输入用户名');
        if (password !== password_confirm) throw new Error('两次输入的新密码不一致');
        await (account ? put(`${path}/${segment(account.username)}`, body) : request(path, { method: 'POST', data: body }));
        await refresh(); close();
      };
      if (self && account && (account.username !== username || account.role !== role)) confirm(() => run);
      else void command.run(run);
    })}>
      <label>用户名<input name="username" required maxLength={64} defaultValue={account?.username} autoFocus /></label>
      <label>新密码<input name="password" type="password" maxLength={256} autoComplete="new-password" required={!account} placeholder={account ? '留空保留密码' : undefined} /></label>
      <label>确认新密码<input name="password_confirm" type="password" maxLength={256} autoComplete="new-password" required={!account} /></label>
      <label>角色<select name="role" defaultValue={account?.role ?? 'operator'}><option value="operator">操作员</option><option value="admin">管理员</option></select></label>
      {command.feedback}
      {pending ? <><p className="notice">修改当前账号的用户名或角色后，可能需要重新登录。</p><div className="actions">
        <Button onClick={() => confirm(undefined)} disabled={command.busy}>返回编辑</Button><Button className="primary" disabled={command.busy} onClick={() => void command.run(pending)}>确认修改当前账号</Button>
      </div></> : <div className="actions"><Button onClick={close} disabled={command.busy}>取消</Button><Button type="submit" className="primary" disabled={command.busy}>保存用户</Button></div>}
    </form>
  </Modal>;
}

export function Accounts({ username }: { username: string }) {
  const users = useApi<Account[]>(path);
  const [editor, edit] = useState<Account | null>();
  const [remove, setRemove] = useState<Account>();
  return <section className="panel"><div className="section-heading"><h2>用户管理</h2><Button disabled={!users.data || users.isError} onClick={() => edit(null)}>添加用户</Button></div>
    <QueryContent query={users} title="用户列表">{items => items.length ? items.map(account => <article className="migration-item" key={account.username}>
      <div><strong>{account.username}</strong><p>{account.role === 'admin' ? '管理员' : '操作员'}{account.username === username ? ' · 当前账号' : ''} · 创建于 {dateTime(account.created_at)}</p></div>
      <div className="actions"><Button onClick={() => edit(account)}>编辑 {account.username}</Button>
        {account.username !== username && <Button onClick={() => setRemove(account)}>删除 {account.username}</Button>}</div>
    </article>) : <State title="暂无用户" />}</QueryContent>
    {editor !== undefined && <UserEditor account={editor} self={editor?.username === username} close={() => edit(undefined)} refresh={users.refetch} />}
    {remove && <Confirm title="删除用户" detail={`撤销“${remove.username}”的账号访问权限。`} label="确认删除用户" onClose={() => setRemove(undefined)} action={async () => {
      await request(`${path}/${segment(remove.username)}`, { method: 'DELETE' }); await users.refetch();
    }} />}
  </section>;
}
