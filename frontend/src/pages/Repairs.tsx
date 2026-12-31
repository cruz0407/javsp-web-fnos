import { Link } from 'react-router-dom';
import { Header } from '../ui';
import { RepairCenter } from '../features/repair/RepairCenter';

export default function Repairs({ admin }: { admin: boolean }) {
  return <div className="repair-page">
    <Header title="转换与修复" description="管理员专属：对缺少 ctts 且含 B 帧的高风险视频做无损显示时间戳重建；全片复验、缓存刷新后按策略处理临时原片备份。默认关闭、低优先级、单并发，不自动转码。">
      <Link className="button" to="/compatibility">播放兼容性清单</Link>
      <Link className="button" to="/library">返回影片库</Link>
    </Header>
    <RepairCenter admin={admin} />
  </div>;
}
