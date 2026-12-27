// Pure helpers for the /next preset editor. Kept React-free so they can be
// exercised by node --experimental-strip-types without a browser.

import { copySourceLabel } from '../film/film-copy.ts';

export type JsonValue = null | boolean | number | string | JsonValue[] | { [key: string]: JsonValue };
export type FormValues = Record<string, unknown>;

export type SourceOption = {
  name: string; label: string; kind: string;
  available: boolean; copy_capable: boolean; reason?: string;
  effective?: string; conflict?: boolean; explicit?: boolean; origin?: string;
  warning?: string; short_sha256?: string;
  versions?: Record<string, { exists?: boolean; available?: boolean; copy_capable?: boolean; short_sha256?: string; reason?: string }>;
};

function copyNames(value: unknown): string[] {
  const names = asStringList(typeof value === 'string' ? [value] : value);
  return [...new Set(names.map(name => name === 'missav' ? 'missavfix' : name))];
}

// Preset details describe only the saved chain, never the entire catalog.
export function copyChain(value: unknown, sources: SourceOption[], details: SourceOption[] = []) {
  const names = copyNames(value);
  const rows = names.map((name): SourceOption => {
    const live = sources.find(item => item.name === name);
    if (live) return live;
    const saved = details.find(item => item.name === name);
    if (saved && !saved.available) return saved;
    return {
      name, label: copySourceLabel(name), kind: 'missing', available: false, copy_capable: false,
      reason: sources.length ? '未注册或文件缺失' : '文案来源目录尚不可用，请刷新后重试',
    };
  });
  const allUnavailable = sources.length > 0 && rows.length > 0 && !rows.some(row => row.available && row.copy_capable);
  return { names, rows, allUnavailable };
}

export type Issue = { path: string; message: string };

export type FieldKind =
  | 'text'
  | 'boolean'
  | 'integer'
  | 'duration'
  | 'bytesize'
  | 'select'
  | 'tags'
  | 'enum-checkboxes'
  | 'fixed-values'
  | 'naming';

export type FieldDef = {
  path: string;
  label: string;
  kind: FieldKind;
  description?: string;
  placeholder?: string;
  wide?: boolean;
  min?: number;
  max?: number;
  options?: { value: string; label: string }[];
  items?: string[];
  itemLabels?: Record<string, string>;
  defaults?: string[];
};

export type TabDef = {
  id: string;
  section: string;
  label: string;
  description: string;
  fields: FieldDef[];
  extra?: 'media-types' | 'proxy-free' | 'selection' | 'translator-engine' | 'crop-engine' | 'copy-crawlers';
};

export const MOVIE_FIELDS: { value: string; label: string }[] = [
  ['dvdid', '番号'], ['cid', 'CID'], ['url', 'URL'], ['plot', '剧情'], ['cover', '封面'],
  ['big_cover', '高清封面'], ['genre', '类型'], ['score', '评分'], ['title', '标题'],
  ['ori_title', '原始标题'], ['magnet', '下载链接'], ['serial', '系列'], ['actress', '演员'],
  ['director', '导演'], ['duration', '时长'], ['producer', '制作商'], ['publisher', '发行商'],
  ['publish_date', '发行日期'], ['preview_pics', '剧照'], ['preview_video', '预告片'],
].map(([value, label]) => ({ value, label }));

export const CRAWLER_NAMES = [
  'airav', 'avsox', 'avwiki', 'dl_getchu', 'fanza', 'fc2', 'fc2fan', 'fc2ppvdb', 'gyutto',
  'jav321', 'javbus', 'javdb', 'javlib', 'javmenu', 'mgstage', 'njav', 'prestige', 'arzon', 'arzon_iv',
];

export const PROXY_SITES = ['avsox', 'javbus', 'javdb', 'javlib', 'missav'];

export const NAMING_VARIABLES = ['num', 'title', 'rawtitle', 'actress', 'score', 'censor', 'serial', 'director', 'producer', 'publisher', 'date', 'year', 'label', 'genre'];

export const TABS: TabDef[] = [
  {
    id: 'scanner', section: 'scanner', label: '扫描器', description: '选择要扫描的文件，跳过不需要的目录。',
    fields: [
      { path: 'scanner.ignored_id_pattern', label: '番号识别忽略规则', kind: 'tags', wide: true, description: '每条规则单独添加，支持正则表达式。' },
      { path: 'scanner.input_directory', label: '扫描目录', kind: 'text', placeholder: '/media', description: '手动任务以创建时选择的路径为准；此处可作为预设默认目录。' },
      { path: 'scanner.filename_extensions', label: '影片文件扩展名', kind: 'tags', wide: true, description: '例如 .mp4、.mkv，逐个添加。' },
      { path: 'scanner.ignored_folder_name_pattern', label: '忽略目录规则', kind: 'tags', wide: true, description: '每条规则单独添加，支持正则表达式。' },
      { path: 'scanner.minimum_size', label: '最小匹配文件大小', kind: 'bytesize', placeholder: '232MiB', description: '小于此大小的视频会被跳过，例如 200MB 或 1GB。' },
      { path: 'scanner.strm_ignore_minimum_size', label: 'STRM 忽略最小文件大小', kind: 'boolean', description: 'STRM 文件通常很小；开启后扫描时不检查文件大小。' },
      { path: 'scanner.only_match_media_types', label: '仅扫描匹配影片分类', kind: 'boolean', description: '跳过无法识别分类的文件，可用于过滤广告视频。' },
      { path: 'scanner.skip_nfo_dir', label: '跳过 NFO 目录', kind: 'boolean', description: '仅影响直接运行 JavSP 命令行；Web 任务按处理范围判断。' },
      { path: 'scanner.manual', label: '手动确认扫描结果', kind: 'boolean', description: '命令行扫描后先确认文件列表；网页任务无需开启。' },
    ],
  },
  {
    id: 'media-types', section: 'scanner', label: '影片分类', description: '按文件名识别影片类型，并为每个分类选择爬虫。',
    fields: [], extra: 'media-types',
  },
  {
    id: 'network', section: 'network', label: '网络', description: '设置代理、重试次数和网络请求超时。',
    fields: [
      { path: 'network.proxy_server', label: '代理服务器地址', kind: 'text', wide: true, placeholder: 'http://127.0.0.1:7890 或 socks5://127.0.0.1:7890', description: '留空不使用代理；支持 HTTP、SOCKS5 和 SOCKS5H。' },
      { path: 'network.retry', label: '网络重试次数', kind: 'integer', min: 0, description: '网络问题导致抓取失败时的重试次数。' },
      { path: 'network.timeout', label: '网络请求超时', kind: 'duration', placeholder: 'PT10S', description: '例如 PT10S 表示 10 秒，PT1M 表示 1 分钟。' },
      { path: 'network.flaresolverr_enabled', label: '启用 FlareSolverr 浏览器备用请求', kind: 'boolean', wide: true, description: '仅遇到明确的 Cloudflare 挑战时使用，需先部署配套服务。' },
      { path: 'network.flaresolverr_url', label: 'FlareSolverr 服务地址', kind: 'text', wide: true, placeholder: 'http://flaresolverr:8191/v1', description: '留空使用环境变量或默认地址。' },
      { path: 'network.flaresolverr_timeout', label: '浏览器等待秒数', kind: 'integer', min: 5, max: 60, description: '单次浏览器请求等待 5–60 秒；JavLibrary 等挑战可能需要 30–60 秒。' },
      { path: 'network.flaresolverr_proxy', label: '浏览器出口代理', kind: 'text', wide: true, description: '从 FlareSolverr 容器可达的 http/socks 地址；留空直连。' },
      { path: 'network.manual_browser_enabled', label: '允许人工接管站点验证', kind: 'boolean', wide: true, description: '自动方式失败后，在面板提示中打开远程浏览器手动验证。' },
      { path: 'network.manual_browser_timeout', label: '人工验证等待秒数', kind: 'integer', min: 30, max: 300, description: '允许等待 30–300 秒。' },
    ],
    extra: 'proxy-free',
  },
  {
    id: 'crawler', section: 'crawler', label: '爬虫', description: '选择资料来源，调整查询顺序。',
    fields: [
      { path: 'crawler.ai_enabled', label: '启用 AI 刮削', kind: 'boolean', description: '使用系统设置中接入的 AI 模型查找影片资料。' },
      { path: 'crawler.ai_fallback_only', label: '仅在爬虫失败时使用 AI', kind: 'boolean', description: '取消后直接使用 AI，不查询普通爬虫。' },
      { path: 'crawler.required_keys', label: '必须取得的资料', kind: 'enum-checkboxes', wide: true, items: MOVIE_FIELDS.map(item => item.value), itemLabels: Object.fromEntries(MOVIE_FIELDS.map(item => [item.value, item.label])), description: '缺少任何一项，任务都会报错。' },
      { path: 'crawler.hardworking', label: '深度抓取', kind: 'boolean', description: '尝试获取更多资料，部分网站会增加请求次数。' },
      { path: 'crawler.respect_site_avid', label: '使用网站返回的番号', kind: 'boolean', description: '以网站上的番号为准，包括大小写。' },
      { path: 'crawler.fc2fan_local_path', label: 'FC2Fan 本地镜像目录', kind: 'text', placeholder: '/media/fc2fan', description: 'FC2Fan 已关站；如有镜像，目录内应包含类似 FC2-12345.html 的文件。' },
      { path: 'crawler.sleep_after_scraping', label: '每部影片刮削后等待时间', kind: 'duration', placeholder: 'PT1S', description: '例如 PT5S 表示等 5 秒，PT0S 表示不等待。' },
      { path: 'crawler.use_javdb_cover', label: 'JavDB 封面优先级', kind: 'select', options: [{ value: 'fallback', label: '优先其他站点封面（fallback）' }, { value: 'yes', label: '优先 JavDB 封面' }, { value: 'no', label: '不使用 JavDB 封面' }], description: 'fallback：优先其他站点；yes：优先 JavDB；no：不使用。' },
      { path: 'crawler.normalize_actress_name', label: '统一女优艺名', kind: 'boolean', description: '将同一演员的不同艺名合并为一个名字。' },
    ],
    extra: 'selection',
  },
  {
    id: 'copywriting', section: 'copywriting', label: '影片简介', description: '按保存顺序尝试文案爬虫抓取日文简介，可用翻译梯队翻译为中文；标题仍由正常刮削获取。',
    fields: [
      { path: 'copywriting.fetch', label: '抓取日文简介', kind: 'boolean', wide: true, description: '刮削时按番号只抓取简介；标题由正常刮削获取，不被覆盖。抓取失败只记录原因，不影响其他资料。' },
      { path: 'copywriting.translate', label: '翻译简介为简体中文', kind: 'boolean', wide: true, description: '按预设翻译梯队只翻译简介，并保留日文原文；翻译失败保留日文并继续。需先启用上方抓取。' },
    ],
    extra: 'copy-crawlers',
  },
  {
    id: 'summarizer-folder', section: 'summarizer', label: '文件夹整理', description: '设置输出目录、文件名、路径长度和文件移动规则。',
    fields: [
      { path: 'summarizer.move_files', label: '移动文件到整理目录', kind: 'boolean', description: '关闭后，资料和图片保存在视频所在文件夹。' },
      { path: 'summarizer.existing_file_policy', label: '已有影片覆盖方式', kind: 'select', options: [{ value: 'never', label: '从不' }, { value: 'always', label: '总是' }, { value: 'larger', label: '按文件大小' }, { value: 'newer', label: '仅保留最新' }] },
      { path: 'summarizer.path.output_folder_pattern', label: '整理输出目录模板', kind: 'naming', wide: true, placeholder: '#整理完成/{actress}/{num}', description: '例如：#整理完成/{actress}/{num}。' },
      { path: 'summarizer.path.basename_pattern', label: '影片文件名', kind: 'naming', wide: true, placeholder: '{num}', description: '例如：{num} 或 {num} {title}。' },
      { path: 'summarizer.path.length_maximum', label: '最大文件路径长度', kind: 'integer', min: 1, description: '路径超长时会缩短标题。' },
      { path: 'summarizer.path.length_by_byte', label: '按字节计算路径长度', kind: 'boolean', description: '开启后，一个中文字符按多个字节计算。' },
      { path: 'summarizer.path.max_actress_count', label: '路径中最多包含的女优数', kind: 'integer', min: 1, description: '{actress} 中最多保留几位演员的名字。' },
      { path: 'summarizer.path.hard_link', label: '使用硬链接整理文件', kind: 'boolean', description: '源文件和输出目录必须在同一文件系统。' },
      { path: 'summarizer.title.remove_trailing_actor_name', label: '移除标题末尾女优名', kind: 'boolean' },
    ],
  },
  {
    id: 'summarizer-defaults', section: 'summarizer', label: '替代文本', description: '没有查到的资料，用什么文字代替。',
    fields: [
      { path: 'summarizer.default.title', label: '标题为空时显示', kind: 'text' },
      { path: 'summarizer.default.actress', label: '演员为空时显示', kind: 'text' },
      { path: 'summarizer.default.series', label: '系列为空时显示', kind: 'text' },
      { path: 'summarizer.default.director', label: '导演为空时显示', kind: 'text' },
      { path: 'summarizer.default.producer', label: '制作商为空时显示', kind: 'text' },
      { path: 'summarizer.default.publisher', label: '发行商为空时显示', kind: 'text' },
    ],
  },
  {
    id: 'summarizer-images', section: 'summarizer', label: '图片与字幕', description: '设置封面、裁剪、剧照和字幕下载。',
    fields: [
      { path: 'summarizer.cover.basename_pattern', label: '封面文件名', kind: 'naming', placeholder: 'poster' },
      { path: 'summarizer.cover.highres', label: '优先下载高清封面', kind: 'boolean', description: '高清图片通常更大，下载时间也更长。' },
      { path: 'summarizer.cover.google_search_fallback', label: '封面缺失时使用 Google 搜索', kind: 'boolean' },
      { path: 'summarizer.cover.sakura_fallback', label: 'AVMOO 封面与剧照回退', kind: 'boolean', description: '通过 AVMOO 按番号补齐缺失或下载失败的封面和剧照。' },
      { path: 'summarizer.cover.add_label', label: '在封面添加水印标签', kind: 'boolean' },
      { path: 'summarizer.cover.crop.on_id_pattern', label: '启用裁剪的番号规则', kind: 'tags', wide: true, description: '只有番号匹配这些规则时才使用图像识别裁剪封面。' },
      { path: 'summarizer.fanart.basename_pattern', label: '横版封面文件名', kind: 'naming', placeholder: 'fanart' },
      { path: 'summarizer.extra_fanarts.enabled', label: '下载剧照', kind: 'boolean' },
      { path: 'summarizer.extra_fanarts.scrap_interval', label: '剧照请求间隔', kind: 'duration', placeholder: 'PT1.5S' },
      { path: 'summarizer.fc2_stills.enabled', label: 'FC2 本地剧照', kind: 'boolean', description: '仅 FC2 影片生效；刮削成功后从本地视频抽帧，与下载剧照并存。默认关闭。' },
      { path: 'summarizer.fc2_stills.count', label: '本地剧照张数', kind: 'integer', min: 1, max: 24, description: '默认 8 张；按时长分段随机抽帧，避开片头片尾，跳过黑帧和近似重复。' },
      { path: 'summarizer.download_subtitles', label: '自动下载字幕', kind: 'boolean', wide: true, description: '按番号查找中文字幕，并以同名 SRT 或 ASS 保存到视频旁边。' },
    ],
    extra: 'crop-engine',
  },
  {
    id: 'summarizer-custom', section: 'summarizer', label: '自定义', description: '设置媒体库中的影片名称、分类和标签。',
    fields: [
      { path: 'summarizer.nfo.basename_pattern', label: 'NFO 文件名', kind: 'naming', placeholder: 'movie' },
      { path: 'summarizer.nfo.title_pattern', label: '媒体库显示的标题', kind: 'naming', wide: true, placeholder: '{num} {title}' },
      { path: 'summarizer.nfo.custom_genres_fields', label: '写入媒体库分类的字段', kind: 'tags', wide: true, description: '把选中的资料写入媒体库分类。' },
      { path: 'summarizer.nfo.custom_tags_fields', label: '写入媒体库标签的字段', kind: 'tags', wide: true, description: '把选中的资料写入媒体库标签。' },
      { path: 'summarizer.censor_options_representation', label: '码状态显示文字', kind: 'fixed-values', wide: true, defaults: ['无码', '有码', '打码情况未知'], itemLabels: { 0: '无码对应文字', 1: '有码对应文字', 2: '未知对应文字' }, description: '依次填写“无码”“有码”“未知”对应的文字。' },
    ],
  },
  {
    id: 'translator', section: 'translator', label: '翻译器', description: '选择翻译方式和内容。',
    fields: [
      { path: 'translator.ai_enabled', label: '启用 AI 翻译', kind: 'boolean', wide: true, description: '使用系统设置中的 AI 模型翻译为简体中文，不使用下方翻译引擎梯队。' },
      { path: 'translator.fields.title', label: '翻译标题', kind: 'boolean' },
      { path: 'translator.fields.plot', label: '翻译剧情简介', kind: 'boolean' },
    ],
    extra: 'translator-engine',
  },
  {
    id: 'other', section: 'other', label: '其他', description: 'JavSP 命令行选项。',
    fields: [
      { path: 'other.interactive', label: '终端交互模式', kind: 'boolean', description: '在命令行运行 JavSP 时是否等待键盘输入确认。网页任务无需开启。' },
      { path: 'other.check_update', label: '检查 JavSP 更新', kind: 'boolean' },
      { path: 'other.auto_update', label: '自动下载新版本', kind: 'boolean' },
    ],
  },
];

export const LABEL_BY_PATH: Record<string, string> = {
  name: '预设名称', task_concurrency: '任务并发',
  ...Object.fromEntries(TABS.flatMap(tab => tab.fields.map(field => [field.path, field.label]))),
};

const EXTRA_KNOWN_PATHS = [
  'scanner.input_files', 'scanner.media_types', 'network.proxy_free', 'crawler.selection',
  'translator.engine', 'translator.translation_engines', 'summarizer.cover.crop.engine',
  'copywriting.copy_crawlers',
];

const KNOWN_PATHS = new Set<string>([...EXTRA_KNOWN_PATHS, ...TABS.flatMap(tab => tab.fields.map(field => field.path))]);
const KNOWN_PREFIXES = new Set<string>();
for (const path of KNOWN_PATHS) {
  const parts = path.split('.');
  for (let index = 1; index < parts.length; index += 1) KNOWN_PREFIXES.add(parts.slice(0, index).join('.'));
}

function isKnownPath(path: string): boolean {
  if (KNOWN_PATHS.has(path) || KNOWN_PREFIXES.has(path)) return true;
  const unindexed = path.replace(/\.\d+/g, '');
  if (KNOWN_PATHS.has(unindexed)) return true;
  if (/^network\.proxy_free\.[^.]+$/.test(path)) return true;
  if (/^crawler\.selection\./.test(path)) return true;
  if (/^translator\.engine\.(name|app_id|api_key|url|model)$/.test(path)) return true;
  if (/^translator\.translation_engines\.\d+\.(name|app_id|api_key|url|model)$/.test(path)) return true;
  if (/^summarizer\.cover\.crop\.engine\.name$/.test(path)) return true;
  if (/^scanner\.media_types\.\d+\.(id|name|priority|detector|identifier_kind|pattern|avid_format|fallback)$/.test(path)) return true;
  return false;
}

function isRecord(value: unknown): value is Record<string, unknown> {
  return Boolean(value) && typeof value === 'object' && !Array.isArray(value);
}

export function cloneValues<T>(value: T): T {
  if (value === undefined) return value;
  return JSON.parse(JSON.stringify(value)) as T;
}

export function stableStringify(value: unknown): string {
  if (Array.isArray(value)) return `[${value.map(stableStringify).join(',')}]`;
  if (isRecord(value)) {
    return `{${Object.keys(value).sort().map(key => `${JSON.stringify(key)}:${stableStringify(value[key])}`).join(',')}}`;
  }
  return JSON.stringify(value ?? null);
}

export function sameValues(left: unknown, right: unknown): boolean {
  return stableStringify(left) === stableStringify(right);
}

export function getPath(root: unknown, path: string): unknown {
  return path.split('.').reduce<unknown>((value, key) => isRecord(value) ? value[key] : Array.isArray(value) ? value[Number(key)] : undefined, root);
}

export function setPath(root: Record<string, unknown>, path: string, value: unknown): void {
  const parts = path.split('.');
  let target: Record<string, unknown> = root;
  for (const part of parts.slice(0, -1)) {
    if (!isRecord(target[part])) target[part] = {};
    target = target[part] as Record<string, unknown>;
  }
  target[parts[parts.length - 1]] = value;
}

export function asRecord(value: unknown): Record<string, unknown> {
  return isRecord(value) ? value : {};
}

export function asStringList(value: unknown): string[] {
  if (!Array.isArray(value)) return [];
  return value.map(item => String(item ?? '')).filter(item => item.trim() !== '').map(item => item.trim());
}

export function mediaTypes(values: unknown): Record<string, unknown>[] {
  const raw = getPath(values, 'scanner.media_types');
  return Array.isArray(raw) ? raw.filter(isRecord).map(item => ({ ...item })) : [];
}

export function mediaTypeIds(values: unknown): string[] {
  return mediaTypes(values)
    .map(item => String(item.id ?? '').trim().toLowerCase())
    .filter(Boolean);
}

export function selectionValues(values: unknown): Record<string, string[]> {
  const raw = getPath(values, 'crawler.selection');
  if (!isRecord(raw)) return {};
  return Object.fromEntries(Object.entries(raw).map(([key, value]) => [key, asStringList(value)]));
}

export function renameCategoryInValues(values: FormValues, oldId: string, newId: string): FormValues {
  const next = cloneValues(values);
  const selection = asRecord(getPath(next, 'crawler.selection'));
  if (oldId && newId && oldId !== newId) {
    if (!Array.isArray(selection[newId]) && Array.isArray(selection[oldId])) selection[newId] = selection[oldId];
    delete selection[oldId];
  }
  if (newId && !Array.isArray(selection[newId])) selection[newId] = [];
  setPath(next, 'crawler.selection', selection);
  return next;
}

export function collectUnknownPaths(values: unknown): string[] {
  const unknown: string[] = [];
  walkKnown(values, '', unknown);
  return [...new Set(unknown)].sort();
}

function walkKnown(value: unknown, path: string, unknown: string[]): void {
  if (Array.isArray(value)) {
    if (path && !isKnownPath(path)) { unknown.push(path); return; }
    value.forEach((item, index) => {
      const itemPath = `${path}.${index}`;
      if (isRecord(item) || Array.isArray(item)) walkKnown(item, itemPath, unknown);
      else if (!isKnownPath(itemPath)) unknown.push(itemPath);
    });
    return;
  }
  if (isRecord(value)) {
    if (path && !isKnownPath(path)) { unknown.push(path); return; }
    for (const [key, item] of Object.entries(value)) {
      const childPath = path ? `${path}.${key}` : key;
      if (isRecord(item) || Array.isArray(item)) walkKnown(item, childPath, unknown);
      else if (!isKnownPath(childPath)) unknown.push(childPath);
    }
    return;
  }
  if (path && !isKnownPath(path)) unknown.push(path);
}

const DURATION = /^P(?=\d|T\d)(?:\d+(?:\.\d+)?Y)?(?:\d+(?:\.\d+)?M)?(?:\d+(?:\.\d+)?W)?(?:\d+(?:\.\d+)?D)?(?:T(?=\d)(?:\d+(?:\.\d+)?H)?(?:\d+(?:\.\d+)?M)?(?:\d+(?:\.\d+)?S)?)?$/;
const BYTE_SIZE = /^\d+(?:\.\d+)?\s*(?:B|bytes?|[KMGTPE]i?B|[KMGTPE]B)$/i;
const MEDIA_ID = /^[a-z][a-z0-9_]{0,39}$/;

function hasText(value: unknown): boolean {
  return typeof value === 'string' ? value.trim() !== '' : value !== null && value !== undefined;
}

function integerIssue(value: unknown, min?: number, max?: number): string | undefined {
  if (typeof value !== 'number' && (typeof value !== 'string' || !/^[+-]?\d+$/.test(value.trim()))) return '请输入整数';
  const number = typeof value === 'number' ? value : Number(value);
  if (!Number.isInteger(number)) return '请输入整数';
  if (min !== undefined && number < min) return `不能小于 ${min}`;
  if (max !== undefined && number > max) return `不能大于 ${max}`;
  return undefined;
}

function urlIssue(value: unknown, label: string, protocols: string[], optional: boolean): string | undefined {
  if (!hasText(value)) return optional ? undefined : `请填写${label}`;
  try {
    const parsed = new URL(String(value).trim());
    if (!protocols.includes(parsed.protocol.replace(':', ''))) return `请填写 ${protocols.join('、')} 地址`;
    return undefined;
  } catch {
    return '请填写完整网址，例如 https://example.com';
  }
}

function stringListIssue(value: unknown, label: string, required = false): string | undefined {
  if (!Array.isArray(value)) return `${label}必须是列表`;
  if (required && value.length === 0) return `至少添加一项${label}`;
  if (value.some(item => typeof item !== 'string' || !item.trim())) return `${label}不能包含空值`;
  return undefined;
}

export type ValidateOptions = { name: string; taskConcurrency: number | string };

export function validatePreset(values: unknown, options: ValidateOptions): Issue[] {
  const issues: Issue[] = [];
  const add = (path: string, message: string) => issues.push({ path, message });
  if (!String(options.name ?? '').trim()) add('name', '请输入预设名称');
  else if (String(options.name).trim().length > 80) add('name', '最多填写 80 个字符');
  const concurrency = integerIssue(options.taskConcurrency, 1, 32);
  if (concurrency) add('task_concurrency', concurrency);

  for (const tab of TABS) for (const field of tab.fields) {
    const value = getPath(values, field.path);
    switch (field.kind) {
      case 'boolean':
        if (typeof value !== 'boolean') add(field.path, '请选择是否启用');
        break;
      case 'integer': {
        const message = integerIssue(value, field.min, field.max);
        if (message) add(field.path, message);
        break;
      }
      case 'duration':
        if (!hasText(value) || !DURATION.test(String(value).trim())) add(field.path, '请填写有效时长，例如 PT10S 表示 10 秒、PT1M 表示 1 分钟');
        break;
      case 'bytesize':
        if (!hasText(value) || !BYTE_SIZE.test(String(value).trim())) add(field.path, '请填写文件大小，例如 232MiB 或 1GB');
        break;
      case 'tags': {
        const message = stringListIssue(value, field.label);
        if (message) add(field.path, message);
        break;
      }
      case 'enum-checkboxes': {
        const message = stringListIssue(value, field.label);
        if (message) { add(field.path, message); break; }
        const allowed = new Set(field.items ?? []);
        if ((value as string[]).some(item => !allowed.has(item))) add(field.path, '包含不支持的资料字段');
        break;
      }
      case 'fixed-values': {
        if (!Array.isArray(value) || value.some(item => typeof item !== 'string')) { add(field.path, `${field.label}必须是列表`); break; }
        if ((field.defaults?.length ?? 0) > 0 && value.length !== field.defaults!.length) add(field.path, `请填写 ${field.defaults!.length} 项文字`);
        break;
      }
      case 'select':
        if (!field.options?.some(option => option.value === value)) add(field.path, '请选择支持的选项');
        break;
      case 'text':
      case 'naming':
        if (value !== null && value !== undefined && typeof value !== 'string') add(field.path, '请填写文字');
        break;
    }
  }

  const copywriting = asRecord(getPath(values, 'copywriting'));
  if (copywriting.translate === true && copywriting.fetch !== true) {
    add('copywriting.translate', '请先启用抓取日文简介');
  }
  const copyCrawlers = getPath(values, 'copywriting.copy_crawlers');
  if (copyCrawlers !== undefined && copyCrawlers !== null) {
    if (!Array.isArray(copyCrawlers)) add('copywriting.copy_crawlers', '文案爬虫必须是列表');
    else {
      const seen = new Set<string>();
      for (const name of copyCrawlers) {
        if (typeof name !== 'string' || !/^[a-z][a-z0-9_]*$/.test(name)) {
          add('copywriting.copy_crawlers', '文案爬虫名称只能使用小写字母、数字和下划线');
          break;
        }
        if (seen.has(name)) { add('copywriting.copy_crawlers', `文案爬虫 ${name} 重复`); break; }
        seen.add(name);
      }
    }
  }
  const proxy = getPath(values, 'network.proxy_server');
  if (hasText(proxy)) {
    const message = urlIssue(proxy, '代理服务器地址', ['http', 'https', 'socks4', 'socks4a', 'socks5', 'socks5h'], true);
    if (message) add('network.proxy_server', message);
  }
  const solverUrl = getPath(values, 'network.flaresolverr_url');
  if (hasText(solverUrl)) {
    const message = urlIssue(solverUrl, 'FlareSolverr 服务地址', ['http', 'https'], true);
    if (message) add('network.flaresolverr_url', message);
  }
  const solverProxy = getPath(values, 'network.flaresolverr_proxy');
  if (hasText(solverProxy)) {
    const message = urlIssue(solverProxy, '浏览器出口代理', ['http', 'https', 'socks4', 'socks5', 'socks5h'], true);
    if (message) add('network.flaresolverr_proxy', message);
  }
  const proxyFree = asRecord(getPath(values, 'network.proxy_free'));
  for (const [site, address] of Object.entries(proxyFree)) {
    if (!site.trim()) { add('network.proxy_free', '免代理站点的名称不能为空'); continue; }
    const message = urlIssue(address, `免代理站点 ${site} 的地址`, ['http', 'https'], false);
    if (message) add(`network.proxy_free.${site}`, message);
  }

  validateMediaTypes(values, add);
  validateSelection(values, add);
  validateTranslator(values, add);
  validateCropEngine(values, add);
  return issues;
}

function validateMediaTypes(values: unknown, add: (path: string, message: string) => void): void {
  const raw = getPath(values, 'scanner.media_types');
  if (!Array.isArray(raw) || raw.length === 0) { add('scanner.media_types', '请至少保留一个影片分类'); return; }
  const ids: string[] = [];
  let fallbackCount = 0;
  raw.forEach((item, index) => {
    const prefix = `scanner.media_types.${index}`;
    if (!isRecord(item)) { add(prefix, '影片分类格式不正确'); return; }
    const id = String(item.id ?? '').trim();
    if (!MEDIA_ID.test(id)) add(`${prefix}.id`, '请以小写字母开头，只使用小写字母、数字和下划线，最多 40 个字符');
    if (ids.includes(id)) add(`${prefix}.id`, '影片分类 ID 不能重复');
    ids.push(id);
    const name = String(item.name ?? '').trim();
    if (!name) add(`${prefix}.name`, '请填写分类名称');
    else if (name.length > 80) add(`${prefix}.name`, '名称最多填写 80 个字符');
    const priority = integerIssue(item.priority);
    if (priority) add(`${prefix}.priority`, priority);
    const detector = String(item.detector ?? '');
    if (!['regex', 'cid', 'fallback'].includes(detector)) add(`${prefix}.detector`, '请选择支持的识别方式');
    if (!['dvdid', 'cid'].includes(String(item.identifier_kind ?? ''))) add(`${prefix}.identifier_kind`, '请选择支持的编号类型');
    if (detector === 'fallback') fallbackCount += 1;
    if (item.fallback === true && detector !== 'fallback') add(`${prefix}.detector`, '兜底分类必须使用 fallback 识别方式');
    if (detector === 'cid' && item.identifier_kind !== 'cid') add(`${prefix}.identifier_kind`, 'CID 识别方式只能用于 CID 编号');
    if (detector === 'regex') {
      if (!String(item.pattern ?? '').trim()) add(`${prefix}.pattern`, '正则识别方式必须配置文件名识别规则');
      else if (!String(item.pattern).includes('(?P<avid>')) add(`${prefix}.pattern`, '识别规则必须包含命名捕获组 (?P<avid>...)');
      if (!String(item.avid_format ?? '').includes('{avid}')) add(`${prefix}.avid_format`, '番号格式必须包含 {avid}');
    }
  });
  if (fallbackCount !== 1) add('scanner.media_types', '必须且只能保留一个兜底影片分类');
}

function validateSelection(values: unknown, add: (path: string, message: string) => void): void {
  const raw = getPath(values, 'crawler.selection');
  if (!isRecord(raw)) { add('crawler.selection', '爬虫选择应为分类到列表的映射'); return; }
  const ids = new Set(mediaTypeIds(values));
  for (const [category, names] of Object.entries(raw)) {
    if (!ids.has(category.toLowerCase())) continue;
    if (!Array.isArray(names)) { add(`crawler.selection.${category}`, '爬虫列表必须是数组'); continue; }
    const seen = new Set<string>();
    for (const name of names) {
      if (typeof name !== 'string' || !/^[a-z][a-z0-9_]*$/.test(name)) { add(`crawler.selection.${category}`, '爬虫名称只能使用小写字母、数字和下划线'); break; }
      if (seen.has(name)) { add(`crawler.selection.${category}`, `爬虫 ${name} 重复`); break; }
      seen.add(name);
    }
  }
}

const TRANSLATION_ENGINE_NAMES = ['google', 'mymemory', 'bing', 'baidu', 'claude', 'openai'];

function validateEngine(engine: unknown, prefix: string, add: (path: string, message: string) => void): void {
  if (!isRecord(engine)) { add(prefix, '翻译引擎应为配置对象'); return; }
  const name = String(engine.name ?? '').trim();
  if (!name) { add(`${prefix}.name`, '请选择翻译引擎'); return; }
  if (!TRANSLATION_ENGINE_NAMES.includes(name)) { add(`${prefix}.name`, '不支持此翻译引擎'); return; }
  if (name === 'bing' && !hasText(engine.api_key)) add(`${prefix}.api_key`, '请填写 API 密钥');
  if (name === 'baidu') {
    if (!hasText(engine.app_id)) add(`${prefix}.app_id`, '请填写应用 ID');
    if (!hasText(engine.api_key)) add(`${prefix}.api_key`, '请填写 API 密钥');
  }
  if (name === 'claude' && !hasText(engine.api_key)) add(`${prefix}.api_key`, '请填写 API 密钥');
  if (name === 'openai') {
    const message = urlIssue(engine.url, '接口地址', ['http', 'https'], false);
    if (message) add(`${prefix}.url`, message);
    if (!hasText(engine.api_key)) add(`${prefix}.api_key`, '请填写 API 密钥');
    if (!hasText(engine.model)) add(`${prefix}.model`, '请填写模型名称');
  }
}

function validateTranslator(values: unknown, add: (path: string, message: string) => void): void {
  if (getPath(values, 'translator.ai_enabled') === true) return;
  const engines = getPath(values, 'translator.translation_engines');
  if (Array.isArray(engines)) {
    engines.forEach((engine, index) => validateEngine(engine, `translator.translation_engines.${index}`, add));
    return;
  }
  if (engines !== null && engines !== undefined) {
    add('translator.translation_engines', '翻译引擎梯队必须是列表');
    return;
  }
  // Legacy forms still carrying a single engine get the same field validation.
  const engine = getPath(values, 'translator.engine');
  if (engine !== null && engine !== undefined) validateEngine(engine, 'translator.engine', add);
}

function validateCropEngine(values: unknown, add: (path: string, message: string) => void): void {
  const engine = getPath(values, 'summarizer.cover.crop.engine');
  if (engine === null || engine === undefined) return;
  if (!isRecord(engine)) { add('summarizer.cover.crop.engine', '裁剪引擎应为配置对象或留空'); return; }
  if (String(engine.name ?? '') !== 'slimeface') add('summarizer.cover.crop.engine', '目前仅支持 Slimeface 裁剪引擎');
}

const MEDIA_ITEM_KEYS = ['id', 'name', 'priority', 'detector', 'identifier_kind', 'pattern', 'avid_format', 'fallback'];

export function labelForPath(path: string): string {
  const media = path.match(/^scanner\.media_types\.(\d+)\.(.+)$/);
  if (media) {
    const field = MEDIA_ITEM_KEYS.includes(media[2]) ? {
      id: '分类 ID', name: '名称', priority: '优先级', detector: '识别方式', identifier_kind: '编号类型',
      pattern: '文件名识别规则', avid_format: '番号格式', fallback: '兜底分类',
    }[media[2]] : media[2];
    return `影片分类第 ${Number(media[1]) + 1} 项 / ${field}`;
  }
  if (path === 'scanner.media_types') return '影片分类';
  if (path === 'copywriting.copy_crawlers') return '文案爬虫';
  if (path.startsWith('copywriting.copy_crawlers.')) return `文案爬虫第 ${Number(path.split('.')[2]) + 1} 项`;
  if (path.startsWith('crawler.selection.') && path.split('.').length > 2) return `爬虫列表 / ${path.split('.').slice(2).join('.')}`;
  if (path.startsWith('network.proxy_free.')) return `免代理站点 ${path.split('.').slice(2).join('.')}`;
  const translation = path.match(/^translator\.translation_engines\.(\d+)\.(.+)$/);
  if (translation) {
    const field = {
      name: '引擎', app_id: '应用 ID', api_key: 'API 密钥', url: '接口地址', model: '模型名称',
    }[translation[2]] ?? translation[2];
    return `翻译引擎梯队第 ${Number(translation[1]) + 1} 项 / ${field}`;
  }
  return LABEL_BY_PATH[path] ?? path.split('.').at(-1) ?? path;
}

export function formForApi(values: FormValues): FormValues {
  const form = cloneValues(values);
  const value = getPath(form, 'copywriting.copy_crawlers');
  if (Array.isArray(value) || typeof value === 'string') {
    setPath(form, 'copywriting.copy_crawlers', copyNames(value));
  }
  return form;
}

export async function preparePresetSave(
  mode: 'form' | 'yaml', values: FormValues, yaml: string, options: ValidateOptions,
  convertYaml: (content: string) => Promise<FormValues>,
) {
  // The hidden form is a snapshot from before the user edited the YAML.
  const current = mode === 'yaml' ? await convertYaml(yaml) : values;
  const issues = validatePreset(current, options);
  if (issues.length) return { issues, body: null };
  const common = { name: options.name.trim(), task_concurrency: Number(options.taskConcurrency) };
  const body = mode === 'yaml'
    ? { ...common, mode, content: yaml }
    : { ...common, mode, content: '', form: formForApi(current) };
  return { issues, body };
}

/** Whether a preset load/refetch may replace the editor draft. */
export function canSyncPresetDraft(loadedId: string | undefined, nextId: string, dirty: boolean) {
  return loadedId !== nextId || !dirty;
}

export type SaveDraftOutcome = 'apply' | 'keep-draft' | 'keep-context';

/**
 * Decides what a finished save may do to the editor. A newer editor context
 * (preset switch/new preset) wins over everything; within the same context a
 * newer draft version keeps the user's text instead of replaying the response.
 */
export function saveDraftOutcome(input: {
  savedContext: number; currentContext: number; savedVersion: number; currentVersion: number;
}): SaveDraftOutcome {
  if (input.currentContext !== input.savedContext) return 'keep-context';
  if (input.currentVersion !== input.savedVersion) return 'keep-draft';
  return 'apply';
}
