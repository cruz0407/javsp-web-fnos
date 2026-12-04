import { State } from '../ui';
import { Crawlers } from '../features/presets/Crawlers';

export default function SourcesPage({ canManage = false }: { canManage?: boolean }) {
  return canManage ? <Crawlers canManage /> : <State title="权限不足" detail="只有管理员可以维护资料来源。" />;
}
