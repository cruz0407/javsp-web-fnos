import { createRoot } from 'react-dom/client';
import { QueryClient, QueryClientProvider } from '@tanstack/react-query';
import { ManualVerificationCenter } from '../src/features/manual-verification/ManualVerificationCenter';
import { ManualVerificationPanel } from '../src/features/task/ManualVerification';
import type { Task, User } from '../src/types';
import '../src/style.css';

const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
client.setQueryData<User>(['session'], { username: 'preview', display_name: 'preview', role: 'admin' });
const task = {
  id: 'task-preview', task_type: 'scrape', status: 'running', title: '桌面共享样本',
  manual_verification: { supported: true, enabled: true, timeout: 180 },
} as unknown as Task;

createRoot(document.getElementById('app')!).render(<QueryClientProvider client={client}>
  <main id="main-content" style={{ padding: 24, display: 'grid', gap: 16 }}>
    <header style={{ display: 'flex', alignItems: 'center', gap: 10, minHeight: 44 }}>
      <strong>顶栏</strong>
      <ManualVerificationCenter />
    </header>
    <section style={{ minHeight: 220, border: '1px dashed #454040', borderRadius: 12, padding: 18 }}>
      <h1 style={{ fontSize: 22 }}>任务页面占位</h1>
      <ManualVerificationPanel task={task} refresh={() => undefined} />
    </section>
  </main>
</QueryClientProvider>);
