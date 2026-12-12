/** One table drives the scrape nav, its active tab, deep-link gating and redirect targets. */
export type ScrapeTab = {
  key: 'workspace' | 'health' | 'presets' | 'crawlers' | 'automation';
  path: string;
  tab?: string;
  label: string;
  content: 'workspace' | 'health' | 'link';
  admin?: boolean;
  nav?: boolean;
  detail?: string;
};

export const scrapeTabs: ScrapeTab[] = [
  { key: 'workspace', path: '/scrape', label: '工作台', content: 'workspace', nav: true },
  { key: 'health', path: '/scrape', tab: 'health', label: '渠道健康', content: 'health', nav: true },
  { key: 'presets', path: '/presets', label: '刮削预设', content: 'link', nav: true },
  { key: 'crawlers', path: '/crawlers', label: '资料来源', content: 'link', admin: true, nav: true },
  { key: 'automation', path: '/scrape', tab: 'automation', label: '定时同步', content: 'workspace', admin: true,
    detail: '只有管理员可以维护定时同步。' },
];

export const tabHref = (tab: ScrapeTab) => tab.tab ? `${tab.path}?tab=${tab.tab}` : tab.path;

export const navTabs = (canManage: boolean) => scrapeTabs.filter(tab => tab.nav && (!tab.admin || canManage));

export const requestedTab = (value: string | null) => value ? scrapeTabs.find(tab => tab.key === value) : undefined;

export function activeTab(pathname: string, search: string) {
  const current = new URLSearchParams(search).get('tab');
  const tabs = scrapeTabs.filter(tab => tab.nav);
  return tabs.find(tab => tab.tab === current && tab.path === pathname)
    ?? tabs.find(tab => tab.content === 'link' && tab.path === pathname)
    ?? tabs[0];
}