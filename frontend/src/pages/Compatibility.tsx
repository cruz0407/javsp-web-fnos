import { Link, Navigate, useLocation } from 'react-router-dom';
import { Header } from '../ui';
import { VideoCompatibilityPanel } from '../features/compatibility/VideoCompatibility';

export default function Compatibility({ admin }: { admin: boolean }) {
  const location = useLocation();
  // Administrators get the merged conversion & repair workspace; the old
  // route keeps working (query params such as ?film= are preserved).
  if (admin) return <Navigate replace to={`/repairs${location.search}`} />;
  return <div className="compatibility-page">
    <Header title="播放兼容性"
      description="只读清单：只展示「缺少 ctts + B 帧」的高风险影片，附封面、片名与风险说明；修复与重新扫描仅管理员可用。">
      <Link className="button" to="/library">返回影片库</Link>
    </Header>
    <VideoCompatibilityPanel admin={false} />
  </div>;
}
