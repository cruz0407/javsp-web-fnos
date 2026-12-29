import { useSearchParams } from 'react-router-dom';
import { Button, Header } from '../ui';
import Rankings from './Explore';
import Subscriptions from './Subscriptions';

const tabs = [['rankings', '排行榜'], ['subscriptions', '订阅']] as const;
type Tab = typeof tabs[number][0];

export default function Discover() {
  const [params, setParams] = useSearchParams();
  const tab: Tab = params.get('tab') === 'subscriptions' ? 'subscriptions' : 'rankings';
  function select(value: Tab) {
    if (value === tab) return;
    setParams(current => {
      const next = new URLSearchParams(current);
      next.set('tab', value);
      return next;
    });
  }
  return <>
    <Header title="发现" description="按来源和周期查看榜单，或通过订阅跟踪入库进度。" />
    <div className="segments discovery-tabs" role="group" aria-label="发现页面">
      {tabs.map(([value, name]) => <Button key={value} aria-pressed={value === tab} onClick={() => select(value)}>{name}</Button>)}
    </div>
    {tab === 'rankings' ? <Rankings /> : <Subscriptions />}
  </>;
}
