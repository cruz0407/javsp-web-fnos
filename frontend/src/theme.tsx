import { useEffect, useSyncExternalStore } from 'react';
import { Moon, Sun } from 'lucide-react';

/**
 * Light/dark appearance for the Lumen Glass theme.
 *
 * Order of precedence: an explicit choice stored in localStorage wins, otherwise
 * the system `prefers-color-scheme` decides. The resolved appearance is written
 * to `document.documentElement.dataset.theme` so CSS can select it without a
 * reload; `javsp_web/web/next.html` runs the same resolution inline before the
 * first paint so a saved theme never flashes back to the other appearance.
 */
export const themeStorageKey = 'javsp-theme';
export type Theme = 'light' | 'dark';

const media = typeof window !== 'undefined' && typeof window.matchMedia === 'function'
  ? window.matchMedia('(prefers-color-scheme: dark)')
  : undefined;

function stored(): Theme | null {
  try {
    const value = localStorage.getItem(themeStorageKey);
    return value === 'light' || value === 'dark' ? value : null;
  } catch { return null; }
}

function systemTheme(): Theme {
  return media?.matches ? 'dark' : 'light';
}

let preference: Theme | null = stored();
let theme: Theme = preference ?? systemTheme();
const listeners = new Set<() => void>();

function paint() {
  document.documentElement.dataset.theme = theme;
}

function emit() {
  listeners.forEach(listener => listener());
}

function subscribe(listener: () => void) {
  listeners.add(listener);
  return () => { listeners.delete(listener); };
}

function set(next: Theme) {
  if (next === theme && preference === next) return;
  preference = next;
  theme = next;
  try { localStorage.setItem(themeStorageKey, next); } catch { /* private storage */ }
  paint();
  emit();
}

if (typeof document !== 'undefined') paint();

export function useTheme() {
  const value = useSyncExternalStore(subscribe, () => theme, () => theme);
  useEffect(() => {
    // Keep tabs in sync when the preference changes elsewhere.
    function sync(event: StorageEvent) {
      if (event.key !== themeStorageKey) return;
      const next = event.newValue === 'light' || event.newValue === 'dark' ? event.newValue : null;
      preference = next;
      const resolved = next ?? systemTheme();
      if (resolved === theme) return;
      theme = resolved;
      paint();
      emit();
    }
    // Follow the system appearance until the user picks one explicitly.
    function systemChanged() {
      if (preference) return;
      const next = systemTheme();
      if (next === theme) return;
      theme = next;
      paint();
      emit();
    }
    window.addEventListener('storage', sync);
    media?.addEventListener('change', systemChanged);
    return () => {
      window.removeEventListener('storage', sync);
      media?.removeEventListener('change', systemChanged);
    };
  }, []);
  return [value, set] as const;
}

export function ThemeToggle({ compact = false }: { compact?: boolean }) {
  const [value, setValue] = useTheme();
  const dark = value === 'dark';
  const Icon = dark ? Moon : Sun;
  return <button type="button" className={compact ? 'theme-toggle compact' : 'theme-toggle'}
    role="switch" aria-checked={dark} aria-label="深色模式" title="切换浅色 / 深色外观"
    onClick={() => setValue(dark ? 'light' : 'dark')}>
    <span className="theme-toggle-track" aria-hidden="true">
      <span className="theme-toggle-thumb"><Icon size={10} aria-hidden /></span>
    </span>
    <span className="theme-toggle-label">{dark ? '深色' : '浅色'}</span>
  </button>;
}
