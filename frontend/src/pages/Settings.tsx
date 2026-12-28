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
        <p><strong>飞牛单机个人自用版：</strong>在 fnOS 宿主 root 执行一次 <code>sh deploy/fnos-personal/install.sh</code>，安装独立宿主更新助手，然后单独打开脚本输出的局域网 HTTPS 地址（默认 <code>https://NAS局域网IP:8443</code>，自签证书首次访问需确认）。安装时显示的独立管理员密码只显示一次，不是 JavSP 账号密码。</p>
        <p>本页只说明入口，不显示连接状态、不保存或传递管理员密码，也不向 JavSP 容器授予 Docker socket、宿主目录或升级权限。未安装时更新入口不可用；请按 <code>docs/inapp-update.md</code> 的飞牛个人版步骤安装和上传固定版本发布包。</p>
        <p>企业/严格模式仍默认关闭：需独立 HTTPS 书签、发布公钥、冻结/快照/恢复钩子并完成验收后，由管理员单独提供更新页。请核对域名与证书，在独立管理站点重新登录，不要在此输入管理密钥。</p>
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
