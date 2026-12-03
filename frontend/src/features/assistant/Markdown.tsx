import { useState } from 'react';
import type { ReactNode } from 'react';
import { httpLink } from '../../api';
import { Button } from '../../ui';

function inline(source: string): ReactNode[] {
  const nodes: ReactNode[] = [];
  let offset = 0;
  for (const match of source.matchAll(/`([^`\n]+)`|\*\*([^*\n]+)\*\*|\[([^\]\n]+)\]\(([^\s)]+)\)/g)) {
    const start = match.index;
    if (start > offset) nodes.push(source.slice(offset, start));
    const [token, code, bold, label, destination] = match;
    if (code) nodes.push(<code key={start}>{code}</code>);
    else if (bold) nodes.push(<strong key={start}>{bold}</strong>);
    else {
      const href = httpLink(destination);
      nodes.push(href ? <a key={start} href={href} target="_blank" rel="noopener noreferrer">{label}</a> : <span key={start}>{label}</span>);
    }
    offset = start + token.length;
  }
  if (offset < source.length) nodes.push(source.slice(offset));
  return nodes;
}

function CodeBlock({ language, value }: { language: string; value: string }) {
  const [label, setLabel] = useState('复制代码');
  return <div className="ai-code-block"><div className="ai-code-heading"><span>{language || '代码'}</span><Button onClick={async () => {
    try { await navigator.clipboard.writeText(value); setLabel('已复制'); }
    catch { setLabel('请选中代码复制'); }
  }}>{label}</Button></div><pre><code>{value}</code></pre></div>;
}

const headings = ['h3', 'h4', 'h5', 'h6'] as const;
const ordered = /^\s*\d+\.\s+(.+)$/;
const unordered = /^\s*[-*+]\s+(.+)$/;

export function AssistantMarkdown({ value }: { value: string }) {
  const lines = value.replace(/\r\n/g, '\n').split('\n');
  const blocks: ReactNode[] = [];
  for (let index = 0; index < lines.length; index += 1) {
    const line = lines[index];
    if (!line.trim()) continue;
    const start = index;
    const fence = /^\s*```(.*)$/.exec(line);
    if (fence) {
      const codeStart = index + 1;
      index = codeStart;
      while (index < lines.length && !/^\s*```/.test(lines[index])) index += 1;
      blocks.push(<CodeBlock key={start} language={fence[1].trim()} value={lines.slice(codeStart, index).join('\n')} />);
      continue;
    }
    const heading = /^(#{1,6})\s+(.+)$/.exec(line);
    if (heading) {
      const Tag = headings[Math.min(heading[1].length - 1, headings.length - 1)];
      blocks.push(<Tag key={start}>{inline(heading[2])}</Tag>);
      continue;
    }
    const list = ordered.test(line) ? ordered : unordered.test(line) ? unordered : undefined;
    if (list) {
      const Tag = list === ordered ? 'ol' : 'ul';
      const items: ReactNode[] = [];
      for (; index < lines.length; index += 1) {
        const item = list.exec(lines[index]);
        if (!item) break;
        items.push(<li key={index}>{inline(item[1])}</li>);
      }
      index -= 1;
      blocks.push(<Tag key={start}>{items}</Tag>);
      continue;
    }
    const quote = /^>\s?(.*)$/.exec(line);
    blocks.push(quote ? <blockquote key={start}>{inline(quote[1])}</blockquote> : <p key={start}>{inline(line)}</p>);
  }
  return <div className="ai-markdown">{blocks}</div>;
}
