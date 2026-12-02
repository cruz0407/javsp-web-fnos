import { useState } from 'react';
import { ImagePlus } from 'lucide-react';
import { Button, Header, State } from '../ui';

export default function ImageSearch() {
  const [name, setName] = useState<string>();
  return <>
    <Header title="图搜" />
    <section className="panel"><div className="section-heading"><h2>图片查询</h2><span className="chip warning">未接通</span></div>
      <p>当前没有图片索引服务。选择的图片只保留在浏览器中。</p>
      <label className="file-input"><ImagePlus size={20} aria-hidden />选择图片<input type="file" accept="image/*" onChange={event => setName(event.target.files?.[0]?.name)} /></label>
      <p role="status">{name ? `已选择 ${name}，未上传。` : '未选择图片'}</p><Button className="primary" disabled>开始图搜</Button>
    </section>
    <State title="查询结果不可用" mode="offline" />
  </>;
}
