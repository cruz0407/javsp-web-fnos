import { ArrowLeft } from 'lucide-react';
import { Link } from 'react-router-dom';
import { Header, State } from '../ui';
import { Crawlers } from '../features/presets/Crawlers';

export default function SourcesPage({ canManage = false }: { canManage?: boolean }) {
  return <>
    <Header title="资料来源" description="维护内置与自定义爬虫；实际启用哪些来源由刮削预设决定。">
      <Link className="button" to="/scrape"><ArrowLeft size={16} aria-hidden />返回工作台</Link>
    </Header>
    {canManage ? <Crawlers canManage /> : <State title="权限不足" detail="只有管理员可以维护资料来源。" />}
  </>;
}
