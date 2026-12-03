import { useEffect } from 'react';
import { Link, useSearchParams } from 'react-router-dom';
import type { User } from '../types';
import { Header, State } from '../ui';
import { DownloadSettings } from '../features/downloads/Settings';
import { Accounts } from '../features/settings/Accounts';
import { AiSettings } from '../features/settings/Ai';
import { Maintenance } from '../features/settings/Maintenance';
import { CookieCloud, MediaServers } from '../features/settings/Media';
import '../features/settings/migration.css';

const sections = [
  ['media', '媒体连接'], ['downloads', '下载联动'], ['ai', 'AI 接入'], ['account', '账号管理'], ['maintenance', '维护'],
] as const;

export default function Settings({ user }: { user: User }) {
  const [params] = useSearchParams();
  const tab = sections.find(([id]) => id === params.get('tab'))?.[0] ?? 'media';
  const section = params.get('section');
  const canManage = user.role === 'admin';
  useEffect(() => {
    if (canManage && tab === 'downloads' && section === 'policy') document.getElementById('download-policy')?.scrollIntoView({ block: 'start' });
  }, [canManage, tab, section]);
  return <div className="migration-page"><Header title="系统设置" description="管理连接、账号和软件更新。" />
    {canManage ? <>
      <nav className="migration-tabs" aria-label="设置分类">{sections.map(([id, label]) => <Link key={id} className="button" to={`/settings?tab=${id}`} aria-current={id === tab ? 'page' : undefined}>{label}</Link>)}</nav>
      {tab === 'media' && <><MediaServers /><CookieCloud /></>}
      {tab === 'downloads' && <DownloadSettings />}
      {tab === 'ai' && <AiSettings />}
      {tab === 'account' && <Accounts username={user.username} />}
      {tab === 'maintenance' && <Maintenance />}
    </> : <State title="权限不足" detail="只有管理员可以访问系统设置。" />}
  </div>;
}
