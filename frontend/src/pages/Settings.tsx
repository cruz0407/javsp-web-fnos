import { useRef, useState } from 'react';
import { Activity, ChevronDown, Film, Image, Layers, Plug, Puzzle, RefreshCw, Users } from 'lucide-react';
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
import { SystemUpdate } from '../features/settings/SystemUpdate';
import '../features/settings/migration.css';

const sections = [
  ['media', '媒体连接', Plug], ['collection', '合集判定', Layers], ['ffmpeg', 'FFmpeg 视频处理', Film],
  ['image-search', '以图搜片', Image], ['memory-monitor', '内存监控', Activity], ['account', '账号管理', Users],
  ['plugins', '插件管理', Puzzle], ['system-update', '系统更新', RefreshCw],
] as const;

function sectionTab(section: string | null): string {
  return sections.find(([id]) => id === section)?.[0] ?? 'media';
}

function SettingsIndex({ current }: { current: string }) {
  const [expanded, setExpanded] = useState(false);
  const toggle = useRef<HTMLButtonElement>(null);
  function collapse() {
    if (!toggle.current?.offsetWidth) return;
    setExpanded(false);
    toggle.current.focus();
  }
  return <div className="settings-index" onKeyDown={event => {
    if (expanded && event.key === 'Escape') collapse();
  }}>
    <button ref={toggle} className="button settings-toggle" type="button" aria-expanded={expanded}
      aria-controls="settings-links" onClick={() => setExpanded(!expanded)}>
      设置分类 <strong>{sections.find(([id]) => id === current)?.[1] ?? '维护'}</strong><ChevronDown aria-hidden />
    </button>
    <nav id="settings-links" className="migration-tabs settings-tabs" aria-label="设置分类">
      {sections.map(([id, label, Icon]) =>
        <Link key={id} className="button" to={`/settings?tab=${id}`} aria-current={id === current ? 'page' : undefined}
          onClick={event => {
            if (!event.ctrlKey && !event.metaKey && !event.shiftKey && !event.altKey) collapse();
          }}>
          <Icon aria-hidden />{label}
        </Link>)}
    </nav>
  </div>;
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
  return <div className="migration-page"><Header title="系统设置" description="下载联动请前往「下载管理」，模型接入请前往「AI 助手」。" />
    <div className={canManage ? 'settings-layout' : undefined}>
    {canManage ? <>
      <SettingsIndex current={legacyMaintenance ? 'maintenance' : tab} />
      <div className="settings-content">
      {legacyMaintenance && <section className="panel" role="status"><h2>维护页已移除</h2>
        <p>新版系统设置不再提供软件更新和配置文件编辑。请通过镜像或安装包更新流程升级；全局 <code>config.yml</code> 请直接编辑数据目录中的文件。</p>
      </section>}
      {!legacyMaintenance && tab === 'system-update' && <SystemUpdate />}
      {!legacyMaintenance && tab === 'media' && <><MediaServers /><CookieCloud /></>}
      {!legacyMaintenance && tab === 'collection' && <CollectionRules />}
      {!legacyMaintenance && tab === 'ffmpeg' && <FfmpegProcessing />}
      {!legacyMaintenance && tab === 'image-search' && <ImageSearchSettings />}
      {!legacyMaintenance && tab === 'memory-monitor' && <MemoryMonitorSettings />}
      {!legacyMaintenance && tab === 'account' && <Accounts username={user.username} />}
      {!legacyMaintenance && tab === 'plugins' && <Plugins />}
      </div>
    </> : <State title="权限不足" detail="只有管理员可以访问系统设置。" />}
    </div>
  </div>;
}
