import { ArrowLeft } from 'lucide-react';
import { Link } from 'react-router-dom';
import { Header } from '../ui';
import { Presets } from '../features/presets/Presets';

export default function PresetsPage({ canManage = false }: { canManage?: boolean }) {
  return <>
    <Header title="刮削预设" description="逐项编辑扫描、网络、爬虫、整理和翻译设置；保存后立即用于新建检查与定时同步。">
      <Link className="button" to="/scrape"><ArrowLeft size={16} aria-hidden />返回工作台</Link>
    </Header>
    <Presets canManage={canManage} />
  </>;
}
