import { Presets } from '../features/presets/Presets';

export default function PresetsPage({ canManage = false }: { canManage?: boolean }) {
  return <Presets canManage={canManage} />;
}
