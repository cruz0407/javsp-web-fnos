import { Link } from 'react-router-dom';
import { Header } from '../ui';
import { VideoCompatibilityPanel } from '../features/compatibility/VideoCompatibility';

export default function Compatibility({ admin }: { admin: boolean }) {
  return <div className="compatibility-page">
    <Header title="播放兼容性"
      description="检测已索引视频是否同时缺少 ctts 且有 B 帧（飞牛影视等直连播放可能抽搐），并列出高风险视频清单。">
      <Link className="button" to="/library">返回影片库</Link>
    </Header>
    <VideoCompatibilityPanel admin={admin} />
  </div>;
}
