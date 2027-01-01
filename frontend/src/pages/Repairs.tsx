import { useSearchParams, Link } from 'react-router-dom';
import { Header, State } from '../ui';
import { VideoCompatibilityPanel } from '../features/compatibility/VideoCompatibility';
import { RepairCenter } from '../features/repair/RepairCenter';

export default function Repairs({ admin }: { admin: boolean }) {
  const [params] = useSearchParams();
  const focusFilmId = params.get('film') || undefined;
  if (!admin) {
    return <div className="repair-page">
      <Header title="转换与修复" description="转换与修复中心仅管理员可用；普通用户可查看只读播放兼容性清单。" />
      <State mode="error" title="需要管理员权限" detail="转换与修复中心仅管理员可用；普通用户不会请求修复任务数据。">
        <Link className="button" to="/compatibility">查看只读播放兼容性清单</Link>
        <Link className="button" to="/library">返回影片库</Link>
      </State>
    </div>;
  }
  return <div className="repair-page repair-workspace">
    <Header title="转换与修复"
      description="挑选高风险影片做无损时间戳重建；预检、二次确认、快速校验并备份后替换原片，保留备份供恢复。" />
    <RepairCenter admin compatSlot={<VideoCompatibilityPanel admin focusFilmId={focusFilmId} />} />
  </div>;
}
