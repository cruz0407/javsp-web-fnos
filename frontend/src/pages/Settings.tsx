import { useEffect } from 'react';
import { Link, useSearchParams } from 'react-router-dom';
import type { User } from '../types';
import { Header, State } from '../ui';
import { DownloadSettings } from '../features/downloads/Settings';
import { Accounts } from '../features/settings/Accounts';
import { AiSettings } from '../features/settings/Ai';
import { CookieCloud, MediaServers } from '../features/settings/Media';
import '../features/settings/migration.css';

const sections = [
  ['media', '媒体连接'], ['downloads', '下载联动'], ['ai', 'AI 接入'], ['account', '账号管理'],
] as const;

export default function Settings({ user }: { user: User }) {
  const [params] = useSearchParams();
  const legacyMaintenance = params.get('tab') === 'maintenance';
  const tab = sections.find(([id]) => id === params.get('tab'))?.[0] ?? 'media';
  const section = params.get('section');
  const canManage = user.role === 'admin';
  useEffect(() => {
    if (canManage && tab === 'downloads' && section === 'policy') document.getElementById('download-policy')?.scrollIntoView({ block: 'start' });
  }, [canManage, tab, section]);
  return <div className="migration-page"><Header title="系统设置" description="管理媒体连接、下载联动、AI 接入和账号。" />
    {canManage ? <>
      <nav className="migration-tabs" aria-label="设置分类">{sections.map(([id, label]) => <Link key={id} className="button" to={`/settings?tab=${id}`} aria-current={!legacyMaintenance && id === tab ? 'page' : undefined}>{label}</Link>)}</nav>
      {legacyMaintenance && <section className="panel" role="status"><h2>维护页已移除</h2>
        <p>新版系统设置不再提供软件更新和配置文件编辑。软件更新保留在经典版“系统设置”；全局 <code>config.yml</code> 请直接编辑数据目录中的文件。</p>
        <a className="button primary" href="/classic#settings">打开经典版系统设置</a>
      </section>}
      {!legacyMaintenance && tab === 'media' && <><MediaServers /><CookieCloud /></>}
      {!legacyMaintenance && tab === 'downloads' && <DownloadSettings />}
      {!legacyMaintenance && tab === 'ai' && <AiSettings />}
      {!legacyMaintenance && tab === 'account' && <Accounts username={user.username} />}
    </> : <State title="权限不足" detail="只有管理员可以访问系统设置。" />}
  </div>;
}
