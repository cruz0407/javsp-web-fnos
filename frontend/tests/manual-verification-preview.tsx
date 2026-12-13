import { createRoot } from 'react-dom/client';
import { QueryClient, QueryClientProvider } from '@tanstack/react-query';
import { ManualVerificationCenter } from '../src/features/manual-verification/ManualVerificationCenter';
import { ManualVerificationButton } from '../src/features/manual-verification/ManualVerificationButton';
import type { User } from '../src/types';
import '../src/style.css';

const role = new URLSearchParams(location.search).get('role') === 'operator' ? 'operator' : 'admin';
const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
client.setQueryData<User>(['session'], { username: role, display_name: role, role });

createRoot(document.getElementById('app')!).render(<QueryClientProvider client={client}>
  <main id="main-content" style={{ padding: 24, display: 'grid', gap: 16 }}>
    <header style={{ display: 'flex', alignItems: 'center', gap: 10, minHeight: 44 }}>
      <strong>顶栏</strong>
      <ManualVerificationCenter />
      <ManualVerificationButton scope="task-a" label="刮削来源 JavDB" />
    </header>
    <section style={{ minHeight: 320, border: '1px dashed #454040', borderRadius: 12, padding: 18 }}>
      <h1 style={{ fontSize: 22 }}>来源页面占位</h1>
      <p>用于验证 C/D 的自包含入口与面板打开行为。</p>
    </section>
  </main>
</QueryClientProvider>);