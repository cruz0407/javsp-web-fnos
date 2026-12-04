import { useEffect, useSyncExternalStore } from 'react';
import { Eye, EyeOff } from 'lucide-react';

// Shared with the classic UI so both surfaces keep one preference.
export const privacyStorageKey = 'javsp-web.privacy-mode';
let enabled = read();
const listeners = new Set<() => void>();

function read() {
  try { return localStorage.getItem(privacyStorageKey) === '1'; } catch { return false; }
}

function paint() {
  document.documentElement.dataset.privacyMode = enabled ? '1' : '0';
}

function emit() {
  listeners.forEach(listener => listener());
}

function subscribe(listener: () => void) {
  listeners.add(listener);
  return () => { listeners.delete(listener); };
}

function set(next: boolean) {
  if (next === enabled) return;
  enabled = next;
  try { localStorage.setItem(privacyStorageKey, next ? '1' : '0'); } catch { /* private storage */ }
  paint();
  emit();
}

if (typeof document !== 'undefined') paint();

export function usePrivacyMode() {
  const value = useSyncExternalStore(subscribe, () => enabled, () => enabled);
  useEffect(() => {
    // Keep tabs and the classic UI in sync when the preference changes elsewhere.
    function sync(event: StorageEvent) {
      if (event.key !== privacyStorageKey) return;
      const next = event.newValue === '1';
      if (next === enabled) return;
      enabled = next;
      paint();
      emit();
    }
    window.addEventListener('storage', sync);
    return () => { window.removeEventListener('storage', sync); };
  }, []);
  return [value, set] as const;
}

export function PrivacyToggle({ compact = false }: { compact?: boolean }) {
  const [value, setValue] = usePrivacyMode();
  const Icon = value ? EyeOff : Eye;
  return <label className={compact ? 'privacy-toggle compact' : 'privacy-toggle'} title="模糊封面与剧照">
    <input type="checkbox" role="switch" checked={value} onChange={event => setValue(event.target.checked)} />
    <Icon size={16} aria-hidden />
    <span className={compact ? 'sr-only' : undefined}>隐私模式</span>
  </label>;
}
