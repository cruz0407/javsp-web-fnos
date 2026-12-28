import { Link, Navigate, useSearchParams } from 'react-router-dom';
import type { User } from '../types';
import { Header, State } from '../ui';
import { Accounts } from '../features/settings/Accounts';
import { CookieCloud, MediaServers } from '../features/settings/Media';
import { Plugins } from '../features/settings/Plugins';
import { CollectionRules } from '../features/settings/CollectionRules';
import { FfmpegProcessing } from '../features/settings/Ffmpeg';
import { ImageSearchSettings } from '../features/settings/ImageSearch';
import { MemoryMonitorSettings } from '../features/settings/MemoryMonitor';
import '../features/settings/migration.css';

const sections = [
  ['media', '媒体连接'], ['collection', '合集判定'], ['ffmpeg', 'FFmpeg 视频处理'],
  ['image-search', '以图搜片'], ['memory-monitor', '内存监控'], ['account', '账号管理'], ['plugins', '插件管理'],
  ['system-update', '系统更新'],
] as const;

function sectionTab(section: string | null): string {
  return sections.find(([id]) => id === section)?.[0] ?? 'media';
}

export default function Settings({ user }: { user: User }) {
  const [params] = useSearchParams();
  const legacy = params.get('tab');
  const section = params.get('section');
  const legacyMaintenance = legacy === 'maintenance';
  const tab = sections.find(([id]) => id === legacy)?.[0] ?? sectionTab(section);
  const canManage = user.role === 'admin';
  if (legacy === 'downloads') {
    const search = new URLSearchParams({ tab: 'settings' });
    if (section) search.set('section', section);
    return <Navigate replace to={`/downloads?${search}`} />;
  }
  if (legacy === 'ai') return <Navigate replace to="/ai-scrape?section=ai-access" />;
  return <div className="migration-page"><Header title="系统设置" description="管理媒体连接、合集判定、FFmpeg 解码、以图搜片、内存监控、账号与已挂载插件；下载联动和 AI 接入已迁到对应工作台。" />
    {canManage ? <>
      <nav className="migration-tabs" aria-label="设置分类">{sections.map(([id, label]) => <Link key={id} className="button" to={`/settings?tab=${id}`} aria-current={!legacyMaintenance && id === tab ? 'page' : undefined}>{label}</Link>)}</nav>
      {legacyMaintenance && <section className="panel" role="status"><h2>维护页已移除</h2>
        <p>新版系统设置不再提供软件更新和配置文件编辑。请通过镜像或安装包更新流程升级；全局 <code>config.yml</code> 请直接编辑数据目录中的文件。</p>
      </section>}
      {!legacyMaintenance && tab === 'system-update' && <section className="panel">
        <h2>独立更新管理</h2>
        <p>一键更新默认关闭。站点管理员安装宿主服务并完成签名、快照与恢复验收后，请从管理员单独提供的 HTTPS 书签进入更新页。</p>
        <p>请核对域名与证书，在独立管理站点重新登录。不要在此输入管理密钥。更新期间业务会短暂停机，进度与恢复结果请在管理页查询。</p>
      </section>}
      {!legacyMaintenance && tab === 'media' && <><MediaServers /><CookieCloud /></>}
      {!legacyMaintenance && tab === 'collection' && <CollectionRules />}
      {!legacyMaintenance && tab === 'ffmpeg' && <FfmpegProcessing />}
      {!legacyMaintenance && tab === 'image-search' && <ImageSearchSettings />}
      {!legacyMaintenance && tab === 'memory-monitor' && <MemoryMonitorSettings />}
      {!legacyMaintenance && tab === 'account' && <Accounts username={user.username} />}
      {!legacyMaintenance && tab === 'plugins' && <Plugins />}
    </> : <State title="权限不足" detail="只有管理员可以访问系统设置。" />}
  </div>;
}
