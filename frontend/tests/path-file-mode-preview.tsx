import { useState } from 'react';
import { createRoot } from 'react-dom/client';
import { QueryClient, QueryClientProvider } from '@tanstack/react-query';
import { PathBrowser } from '../src/organize/PathBrowser';
import type { BrowserKind } from '../src/organize/path-browser';
import '../src/style.css';

function App() {
  const [kind, setKind] = useState<BrowserKind>('file');
  const [open, setOpen] = useState(true);
  const [revision, setRevision] = useState(0);
  const [chosen, setChosen] = useState('');
  function switchMode(next: BrowserKind) { setKind(next); setOpen(true); setRevision(value => value + 1); }
  return <main>
    <div className="actions">
      <button onClick={() => switchMode('file')}>视频文件模式</button>
      <button onClick={() => switchMode('directory')}>文件夹模式</button>
    </div>
    <p id="chosen">{chosen}</p>
    {open && <PathBrowser key={`${kind}-${revision}`} docker kind={kind} close={() => setOpen(false)}
      choose={value => { setChosen(value); setOpen(false); }} />}
    {!open && <button onClick={() => setOpen(true)}>重新打开</button>}
  </main>;
}

const client = new QueryClient();
createRoot(document.getElementById('root')!).render(<QueryClientProvider client={client}><App /></QueryClientProvider>);
