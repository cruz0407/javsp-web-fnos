import os
import re
import sys
import json
import time
import logging
from logging.handlers import RotatingFileHandler
from html import unescape
from urllib.parse import quote_plus
from PIL import Image
from pydantic import ValidationError
from pydantic_extra_types.pendulum_dt import Duration
import requests
import threading
from typing import Dict, List

sys.stdout.reconfigure(encoding='utf-8')

import colorama
import pretty_errors
from colorama import Fore, Style
from tqdm import tqdm


pretty_errors.configure(display_link=True)


from javsp.print import TqdmOut
from javsp.cropper import get_cropper
from javsp.progress import emit as progress_event, enabled as progress_enabled
from javsp.resource_release import release_and_log as release_media_pages


# 将StreamHandler的stream修改为TqdmOut，以与Tqdm协同工作
root_logger = logging.getLogger()
for handler in root_logger.handlers:
    if type(handler) == logging.StreamHandler:
        handler.stream = TqdmOut

logger = logging.getLogger('main')

if progress_enabled() and os.environ.get('JAVSP_DIAGNOSTIC_LOG'):
    diagnostic_handler = RotatingFileHandler(os.environ['JAVSP_DIAGNOSTIC_LOG'], maxBytes=2 * 1024 * 1024, backupCount=1, encoding='utf-8')
    diagnostic_handler.setFormatter(logging.Formatter('%(asctime)s %(levelname)s %(name)s [%(threadName)s] %(message)s'))
    diagnostic_handler.setLevel(logging.DEBUG)
    root_logger.addHandler(diagnostic_handler)
    root_logger.setLevel(logging.DEBUG)


from javsp.lib import resource_path
from javsp.nfo import write_nfo
from javsp.file import *
from javsp.avid import fallback_media_type_id, is_cid_media_type
from javsp.func import *
from javsp.image import *
from javsp.datatype import Movie, MovieInfo
from javsp.web.base import download, read_proxy
from javsp.web.exceptions import *
from javsp.web.translate import translate_movie_info

from javsp.config import Cfg, CrawlerID
from javsp.prompt import prompt

actressAliasMap = {}

def resolve_alias(name):
    """将别名解析为固定的名字"""
    matches = [fixed_name for fixed_name, aliases in actressAliasMap.items()
               if name == fixed_name or name in aliases]
    return matches[0] if len(matches) == 1 else name


def import_crawlers():
    """Migrate a task snapshot before importing any crawler modules."""
    from javsp.crawler_sources import built_in_paths, crawler_site, custom_directory, custom_paths, load_crawler, migrate_selection

    disabled = set(json.loads(os.environ.get('JAVSP_WEB_DISABLED_BUILT_INS', '[]')))
    config = Cfg().crawler
    built_ins, custom = built_in_paths(), custom_paths(custom_directory())
    selection, warnings = migrate_selection(config.selection, built_ins, custom, disabled)
    loaded = {}
    for group, names in selection.items():
        valid = []
        for name in names:
            if name not in loaded:
                try:
                    if name not in custom and name not in built_ins:
                        raise ModuleNotFoundError(name)
                    load_crawler(name, custom.get(name))
                    loaded[name] = True
                except Exception as exc:
                    loaded[name] = False
                    warnings.append(f'爬虫 {name} 无法加载（{type(exc).__name__}），已跳过。')
                    logger.debug('Unable to load crawler %s', name, exc_info=True)
            if loaded[name]:
                valid.append(name)
        # Reorder only this worker's snapshot; never rewrite a saved preset.
        config.selection[group] = sorted(valid, key=lambda name: crawler_site(name) == 'javlib')
    for warning in warnings:
        logger.warning(warning)
        progress_event('notice', message=warning)


# 爬虫是IO密集型任务，可以通过多线程提升效率
def parallel_crawler(movie: Movie, tqdm_bar=None):
    """使用多线程抓取不同网站的数据"""
    import json as _json
    import os as _os
    from copy import deepcopy
    from javsp.network_budget import network_deadline
    from javsp.crawler_sources import crawler_module_name, crawler_site, custom_directory, custom_paths
    from javsp.progress import EventScope

    timeout = Cfg().network.retry * Cfg().network.timeout.total_seconds()
    if getattr(Cfg().network, 'flaresolverr_enabled', False) is True:
        timeout += 2 * (Cfg().network.flaresolverr_timeout + 15)
    from javsp.flaresolverr import manual_budget
    timeout = manual_budget(Cfg().network, timeout)
    deadline = time.monotonic() + timeout
    event_scope = EventScope(deadline)
    progress_lock = event_scope.lock
    completed_crawlers = 0
    crawler_total = 0
    completed_info = {}
    finished_crawlers = set()

    def mark_crawler_complete(key):
        nonlocal completed_crawlers
        with progress_lock:
            if not event_scope.accepting() or key in finished_crawlers:
                return
            finished_crawlers.add(key)
            completed_crawlers += 1
            progress_event('concurrent', done=completed_crawlers, total=crawler_total)

    def wrapper(parser, info: MovieInfo, retry, key):
        """对抓取器函数进行包装，便于更新提示信息和自动重试"""
        from javsp.web.exceptions import ManualVerificationDeferred
        from javsp.web.health import classify_exception as _classify_health
        crawler_name = threading.current_thread().name
        task_info = f'Crawler: {crawler_name}: {info.dvdid}'
        progress_event('crawler', name=crawler_name, status='running', attempt=0, total=retry)
        for cnt in range(retry):
            if not event_scope.accepting():
                break
            try:
                parser(info)
                # Copy privately first: a parser-specific deepcopy implementation
                # must not hold the publication lock beyond the round deadline.
                snapshot = deepcopy(info)
                with progress_lock:
                    if not event_scope.accepting():
                        return
                    # Parsers own their input; publish a detached, completed result.
                    # Never expose a live timed-out parser's partially filled object.
                    completed_info[key] = snapshot
                    movie_id = info.dvdid or info.cid
                    logger.debug(f"{crawler_name}: 抓取成功: '{movie_id}': '{info.url}'")
                    progress_event('crawler', name=crawler_name, status='success', dvdid=info.dvdid or info.cid, title=info.title, url=info.url)
                    mark_crawler_complete(key)
                    if isinstance(tqdm_bar, tqdm):
                        tqdm_bar.set_description(f'{crawler_name}: 抓取完成')
                return
            except MovieNotFoundError as e:
                logger.debug(e)
                progress_event('crawler', name=crawler_name, status='not_found', reason=str(e))
                break
            except MovieDuplicateError as e:
                logger.log(logging.DEBUG if progress_enabled() else logging.ERROR, str(e), exc_info=True)
                progress_event('crawler', name=crawler_name, status='duplicate', reason=str(e))
                break
            except ManualVerificationDeferred as e:
                logger.debug(str(e))
                progress_event('crawler', name=crawler_name, status='skipped', reason=str(e))
                break
            except (SiteBlocked, SitePermissionError, CredentialError, WebsiteError) as e:
                logger.log(logging.DEBUG if progress_enabled() else logging.ERROR, str(e), exc_info=True)
                progress_event('crawler', name=crawler_name, status='failed', reason=str(e),
                               health_status=_classify_health(e))
                break
            except requests.exceptions.RequestException as e:
                response = getattr(e, 'response', None)
                status_code = response.status_code if response is not None else None
                # Repeating an unchanged TLS failure or rejected request cannot repair it.
                if isinstance(e, requests.exceptions.SSLError) or status_code in (400, 401, 403, 404, 410, 429):
                    logger.debug(f'{crawler_name}: {e}', exc_info=True)
                    reason = str(e)
                    if status_code == 403:
                        reason = '站点拒绝访问（403），请检查代理出口及该域名的 CookieCloud 登录状态'
                    progress_event('crawler', name=crawler_name,
                                   status='not_found' if status_code in (404, 410) else 'failed',
                                   reason=reason, health_status=_classify_health(e))
                    break
                logger.debug(f'{crawler_name}: 网络错误，正在重试 ({cnt+1}/{retry}): \n{repr(e)}')
                if cnt + 1 >= retry:
                    progress_event('crawler', name=crawler_name, status='failed', reason=str(e),
                                   health_status=_classify_health(e))
                else:
                    progress_event('crawler', name=crawler_name, status='retrying', attempt=cnt + 1, total=retry - 1, reason=str(e))
                if event_scope.accepting() and isinstance(tqdm_bar, tqdm):
                    tqdm_bar.set_description(f'{crawler_name}: 网络错误，正在重试')
            except Exception as e:
                logger.log(logging.DEBUG if progress_enabled() else logging.ERROR, str(e), exc_info=True)
                progress_event('crawler', name=crawler_name, status='failed', reason=str(e),
                               health_status=_classify_health(e))
                break
        mark_crawler_complete(key)

    def run_worker(parser, info, retry, key):
        from javsp.web.exceptions import ManualVerificationDeferred
        with event_scope.bind():
            try:
                # Gate the parser itself, not just a possible browser handoff.
                if key in javlib_keys:
                    try:
                        await_library_turn()
                    except ManualVerificationDeferred as exc:
                        if event_scope.accepting():
                            progress_event('crawler', name=threading.current_thread().name,
                                           status='skipped', reason=str(exc))
                            mark_crawler_complete(key)
                        return
                with network_deadline(max(0.0, deadline - time.monotonic())):
                    wrapper(parser, info, retry, key)
            except requests.exceptions.Timeout:
                # The round owner reports timeouts after closing publication.
                pass
            finally:
                with progress_lock:
                    succeeded = key in completed_info
                finish_other_source(key, succeeded)

    # 根据影片的数据源获取对应的抓取器
    fallback_source = fallback_media_type_id()
    fallback_crawlers: List[str] = Cfg().crawler.selection.get(fallback_source, [])
    # New media types can be saved before a dedicated crawler group is chosen.
    # Use the fallback group in that case so the task remains runnable.
    crawler_mods: List[str] = Cfg().crawler.selection.get(movie.data_src, fallback_crawlers)
    source_crawler_keys = {str(item).removeprefix('javsp.web.') for item in crawler_mods}
    cid_with_dvdid = is_cid_media_type(movie.data_src) and bool(movie.dvdid)

    all_info = {str(i).removeprefix('javsp.web.'): MovieInfo(movie) for i in crawler_mods}
    # CID 影片同时带有有效 DVDID 时，也尝试兜底分类的爬虫。
    if cid_with_dvdid:
        for info in all_info.values():
            info.dvdid = None
        sites = {crawler_site(name) for name in source_crawler_keys}
        for name in fallback_crawlers:
            name = str(name).removeprefix('javsp.web.')
            site = crawler_site(name)
            if site not in sites:
                all_info[name] = MovieInfo(movie.dvdid)
                sites.add(site)
    crawler_total = len(all_info)
    thread_pool = []
    custom = custom_paths(custom_directory())
    # CID fallback expansion may append more ordinary sources after JavLibrary.
    javlib_keys = {key for key in all_info if crawler_site(key) == 'javlib'}
    all_info = dict(sorted(all_info.items(), key=lambda item: item[0] in javlib_keys))
    other_pending = {key for key in all_info if key not in javlib_keys}
    other_success = False
    manual_condition = threading.Condition()

    def finish_other_source(key, success):
        nonlocal other_success
        with manual_condition:
            if key not in other_pending:
                return
            other_pending.discard(key)
            if success:
                other_success = True
            manual_condition.notify_all()

    def await_library_turn():
        from javsp.web.exceptions import ManualVerificationDeferred
        with manual_condition:
            while True:
                if other_success:
                    raise ManualVerificationDeferred('其他来源已成功，跳过 JavLibrary 兜底')
                if not other_pending:
                    return
                if not event_scope.accepting():
                    raise ManualVerificationDeferred('抓取时间已用完，未创建 JavLibrary 人工验证')
                remaining = deadline - time.monotonic()
                if remaining <= 0:
                    raise ManualVerificationDeferred('抓取时间已用完，未创建 JavLibrary 人工验证')
                manual_condition.wait(min(remaining, 0.25))
    try:
        skip_sources = set(_json.loads(_os.environ.get('JAVSP_WEB_SKIP_SOURCES', '[]')))
    except (TypeError, ValueError):
        skip_sources = set()
    try:
        skip_reasons = _json.loads(_os.environ.get('JAVSP_WEB_SKIP_REASONS', '{}'))
    except (TypeError, ValueError):
        skip_reasons = {}
    if not isinstance(skip_reasons, dict):
        skip_reasons = {}
    # The Web process refreshes this file after every health update, so a
    # source that trips on the first movie is skipped for the rest of the task.
    skip_file = _os.environ.get('JAVSP_WEB_SKIP_FILE')
    if skip_file:
        try:
            with open(skip_file, 'r', encoding='utf-8') as stream:
                skip_sources.update(_json.load(stream))
        except (OSError, TypeError, ValueError):
            pass
    for mod_partial, info in all_info.items():
        mod = crawler_module_name(mod_partial, custom)
        if mod_partial in skip_sources:
            progress_event('crawler', name=mod, status='skipped',
                           reason=str(skip_reasons.get(mod_partial)
                                      or '渠道熔断或不可用，本次刮削已跳过'))
            mark_crawler_complete(mod_partial)
            finish_other_source(mod_partial, False)
            continue
        if mod not in sys.modules:
            finish_other_source(mod_partial, False)
            continue
        parser = getattr(sys.modules[mod], 'parse_data')
        # Workers receive private objects and publish snapshots only on completion.
        # TODO: 抓取器如果带有parse_data_raw，说明它已经自行进行了重试处理，此时将重试次数设置为1
        if hasattr(sys.modules[mod], 'parse_data_raw'):
            th = threading.Thread(target=run_worker, name=mod, args=(parser, info, 1, mod_partial), daemon=True)
        else:
            th = threading.Thread(target=run_worker, name=mod, args=(parser, info, Cfg().network.retry, mod_partial), daemon=True)
        th.start()
        thread_pool.append((mod_partial, th))
    # All joins share one absolute round deadline. Uncooperative parsers cannot
    # be killed as threads; daemon workers remain isolated until process exit.
    for _, th in thread_pool:
        th.join(timeout=max(0.0, deadline - time.monotonic()))
    with progress_lock:
        event_scope.close()
        with manual_condition:
            manual_condition.notify_all()
        # Preserve configured priority, independent of worker completion order.
        all_info = {key: completed_info[key] for key in all_info if key in completed_info}
        unfinished = [(key, th) for key, th in thread_pool if key not in finished_crawlers]
    for _, th in unfinished:
        progress_event('crawler', name=th.name, status='timeout',
                       reason='抓取超过本轮时间限制', health_status='timeout')
        completed_crawlers += 1
        progress_event('concurrent', done=completed_crawlers, total=crawler_total)
    # 根据抓取结果更新影片类型判定
    if cid_with_dvdid:
        titles = [all_info[key].title for key in source_crawler_keys if key in all_info]
        if any(titles):
            movie.dvdid = None
            all_info = {k: v for k, v in all_info.items() if k in source_crawler_keys}
        else:
            logger.debug(f'自动更正影片数据源类型: {movie.dvdid} ({movie.cid}): {fallback_source}')
            movie.data_src = fallback_source
            movie.cid = None
            all_info = {k: v for k, v in all_info.items() if k not in source_crawler_keys}
    # 删除all_info中键名中的'web.'
    all_info = {k.removeprefix('web.'):v for k,v in all_info.items()}
    return all_info


def info_summary(movie: Movie, all_info: Dict[str, MovieInfo], artwork=None):
    """汇总多个来源的在线数据生成最终数据"""
    from javsp.stills_select import normalize_urls

    final_info = MovieInfo(movie)
    field_sources = {}
    ########## 部分字段配置了专门的选取逻辑，先处理这些字段 ##########
    # genre
    javdb = all_info.get('javdbfix')
    if javdb and javdb.genre:
        final_info.genre = javdb.genre
        field_sources['genre'] = ['javdbfix']

    ########## 移除所有抓取器数据中，标题尾部的女优名 ##########
    if Cfg().summarizer.title.remove_trailing_actor_name:
        for name, data in all_info.items():
            data.title = remove_trail_actor_in_title(data.title, data.actress)
    ########## 然后检查所有字段，如果某个字段还是默认值，则按照优先级选取数据 ##########
    # parser直接更新了all_info中的项目，而初始all_info是按照优先级生成的，已经符合配置的优先级顺序了
    # 按照优先级取出各个爬虫获取到的信息
    attrs = [i for i in dir(final_info) if not i.startswith('_')]
    covers, big_covers, preview_pics = [], [], []
    preview_pic_groups = []

    def append_unique_urls(target, incoming):
        from javsp.artwork_validation import candidate_url
        if isinstance(incoming, str):
            incoming = [incoming]
        if not isinstance(incoming, (list, tuple)):
            return
        for url in incoming:
            url = candidate_url(url)
            if url and url not in target:
                target.append(url)
    for name, data in all_info.items():
        absorbed = []
        # 遍历所有属性，如果某一属性当前值为空而爬取的数据中含有该属性，则采用爬虫的属性
        for attr in attrs:
            incoming = getattr(data, attr)
            current = getattr(final_info, attr)
            if attr == 'cover':
                if incoming and (incoming not in covers):
                    covers.append(incoming)
                    absorbed.append(attr)
            elif attr == 'big_cover':
                if incoming and (incoming not in big_covers):
                    big_covers.append(incoming)
                    absorbed.append(attr)
            elif attr == 'preview_pics':
                before = len(preview_pics)
                append_unique_urls(preview_pics, incoming)
                if len(preview_pics) > before:
                    absorbed.append(attr)
                group_urls = normalize_urls(incoming)
                if group_urls:
                    preview_pic_groups.append({'source': name, 'urls': group_urls})
            elif attr == 'uncensored':
                if (current is None) and (incoming is not None):
                    setattr(final_info, attr, incoming)
                    absorbed.append(attr)
            else:
                if (not current) and (incoming):
                    setattr(final_info, attr, incoming)
                    absorbed.append(attr)
        if absorbed:
            for field in absorbed:
                field_sources.setdefault(field,[]).append(name)
            logger.debug(f"从'{name}'中获取了字段: " + ' '.join(absorbed))
    # 使用网站的番号作为番号
    if Cfg().crawler.respect_site_avid:
        id_weight = {}
        for name, data in all_info.items():
            if data.title:
                if movie.dvdid:
                    id_weight.setdefault(data.dvdid, []).append(name)
                else:
                    id_weight.setdefault(data.cid, []).append(name)
        # 根据权重选择最终番号
        if id_weight:
            id_weight = {k:v for k, v in sorted(id_weight.items(), key=lambda x:len(x[1]), reverse=True)}
            final_id = list(id_weight.keys())[0]
            field_sources['dvdid' if movie.dvdid else 'cid']=list(id_weight[final_id])
            if movie.dvdid:
                final_info.dvdid = final_id
            else:
                final_info.cid = final_id
    # javdb封面有水印，优先采用其他站点的封面
    javdb_cover = getattr(javdb, 'cover', None)
    if javdb_cover and javdb_cover in covers:
        policy = Cfg().crawler.use_javdb_cover
        if policy in ('fallback', 'no'):
            covers.remove(javdb_cover)
            if policy == 'fallback':
                covers.append(javdb_cover)

    setattr(final_info, 'covers', covers)
    setattr(final_info, 'big_covers', big_covers)
    setattr(final_info, 'preview_pics', preview_pics)
    setattr(final_info, 'preview_pic_groups', preview_pic_groups)
    # 对cover和big_cover赋值，避免后续检查必须字段时出错
    if covers:
        final_info.cover = covers[0]
    if big_covers:
        final_info.big_cover = big_covers[0]
    ########## 部分字段放在最后进行检查 ##########
    # 特殊的 genre
    if final_info.genre is None:
        final_info.genre = []
    if movie.hard_sub:
        final_info.genre.append('内嵌字幕')
    if movie.uncensored:
        final_info.genre.append('无码流出/破解')

    # 女优别名固定
    if Cfg().crawler.normalize_actress_name:
        if final_info.actress:
            final_info.actress = list(dict.fromkeys(resolve_alias(name) for name in final_info.actress))
        if final_info.actress_pics:
            pictures = {}
            for name, url in final_info.actress_pics.items():
                canonical = resolve_alias(name)
                if url and not pictures.get(canonical):
                    pictures[canonical] = url
            final_info.actress_pics = pictures

    if artwork is not None:
        required = Cfg().crawler.required_keys
        if ('cover' in required and not final_info.cover) or ('big_cover' in required and not final_info.big_cover):
            candidate = next(artwork.urls('cover'), None)
            if candidate:
                for key in ('cover', 'big_cover'):
                    if not getattr(final_info, key):
                        setattr(final_info, key, candidate)
                        field_sources[key] = ['AVMOO']
        if 'preview_pics' in required and not final_info.preview_pics:
            final_info.preview_pics = list(artwork.urls('stills'))
            if final_info.preview_pics:
                field_sources['preview_pics'] = ['AVMOO']

    # 检查是否所有必需的字段都已经获得了值
    missing = [attr for attr in Cfg().crawler.required_keys if not getattr(final_info, attr, None)]
    if missing:
        labels = {
            'dvdid': '番号', 'cid': 'CID', 'url': 'URL', 'plot': '剧情',
            'cover': '封面', 'big_cover': '高清封面', 'genre': '类型', 'score': '评分',
            'title': '标题', 'ori_title': '原始标题', 'magnet': '下载链接', 'serial': '系列',
            'actress': '演员', 'director': '导演', 'duration': '时长', 'producer': '制作商',
            'publisher': '发行商', 'publish_date': '发行日期', 'preview_pics': '剧照',
            'preview_video': '预告片',
        }
        fields = '、'.join(labels.get(attr, attr) for attr in missing)
        raise ValueError(f'资料汇总失败：所有数据源均未取得必需字段：{fields}。请检查数据源及预设中的“抓取成功必需字段”')
    # 必需字段均已获得了值：将最终的数据附加到movie
    movie.info = final_info
    final_info.field_sources=field_sources
    return True

def generate_names(movie: Movie):
    """按照模板生成相关文件的文件名"""

    def legalize_path(path: str):
        """
            Windows下文件名中不能包含换行 #467
            所以这里对文件路径进行合法化
        """
        return ''.join(c for c in path if c not in {'\n'})

    info = movie.info
    # 准备用来填充命名模板的字典
    d = info.get_info_dic()

    if info.actress and len(info.actress) > Cfg().summarizer.path.max_actress_count:
        logging.debug('女优人数过多，按配置保留了其中的前n个: ' + ','.join(info.actress))
        actress = info.actress[:Cfg().summarizer.path.max_actress_count] + ['…']
    else:
        actress = info.actress
    d['actress'] = ','.join(actress) if actress else Cfg().summarizer.default.actress

    # 保存label供后面判断裁剪图片的方式使用
    setattr(info, 'label', d['label'].upper())
    # 处理字段：替换不能作为文件名的字符，移除首尾的空字符
    for k, v in d.items():
        d[k] = replace_illegal_chars(v.strip())

    # 生成nfo文件中的影片标题
    nfo_title = Cfg().summarizer.nfo.title_pattern.format(**d)
    setattr(info, 'nfo_title', nfo_title)

    # 使用字典填充模板，生成相关文件的路径（多分片影片要考虑CD-x部分）
    cdx = '' if len(movie.files) <= 1 else '-CD1'
    if hasattr(info, 'title_break'):
        title_break = info.title_break
    else:
        title_break = split_by_punc(d['title'])
    if hasattr(info, 'ori_title_break'):
        ori_title_break = info.ori_title_break
    else:
        ori_title_break = split_by_punc(d['rawtitle'])
    copyd = d.copy()

    def legalize_info():
        if movie.save_dir != None:
            movie.save_dir = legalize_path(movie.save_dir)
        if movie.nfo_file != None:
            movie.nfo_file = legalize_path(movie.nfo_file)
        if movie.fanart_file != None:
            movie.fanart_file = legalize_path(movie.fanart_file)
        if movie.poster_file != None:
            movie.poster_file = legalize_path(movie.poster_file)
        if d['title'] != copyd['title']:
            logger.info(f"自动截短标题为:\n{copyd['title']}")
        if d['rawtitle'] != copyd['rawtitle']:
            logger.info(f"自动截短原始标题为:\n{copyd['rawtitle']}")
        return

    copyd['num'] = copyd['num'] + movie.attr_str
    longest_ext = max((os.path.splitext(i)[1] for i in movie.files), key=len)
    for end in range(len(ori_title_break), 0, -1):
        copyd['rawtitle'] = replace_illegal_chars(''.join(ori_title_break[:end]).strip())
        for sub_end in range(len(title_break), 0, -1):
            copyd['title'] = replace_illegal_chars(''.join(title_break[:sub_end]).strip())
            if Cfg().summarizer.move_files:
                save_dir = os.path.normpath(Cfg().summarizer.path.output_folder_pattern.format(**copyd)).strip()
                basename = os.path.normpath(Cfg().summarizer.path.basename_pattern.format(**copyd)).strip()
            else:
                # 如果不整理文件，则保存抓取的数据到当前目录
                save_dir = os.path.dirname(movie.files[0])
                filebasename = os.path.basename(movie.files[0])
                ext = os.path.splitext(filebasename)[1]
                basename = filebasename.replace(ext, '')
            long_path = os.path.join(save_dir, basename+longest_ext)
            remaining = get_remaining_path_len(os.path.abspath(long_path))
            if remaining > 0:
                movie.save_dir = save_dir
                movie.basename = basename
                movie.nfo_file = os.path.join(save_dir, Cfg().summarizer.nfo.basename_pattern.format(**copyd) + '.nfo')
                movie.fanart_file = os.path.join(save_dir, Cfg().summarizer.fanart.basename_pattern.format(**copyd) + '.jpg')
                movie.poster_file = os.path.join(save_dir, Cfg().summarizer.cover.basename_pattern.format(**copyd) + '.jpg')
                return legalize_info()
    else:
        # 以防万一，当整理路径非常深或者标题起始很长一段没有标点符号时，硬性截短生成的名称
        copyd['title'] = copyd['title'][:remaining]
        copyd['rawtitle'] = copyd['rawtitle'][:remaining]
        # 如果不整理文件，则保存抓取的数据到当前目录
        if not Cfg().summarizer.move_files:
            save_dir = os.path.dirname(movie.files[0])
            filebasename = os.path.basename(movie.files[0])
            ext = os.path.splitext(filebasename)[1]
            basename = filebasename.replace(ext, '')
        else:
            save_dir = os.path.normpath(Cfg().summarizer.path.output_folder_pattern.format(**copyd)).strip()
            basename = os.path.normpath(Cfg().summarizer.path.basename_pattern.format(**copyd)).strip()
        movie.save_dir = save_dir
        movie.basename = basename

        movie.nfo_file = os.path.join(save_dir, Cfg().summarizer.nfo.basename_pattern.format(**copyd) + '.nfo')
        movie.fanart_file = os.path.join(save_dir, Cfg().summarizer.fanart.basename_pattern.format(**copyd) + '.jpg')
        movie.poster_file = os.path.join(save_dir, Cfg().summarizer.cover.basename_pattern.format(**copyd) + '.jpg')

        return legalize_info()

def reviewMovieID(all_movies, root):
    """人工检查每一部影片的番号"""
    count = len(all_movies)
    logger.info('进入手动模式检查番号: ')
    for i, movie in enumerate(all_movies, start=1):
        id = repr(movie)[7:-2]
        print(f'[{i}/{count}]\t{Fore.LIGHTMAGENTA_EX}{id}{Style.RESET_ALL}, 对应文件:')
        relpaths = [os.path.relpath(i, root) for i in movie.files]
        print('\n'.join(['  '+i for i in relpaths]))
        s = prompt("回车确认当前番号，或直接输入更正后的番号（如'ABC-123'或'cid:sqte00300'）", "更正后的番号")
        if not s:
            logger.info(f"已确认影片番号: {','.join(relpaths)}: {id}")
        else:
            s = s.strip()
            s_lc = s.lower()
            if s_lc.startswith(('cid:', 'cid=')):
                new_movie = Movie(cid=s_lc[4:])
                new_movie.data_src = 'cid'
                new_movie.files = movie.files
            elif s_lc.startswith('fc2'):
                new_movie = Movie(s)
                new_movie.data_src = 'fc2'
                new_movie.files = movie.files
            else:
                new_movie = Movie(s)
                new_movie.data_src = 'normal'
                new_movie.files = movie.files
            all_movies[i-1] = new_movie
            new_id = repr(new_movie)[7:-2]
            logger.info(f"已更正影片番号: {','.join(relpaths)}: {id} -> {new_id}")
        print()


SUBTITLE_MARK_FILE = Image.open(os.path.abspath(resource_path('image/sub_mark.png')))
UNCENSORED_MARK_FILE = Image.open(os.path.abspath(resource_path('image/unc_mark.png')))

def process_poster(movie: Movie, output=None):
    from PIL import ImageOps
    from javsp.poster_crop import crop_poster

    def should_use_ai_crop_match(label):
        for pattern in Cfg().summarizer.cover.crop.on_id_pattern:
            if re.match(pattern, label):
                return True
        return False

    crop_engine = None
    if movie.info.uncensored or movie.data_src == 'fc2' or should_use_ai_crop_match(movie.info.label.upper()):
        crop_engine = Cfg().summarizer.cover.crop.engine
    with Image.open(movie.fanart_file) as fanart_image:
        oriented = ImageOps.exif_transpose(fanart_image)
        if crop_engine:
            fanart_cropped = get_cropper(crop_engine).crop(oriented)
        else:
            fanart_cropped = crop_poster(oriented)

    if Cfg().summarizer.cover.add_label:
        if movie.hard_sub:
            fanart_cropped = add_label_to_poster(fanart_cropped, SUBTITLE_MARK_FILE, LabelPostion.BOTTOM_RIGHT)
        if movie.uncensored:
            fanart_cropped = add_label_to_poster(fanart_cropped, UNCENSORED_MARK_FILE, LabelPostion.BOTTOM_LEFT)
    if output is None:
        fanart_cropped.save(movie.poster_file)
    else:
        image_format = Image.registered_extensions()[os.path.splitext(movie.poster_file)[1].lower()]
        fanart_cropped.save(output, format=image_format)

def RunNormalMode(all_movies, backfill=None):
    """普通整理模式"""
    try:
        from javsp.resource_release import release_and_log as release_media_pages
    except Exception:  # noqa: BLE001 - diagnostics must never break scraping
        def release_media_pages(paths, **kwargs):
            return {'supported': False, 'released': 0, 'bytes': 0}

    def check_step(result, msg='步骤错误'):
        """检查一个整理步骤的结果，并负责更新tqdm的进度"""
        if result:
            inner_bar.update()
        else:
            raise Exception(msg + '\n')

    from concurrent.futures import ThreadPoolExecutor
    from pathlib import Path
    from copy import copy
    from contextlib import ExitStack
    from tempfile import TemporaryDirectory
    from requests import RequestException
    import threading
    import uuid

    def still_download_workers():
        """Bounded still download pool: env-tunable 1..4, damped on low resources."""
        raw = os.environ.get('JAVSP_STILL_DOWNLOAD_WORKERS', '').strip()
        try:
            value = int(raw) if raw else 2
        except ValueError:
            value = 2
        value = max(1, min(4, value))
        value = min(value, max(1, os.cpu_count() or 2))
        try:
            with open('/proc/meminfo', encoding='ascii') as stream:
                for line in stream:
                    if line.startswith('MemAvailable:'):
                        if int(line.split()[1]) * 1024 < 384 * 1024 * 1024:
                            value = 1
                        break
        except (OSError, ValueError, IndexError):
            pass
        for name in ('/sys/fs/cgroup/memory.max', '/sys/fs/cgroup/memory/memory.limit_in_bytes'):
            try:
                with open(name, encoding='ascii') as stream:
                    limit = stream.read().strip()
            except OSError:
                continue
            if limit.isdigit() and int(limit) < 1024 * 1024 * 1024:
                value = 1
            break
        return value

    class ThreadSafeBar:
        """tqdm is not thread-safe; cover and still workers share one bar."""
        def __init__(self, bar):
            self._bar = bar
            self._lock = threading.Lock()

        def set_description(self, *args, **kwargs):
            with self._lock:
                return self._bar.set_description(*args, **kwargs)

        def update(self, n=1):
            with self._lock:
                return self._bar.update(n)

        def close(self):
            with self._lock:
                return self._bar.close()

    def translate_info(translated):
        try:
            return translate_movie_info(translated)
        except (ValueError, RequestException, KeyError, IndexError, TypeError, TimeoutError) as exc:
            logger.warning('翻译请求或响应处理失败（%s）', type(exc).__name__)
            return False

    def copy_info(info):
        from javsp_web import movie_copy

        timeout = Cfg().network.timeout
        network = {
            'proxy_server': str(Cfg().network.proxy_server) if Cfg().network.proxy_server else None,
            'timeout': timeout.total_seconds() if hasattr(timeout, 'total_seconds') else timeout,
        }
        engines = getattr(Cfg().translator, 'translation_engines', None)
        if engines is None:
            engine = getattr(Cfg().translator, 'engine', None)
            engines = [engine] if engine is not None else []
        extra = {}
        if configured_crawlers is not None:
            extra['crawlers'] = copy_crawlers
        if runtime_copy_config is not None:
            extra['config'] = runtime_copy_config
        return movie_copy.apply_to_info(info, info.dvdid or info.cid,
                                        network=network, translate=copy_translate, engines=engines, **extra)

    def apply_manual_copy(info, copy_result=None):
        if not os.environ.get('JAVSP_WEB_DATA_DIR'):
            return False
        try:
            from javsp_web import manual_copy
        except ImportError:
            return False

        record = manual_copy.get(info.dvdid or info.cid)
        if not record and info.dvdid and info.cid:
            record = manual_copy.get(info.cid)
        if not record and info.dvdid:
            # An NFO written before numeric prefixes were kept may be keyed MIUM-1436.
            plain = str(info.dvdid)
            if plain[:1].isdigit():
                stripped = plain.lstrip('0123456789').lstrip('-_ ')
                if stripped and stripped != plain:
                    record = manual_copy.get(stripped)
        if not record:
            return False
        fetched = bool(copy_result and copy_result.get('source')
                       and copy_result.get('status') in {'success', 'translated', 'translation_failed'})
        changed = False
        if record.get('title'):
            info.title = str(record['title'])
            # Manual title protection never changes the scrape-owned originaltitle.
            for attr in ('title_break', 'ori_title_break'):
                if hasattr(info, attr):
                    delattr(info, attr)
            changed = True
        if record.get('plot'):
            source_plot = info.plot
            info.plot = str(record['plot'])
            if fetched and source_plot and getattr(info, 'ori_plot', None) is None:
                info.ori_plot = source_plot
            changed = True
        return changed

    def fetch_cover(info, target, transaction, artwork):
        inner_bar.set_description('下载封面图片')
        progress_event('images', done=0, total=1, kind='cover', status='downloading')
        try:
            options = {'fallback': artwork.urls('cover')} if artwork is not None else {}
            if Cfg().summarizer.cover.highres:
                options['big_covers'] = info.big_covers or ()
            cover_dl = download_cover(info.covers, target, dvdid=info.dvdid or info.cid,
                                      transaction=transaction, **options)
        except Exception as e:
            progress_event('images', done=0, total=1, kind='cover', status='failed', error=str(e))
            logger.warning('下载封面图片失败，继续整理影片: %s', e)
            return None
        return cover_dl

    def fetch_stills(info, directory, transaction, artwork):
        from javsp.artwork_validation import StillDuplicates, still_signature, valid_artwork
        from javsp.stills_select import (FILL_ADOPT, FILL_NEXT, fill_verdict, primary_selection,
                                         rank_groups, untried_urls)

        if not Cfg().summarizer.extra_fanarts.enabled:
            return 0
        inner_bar.set_description('下载剧照')
        seen = StillDuplicates()
        # Download one source group only.  The flat preview list mixes the same
        # stills from several crawlers, so it must not decide the download order.
        groups = rank_groups(getattr(info, 'preview_pic_groups', None) or [])
        if not groups:
            groups = rank_groups([{'urls': info.preview_pics or []}])
        # The recorded selection wins over the ranked groups so a retry scans
        # the stills actually published last time; unfiltered crawl results do not.
        primary, backups = primary_selection(getattr(info, 'preview_pics', None) or [], groups)
        gallery = Path(directory) / 'extrafanart'
        from_artwork = False
        if not primary and artwork is not None and not any(
                valid_artwork(path) for path in gallery.glob('*') if path.is_file()):
            primary = list(artwork.urls('stills'))
            from_artwork = True
        history = list(primary)
        total = len(primary)
        done = 0
        tried = set()
        published_paths = []
        interval = Cfg().summarizer.extra_fanarts.scrap_interval.total_seconds()
        state_lock = threading.Lock()
        # scrap_interval is the configured spacing between request starts; the
        # pacer keeps that promise while downloads overlap in the bounded pool.
        pace_lock = threading.Lock()
        next_start = [0.0]
        from time import monotonic as monotonic_clock

        def pace():
            if interval <= 0:
                return
            with pace_lock:
                slot = max(monotonic_clock(), next_start[0])
                next_start[0] = slot + interval
            delay = slot - monotonic_clock()
            if delay > 0:
                time.sleep(delay)

        def event(index, status, **extra):
            with state_lock:
                snapshot = done
            progress_event('images', done=snapshot, total=total, kind='fanart', status=status, current=index + 1, **extra)

        def download_staged(index, url):
            """Fetch one still into the transaction stage; never publishes it yet.

            The network transfer, image validation and duplicate feature
            signature all run inside the bounded worker pool.  Publishing stays
            deterministic: the caller commits positions in index order so the
            de-duplication verdict is identical to the previous serial loop.
            """
            target = gallery / f'{index}.png'
            event(index, 'downloading')
            pace()
            staged = transaction.stage / f'still-{index}-{uuid.uuid4().hex}.png'
            try:
                # The staged path is private to this attempt, so the download is
                # always accepted here; the duplicate verdict runs on the staged
                # file in candidate index order inside publish_staged.
                download(url, str(staged), transaction=None, accept=lambda _path: True)
                still_signature(staged)
            except Exception as exc:
                staged.unlink(missing_ok=True)
                logger.warning('下载剧照 %d/%d 失败：%s', index + 1, total, exc)
                return index, url, target, None, str(exc) or type(exc).__name__
            return index, url, target, staged, None

        def publish_staged(index, url, staged, target):
            nonlocal done
            try:
                accepted = seen.add(staged)
            except Exception as exc:
                staged.unlink(missing_ok=True)
                logger.warning('下载剧照 %d/%d 失败：%s', index + 1, total, exc)
                return str(exc) or type(exc).__name__
            if not accepted:
                staged.unlink(missing_ok=True)
                event(index, 'duplicate')
                return ''
            try:
                with transaction.image_partial(target) as partial:
                    os.replace(staged, partial)
                    transaction.publish_image(partial, target)
            except Exception as exc:
                staged.unlink(missing_ok=True)
                logger.warning('下载剧照 %d/%d 失败：%s', index + 1, total, exc)
                return str(exc) or type(exc).__name__
            history[index] = url
            done += 1
            published_paths.append(str(target))
            event(index, 'completed', path=str(target))
            return None

        def publish(index, url):
            _, _, target, staged, error = download_staged(index, url)
            if error is not None:
                return error
            return publish_staged(index, url, staged, target)

        def fill_group(urls, missing):
            started_with = done
            attempted = failures = 0
            used = []
            for _, url in untried_urls(urls, tried):
                if not missing:
                    break
                tried.add(url)
                attempted += 1
                index, failure = missing[0]
                result = publish(index, url)
                if result is None:
                    missing.pop(0)
                    used.append(url)
                elif result == '':
                    continue
                else:
                    failures += 1
                    missing[0] = (index, str(result))
            return fill_verdict(missing, attempted, failures, started_with, used), used

        def fill_missing(missing):
            """Fill failed positions from later groups; skip groups with nothing new to try."""
            for urls in [group['urls'] for group in backups]:
                verdict, used = fill_group(urls, missing)
                if verdict == FILL_ADOPT:
                    return [], used
                if verdict != FILL_NEXT:
                    return missing, None
            if missing and artwork is not None and not from_artwork:
                verdict, used = fill_group(list(artwork.urls('stills')), missing)
                if verdict == FILL_ADOPT:
                    return [], used
            return missing, None

        existing = {index for index in range(total) if valid_artwork(gallery / f'{index}.png')}
        for index in sorted(existing):
            seen.add(gallery / f'{index}.png')
        done = len(existing)
        for index in sorted(existing):
            event(index, 'completed', path=str(gallery / f'{index}.png'))
        fresh = {index for index, _ in untried_urls(primary, tried)}
        tried.update(primary)
        pending = [(index, url) for index, url in enumerate(primary)
                   if index in fresh and index not in existing]
        missing = []
        if pending:
            workers = min(still_download_workers(), len(pending))
            if workers <= 1:
                staged_results = [download_staged(index, url) for index, url in pending]
            else:
                with ThreadPoolExecutor(max_workers=workers, thread_name_prefix='still-downloads') as pool:
                    futures = [pool.submit(download_staged, index, url) for index, url in pending]
                    # Publish in candidate order so dedupe/publish stay deterministic.
                    staged_results = [future.result() for future in futures]
            for index, url, target, staged, error in staged_results:
                if error is not None:
                    missing.append((index, error))
                    continue
                failure = publish_staged(index, url, staged, target)
                if failure:
                    missing.append((index, failure))
        missing, adopted = fill_missing(missing)
        if adopted is not None:
            # The first group produced nothing usable: the fallback group is what
            # this movie actually publishes, so its size replaces the candidate size.
            history = list(adopted)
            total = done = len(history)
            progress_event('images', done=done, total=total, kind='fanart')
        for index, failure in missing:
            event(index, 'failed', error=failure)
        info.preview_pics = history
        check_step(True)
        if published_paths:
            release_media_pages(published_paths, operation='stills_processing',
                                roots=[str(gallery.parent), str(gallery)])
        progress_event('image_processing', kind='stills', status='completed',
                       count=len(published_paths), failed=len(missing))
        return done

    outer_bar = tqdm(all_movies, desc='整理影片', ascii=True, leave=False, disable=progress_enabled())
    copy_config = getattr(Cfg(), 'copywriting', None)
    configured_crawlers = getattr(copy_config, 'copy_crawlers', None)
    copy_crawlers = list(configured_crawlers) if configured_crawlers is not None else ['dmm', 'jav321']
    copy_enabled = bool(getattr(copy_config, 'fetch', False)) and bool(copy_crawlers)
    copy_translate = bool(getattr(copy_config, 'translate', False))
    try:
        dump = getattr(Cfg(), 'model_dump', None)
        runtime_copy_config = dump(mode='json') if callable(dump) else None
    except (AttributeError, TypeError, ValueError):
        runtime_copy_config = None
    translator_engines = getattr(Cfg().translator, 'translation_engines', None)
    if translator_engines is None:
        engine = getattr(Cfg().translator, 'engine', None)
        translator_engines = [engine] if engine is not None else []
    translation_enabled = bool(
        getattr(Cfg().translator, 'ai_enabled', False) or translator_engines
    ) and not (copy_enabled and copy_translate)
    total_step = 6
    if copy_enabled:
        total_step += 1
    if translation_enabled:
        total_step += 1
    if Cfg().summarizer.extra_fanarts.enabled:
        total_step += 1

    return_movies = []
    failed_movies = []
    for movie_index, movie in enumerate(outer_bar, start=1):
        inner_bar = None
        resources = ExitStack()
        subtitle_messages = []
        try:
            # 初始化本次循环要整理影片任务
            filenames = [os.path.split(i)[1] for i in movie.files]
            logger.info('正在整理: ' + ', '.join(filenames))
            progress_event('movie', status='running', index=movie_index, total=len(all_movies), files=filenames)
            progress_event('metadata', dvdid=movie.dvdid or movie.cid)
            inner_bar = ThreadSafeBar(tqdm(total=total_step, desc='步骤', ascii=True, leave=False, disable=progress_enabled()))
            # 依次执行各个步骤
            inner_bar.set_description(f'启动并发任务')
            crawler_total = len(Cfg().crawler.selection.get(movie.data_src, Cfg().crawler.selection.get(fallback_media_type_id(), [])))
            progress_event('concurrent', done=0, total=crawler_total)
            ai_enabled = getattr(Cfg().crawler, 'ai_enabled', False)
            ai_fallback = getattr(Cfg().crawler, 'ai_fallback_only', True)
            if ai_enabled:
                from javsp_web.ai_scrape import enabled as ai_available, scrape_movie as ai_scrape_movie
                ai_enabled = ai_available()
            all_info = {} if ai_enabled and not ai_fallback else parallel_crawler(movie, inner_bar)
            plugin_stage = None
            if os.environ.get('JAVSP_WEB_DATA_DIR') and (not ai_enabled or ai_fallback):
                from javsp_web.sakura_scrape import collect

                plugin_info, plugin_stage = collect(movie, resources, progress_event)
                if plugin_info:
                    all_info = {**plugin_info, **all_info}
            if ai_enabled and (not ai_fallback or not all_info or any(
                not any(getattr(info, field, None) for info in all_info.values())
                for field in Cfg().crawler.required_keys
            )):
                progress_event('crawler', name='AI 刮削', status='running')
                try:
                    ai_info = ai_scrape_movie(movie, read_proxy())
                    all_info['ai'] = ai_info
                    progress_event('crawler', name='AI 刮削', status='success')
                except Exception as exc:
                    progress_event('crawler', name='AI 刮削', status='failed', reason=str(exc))
                    raise ValueError(f'AI 刮削失败：{exc}') from exc
            progress_event('concurrent', done=crawler_total, total=crawler_total)
            msg = f'为其配置的{crawler_total}个抓取器均未获取到影片信息'
            check_step(all_info, msg)

            inner_bar.set_description('汇总数据')
            progress_event('summary', done=0, total=1)
            artwork = None
            if getattr(Cfg().summarizer.cover, 'sakura_fallback', False):
                from javsp.sakura_artwork import SakuraArtwork
                artwork = SakuraArtwork(movie.dvdid or movie.cid, proxies=read_proxy())
            has_required_keys = info_summary(movie, all_info, artwork) if artwork is not None else info_summary(movie, all_info)
            check_step(has_required_keys, '资料汇总失败：缺少抓取成功必需字段')
            progress_event('summary', done=1, total=1)

            copy_result = None
            if copy_enabled:
                inner_bar.set_description('抓取影片文案')
                progress_event('copy', status='running')
                try:
                    copy_result = copy_info(movie.info)
                except Exception:
                    logger.warning('影片文案处理失败，保留原有资料并继续', exc_info=True)
                    copy_result = {'status': 'failed', 'source': '', 'source_url': '', 'title': '', 'plot': '',
                                   'translated': False, 'error': 'DMM/FANZA 文案处理失败，已保留原有资料。'}
                progress_event('copy', **copy_result)
                if copy_result.get('status') == 'failed':
                    logger.warning('DMM/FANZA 文案抓取失败，保留原有资料并继续：%s', copy_result.get('error'))
                elif copy_result.get('status') == 'translation_failed':
                    logger.warning('影片文案翻译失败，保留日文原文并继续：%s', copy_result.get('error'))
                elif copy_result.get('error'):
                    logger.warning('部分影片文案翻译失败，保留对应日文：%s', copy_result.get('error'))
                check_step(True)

            web_job = bool(os.environ.get('JAVSP_WEB_DATA_DIR'))
            subtitle_enabled = web_job and Cfg().summarizer.download_subtitles
            if subtitle_enabled:
                from javsp_web.subtitles import sync_subtitles

                subtitle_stage = resources.enter_context(TemporaryDirectory(prefix='javsp-artwork-'))
                executor = resources.enter_context(ThreadPoolExecutor(max_workers=1))
                progress_event('subtitle_running')
                subtitles = executor.submit(sync_subtitles, [(movie.info.dvdid or movie.info.cid, list(movie.files))], staging=subtitle_stage)
            if translation_enabled:
                translated = copy(movie.info)
                if translate_info(translated):
                    movie.info = translated
                else:
                    message = '影片信息翻译失败，保留原文并继续刮削'
                    logger.warning(message)
                    progress_event('notice', message=message)
                check_step(True)
            # Field-level manual markers win only for the fields the user edited.
            # Japanese originaltitle/originalplot stay owned by the scrape.
            if apply_manual_copy(movie.info, copy_result):
                progress_event('notice', message='已保留人工编辑的影片文案')
            if backfill:
                movie.info.dvdid = backfill['dvdid']
                movie.info.title = backfill['title']
                for field in ('actress', 'genre'):
                    if backfill[field]:
                        setattr(movie.info, field, list(dict.fromkeys(backfill[field])))
                if cover := backfill['cover']:
                    movie.info.cover = cover
                    movie.info.big_cover = None
                    movie.info.covers = [cover]
                    movie.info.big_covers = []
            def publish_image_sources(selected=None):
                from javsp.stills_select import public_groups, rank_groups

                cover_urls = list(movie.info.big_covers or []) + list(movie.info.covers or [])
                groups = rank_groups(getattr(movie.info, 'preview_pic_groups', None) or [])
                if not groups:
                    groups = rank_groups([{'urls': movie.info.preview_pics or []}])
                if plugin_stage is not None:
                    from javsp_web.sakura_scrape import public_images

                    cover_urls = public_images(cover_urls, plugin_stage)
                    groups = public_groups(groups, lambda urls: public_images(urls, plugin_stage))
                if selected is None:
                    stills = list(groups[0]['urls']) if groups else []
                else:
                    stills = list(selected)
                    if plugin_stage is not None:
                        stills = public_images(stills, plugin_stage)
                fanart_source = None
                try:
                    from javsp.fanart_select import describe
                    from javsp.artwork_validation import valid_artwork
                    from javsp.organization import manual_fanart_protected

                    if movie.fanart_file and valid_artwork(movie.fanart_file):
                        fanart_source = describe(movie.info.cover, movie.fanart_file,
                                                 manual=manual_fanart_protected(Path(movie.fanart_file).parent))
                except (OSError, ValueError):
                    fanart_source = None
                progress_event('image_sources', cover_urls=cover_urls, preview_pics=stills,
                               preview_pic_groups=groups, fanart_source=fanart_source)

            publish_image_sources()

            progress_event(
                'metadata',
                dvdid=movie.info.dvdid or movie.info.cid,
                title=movie.info.title,
                actress=movie.info.actress or [],
                director=movie.info.director,
                producer=movie.info.producer,
                publisher=movie.info.publisher,
                publish_date=movie.info.publish_date,
                series=getattr(movie.info, 'serial', None),
                field_sources=getattr(movie.info,'field_sources',{}),
                plot=getattr(movie.info, 'plot', None),
                score=getattr(movie.info, 'score', None),
                duration=getattr(movie.info, 'duration', None),
                genre=getattr(movie.info, 'genre_norm', None) or getattr(movie.info, 'genre', None),
            )

            generate_names(movie)
            check_step(movie.save_dir, '无法按命名规则生成目标文件夹')
            from javsp.organization import MovieTransaction, manual_fanart_preserved, manual_poster_preserved
            policy = Cfg().summarizer.existing_file_policy
            with MovieTransaction(movie, policy if Cfg().summarizer.move_files else 'always') as transaction:
                if Cfg().summarizer.move_files and not movie.prepare_organization(policy):
                    progress_event('output', save_dir=transaction.final_path(movie.save_dir), fanart_file=transaction.final_path(movie.fanart_file), poster_file=transaction.final_path(movie.poster_file))
                    return_movies.append(movie)
                    progress_event('movie', status='completed', index=movie_index, total=len(all_movies), title=movie.info.title, retained_existing=True)
                    continue
                transaction.stage_assets()
                # A manual editor writes this sidecar next to the poster.  Keep
                # the user's cover while still refreshing metadata and stills.
                manual_poster = manual_poster_preserved(transaction.final_path(movie.save_dir), movie.poster_file)
                manual_fanart = manual_fanart_preserved(transaction.final_path(movie.save_dir), movie.fanart_file)
                progress_event('output', save_dir=transaction.final_path(movie.save_dir), fanart_file=movie.fanart_file,
                               poster_file=movie.poster_file, live_images=True)

                from javsp.artwork_validation import valid_artwork, validate_image

                # The still gallery downloads (network + image feature work) do
                # not depend on the cover/poster result, so its bounded pool
                # starts here and overlaps cover download and poster processing.
                # Positions still publish in candidate index order inside
                # fetch_stills, and queued films never reach this block.
                stills_future = None
                stills_pool = None
                if Cfg().summarizer.extra_fanarts.enabled:
                    stills_pool = ThreadPoolExecutor(max_workers=1, thread_name_prefix='still-pipeline')
                    stills_future = stills_pool.submit(fetch_stills, movie.info, transaction.final_path(movie.save_dir), transaction.tx, artwork)
                try:
                    if manual_fanart:
                        # The user's wide fanart is the source of record.  Keep it
                        # byte-for-byte and only fill a missing poster from it.
                        logger.info('检测到人工横版主图标记，保留现有横版主图：%s', movie.fanart_file)
                        progress_event('images', done=1, total=1, kind='cover', status='completed',
                                       path=movie.fanart_file, manual_fanart=True)
                        inner_bar.update()
                        if not valid_artwork(movie.poster_file):
                            try:
                                with transaction.tx.image_partial(movie.poster_file) as partial:
                                    process_poster(movie, output=partial)
                                    validate_image(partial)
                                    transaction.tx.publish_image(partial, movie.poster_file)
                            except Exception as e:
                                logger.warning('从人工横版主图生成海报失败，保留现有封面: %s', e)
                            else:
                                progress_event('images', done=1, total=1, kind='cover', status='completed',
                                               path=movie.poster_file, manual_fanart=True)
                    elif manual_poster:
                        # The user's manual crop/rotation is the cover of record.
                        # Skipping fetch_cover also leaves the existing fanart source
                        # untouched; stills are refreshed by fetch_stills below.
                        logger.info('检测到人工封面调整标记，保留现有海报：%s', movie.poster_file)
                        progress_event('images', done=1, total=1, kind='cover', status='completed',
                                       path=movie.poster_file, manual_cover=True)
                        inner_bar.update()
                    else:
                        cover_dl = fetch_cover(movie.info, movie.fanart_file, transaction.tx, artwork)
                        if not cover_dl:
                            progress_event('images', done=0, total=1, kind='cover', status='failed', error='未能下载有效封面')
                            # 图片源可能暂时不可访问，但元数据和文件整理仍可完成。
                            # 保留结构化失败事件，由 JavSP WEB 提供后续图片重试。
                            logger.warning('下载封面图片失败，已跳过封面处理并继续整理影片')
                            inner_bar.update()
                        else:
                            cover, pic_path = cover_dl
                            if cover and cover not in movie.info.covers and cover not in movie.info.big_covers:
                                movie.info.covers.append(cover)
                            # 确保实际下载的封面的url与即将写入到movie.info中的一致
                            if cover and cover != movie.info.cover:
                                movie.info.cover = cover
                            # 根据实际下载的封面的格式更新fanart/poster等图片的文件名
                            if pic_path != movie.fanart_file:
                                movie.fanart_file = pic_path
                                actual_ext = os.path.splitext(pic_path)[1]
                                movie.poster_file = os.path.splitext(movie.poster_file)[0] + actual_ext

                            # download_cover may choose a different extension from the source URL.
                            # Persist the actual paths before reporting success (also when move_files is off).
                            progress_event('output', save_dir=transaction.final_path(movie.save_dir), fanart_file=movie.fanart_file, poster_file=movie.poster_file)

                            try:
                                if cover is not None or not valid_artwork(movie.poster_file):
                                    with transaction.tx.image_partial(movie.poster_file) as partial:
                                        process_poster(movie, output=partial)
                                        validate_image(partial)
                                        transaction.tx.publish_image(partial, movie.poster_file)
                            except Exception as e:
                                progress_event('images', done=0, total=1, kind='cover', status='failed', error=str(e))
                                logger.warning('生成海报失败，保留已下载的封面: %s', e)
                            else:
                                # The cover slot shows the generated poster, never the downloaded source (stored as fanart).
                                progress_event('images', done=1, total=1, kind='cover', status='completed', path=movie.poster_file)
                            check_step(True)

                    if stills_future is not None:
                        fanart_done = stills_future.result()
                    else:
                        fanart_done = fetch_stills(movie.info, transaction.final_path(movie.save_dir), transaction.tx, artwork)
                finally:
                    # Never leave a download worker running past its transaction.
                    if stills_pool is not None:
                        stills_pool.shutdown(wait=True)
                image_pipeline_paths = [
                    transaction.final_path(movie.fanart_file),
                    transaction.final_path(movie.poster_file),
                ]
                image_pipeline_roots = [
                    transaction.final_path(movie.save_dir),
                    str(Path(transaction.final_path(movie.fanart_file)).parent),
                    str(Path(transaction.final_path(movie.fanart_file)).parent / 'extrafanart'),
                ]
                release_media_pages(image_pipeline_paths, operation='image_pipeline',
                                    roots=image_pipeline_roots)
                progress_event('image_processing', kind='poster', status='completed')
                publish_image_sources(movie.info.preview_pics if Cfg().summarizer.extra_fanarts.enabled else None)
                if subtitle_enabled:
                    subtitle_messages = subtitles.result()

                inner_bar.set_description('写入NFO')
                if Cfg().summarizer.extra_fanarts.enabled and movie.info.preview_pics:
                    progress_event('images', done=fanart_done, total=len(movie.info.preview_pics), kind='fanart')
                write_nfo(movie.info, movie.nfo_file)
                check_step(True)
                if Cfg().summarizer.move_files:
                    inner_bar.set_description('移动影片文件')
                    transaction.organize(Cfg().summarizer.path.hard_link, policy)
                    check_step(True)
                    progress_event('file_organizer', original_files=list(movie.files), organized_files=list(getattr(movie, 'new_paths', []) or []), generated_files=[movie.nfo_file, movie.fanart_file, movie.poster_file], preexisting_output=movie.organization_preexisting, replaced_existing=movie.organization_replaced, policy=policy)
                    logger.info(f'整理完成，相关文件已保存到: {movie.save_dir}\n')
                else:
                    transaction.organize(move=False)
                    logger.info(f'刮削完成，相关文件已保存到: {movie.nfo_file}\n')
                if subtitle_enabled:
                    from javsp_web.subtitles import publish_subtitles

                    files = list(movie.new_paths if Cfg().summarizer.move_files else movie.files)
                    try:
                        publish_subtitles(subtitle_stage, files)
                    except OSError as exc:
                        subtitle_messages.append(f'字幕保存失败：{exc}')
                    progress_event('subtitle_media', files=files, messages=subtitle_messages)

            if movie != all_movies[-1] and Cfg().crawler.sleep_after_scraping > Duration(0):
                time.sleep(Cfg().crawler.sleep_after_scraping.total_seconds())
            return_movies.append(movie)
            progress_event('movie', status='completed', index=movie_index, total=len(all_movies), title=movie.info.title)
        except Exception as e:
            progress_event('movie', status='failed', index=movie_index, total=len(all_movies), error=str(e))
            logger.error(f'影片刮削失败: {e}')
            failed_movies.append(movie)
        finally:
            resources.close()
            if inner_bar is not None:
                inner_bar.close()
    if failed_movies:
        raise RuntimeError(f'{len(failed_movies)} 部影片刮削失败')
    return return_movies


def _search_engine_image_candidates(dvdid):
    """Return cover candidates from image search engines using the configured proxy."""
    if not dvdid:
        return []
    image_query = f'"{dvdid}"'
    headers = {
        "User-Agent": "Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/126.0.0.0 Safari/537.36",
        "Accept-Language": "ja-JP,ja;q=0.9,en;q=0.8",
    }
    candidates = []
    proxy = read_proxy()
    try:
        page = requests.get(
            f"https://duckduckgo.com/?q={quote_plus(image_query)}&iax=images&ia=images",
            headers=headers,
            proxies=proxy,
            timeout=20,
        )
        page.raise_for_status()
        match = re.search(r"vqd=['\"]([^'\"]+)", page.text)
        if match:
            response = requests.get(
                "https://duckduckgo.com/i.js",
                params={"q": image_query, "vqd": match.group(1), "o": "json", "l": "us-en"},
                headers={**headers, "Referer": "https://duckduckgo.com/"},
                proxies=proxy,
                timeout=20,
            )
            response.raise_for_status()
            for item in response.json().get("results") or []:
                value = str(item.get("image") or "")
                if value.startswith(("http://", "https://")) and value not in candidates:
                    candidates.append(value)
                if len(candidates) >= 12:
                    return candidates
    except (requests.RequestException, ValueError, json.JSONDecodeError):
        pass
    try:
        response = requests.get(
            f"https://www.bing.com/images/search?q={quote_plus(image_query)}",
            headers=headers,
            proxies=proxy,
            timeout=20,
        )
        response.raise_for_status()
        for raw in re.findall(r'\bm="(\{.*?\})"', response.text):
            try:
                value = json.loads(unescape(raw)).get("murl")
            except json.JSONDecodeError:
                continue
            if isinstance(value, str) and value.startswith(("http://", "https://")) and value not in candidates:
                candidates.append(value.replace("\\/", "/"))
            if len(candidates) >= 12:
                return candidates
    except requests.RequestException:
        pass
    try:
        response = requests.get(
            f"https://www.google.com/search?tbm=isch&q={quote_plus(image_query)}",
            headers=headers,
            proxies=proxy,
            timeout=20,
        )
        response.raise_for_status()
        for value in re.findall(r'"(https?://[^"\\]+)"', response.text):
            value = unescape(value).replace('\\u003d', '=').replace('\\u0026', '&').replace('\\/', '/')
            if value.startswith('https://encrypted-tbn0.gstatic.com/'):
                continue
            if value not in candidates:
                candidates.append(value)
            if len(candidates) >= 12:
                break
    except requests.RequestException:
        pass
    return candidates


def _download_search_engine_cover(dvdid, fanart_path, transaction):
    for url in _search_engine_image_candidates(dvdid):
        try:
            pic_path = get_pic_path(fanart_path, url)
            download(url, pic_path, transaction=transaction)
            logger.info(f"Search engine fallback cover succeeded: {dvdid}")
            return (url, pic_path)
        except Exception as exc:
            logger.debug(exc, exc_info=True)
    return None


def download_cover(covers, fanart_path, big_covers=(), dvdid=None, *, transaction, fallback=()):
    """Measure candidates and keep the best landscape artwork, never a poster crop.

    Candidates are downloaded to a temporary directory first so a 1.8+ JavDB
    cover cannot win merely because it is first in crawler order.  The chosen
    bytes are published unchanged; low-resolution sources are never upscaled.
    """
    import shutil
    import tempfile
    from itertools import chain
    from javsp.artwork_validation import valid_artwork
    from javsp.fanart_select import MAX_PROBES, choose, ordered_urls, probe

    for url in chain((None,), big_covers, covers):
        path = get_pic_path(fanart_path, url) if url else fanart_path
        if valid_artwork(path):
            return None, path
    urls = ordered_urls(chain(covers, big_covers, fallback))
    retry = max(1, Cfg().network.retry)
    measured = []
    directory = os.path.dirname(os.path.abspath(fanart_path))
    with tempfile.TemporaryDirectory(prefix='.javsp-fanart-', dir=directory or None) as temporary:
        for index, url in enumerate(urls[:MAX_PROBES]):
            path = get_pic_path(os.path.join(temporary, f'candidate-{index}'), url)
            for _ in range(retry):
                try:
                    download(url, path)
                    measured.append(probe(url, path, order=index))
                    break
                except requests.exceptions.HTTPError as exc:
                    logger.debug('封面候选失败: %s: %s', url, exc)
                    break
                except requests.RequestException as exc:
                    logger.debug('封面网络错误: %s: %s', url, exc)
                except (ValueError, OSError, SyntaxError, Image.DecompressionBombError) as exc:
                    logger.debug('封面候选失败: %s: %s', url, exc)
                    break
        best = choose(measured)
        if best:
            target = get_pic_path(fanart_path, best['url'])
            if best['insufficient']:
                logger.warning('横版主图源尺寸不足，保留原图不放大：%s (%s×%s)',
                               best['url'], best['width'], best['height'])
            if transaction is None:
                os.replace(best['path'], target)
            else:
                with transaction.image_partial(target) as partial:
                    shutil.copyfile(best['path'], partial)
                    transaction.publish_image(partial, target)
            candidates = [item.get('path') for item in measured if item.get('path')]
            release_media_pages(candidates + [target], operation='cover_processing',
                                roots=[directory])
            progress_event('image_processing', kind='cover', status='completed')
            return best['url'], target
    if Cfg().summarizer.cover.google_search_fallback:
        return _download_search_engine_cover(dvdid, fanart_path, transaction)
    return None

def get_pic_path(fanart_path, url):
    from urllib.parse import urlsplit
    from javsp.web.base import _IMAGE_SUFFIXES

    suffix = os.path.splitext(urlsplit(url).path)[1]
    if suffix.lower() not in _IMAGE_SUFFIXES:
        suffix = '.jpg'
    return os.path.splitext(fanart_path)[0] + suffix

def error_exit(success, err_info):
    """检查业务逻辑是否成功完成，如果失败则报错退出程序"""
    if not success:
        logger.error(err_info)
        sys.exit(1)


def entry():
    try:
        Cfg()
    except ValidationError as e:
        print(e.errors())
        sys.exit(1)

    global actressAliasMap
    if Cfg().crawler.normalize_actress_name:
        actressAliasFilePath = resource_path("data/actress_alias.json")
        with open(actressAliasFilePath, "r", encoding="utf-8") as file:
            actressAliasMap = json.load(file)

    colorama.init(autoreset=True)

    # 检查更新
    version_info = 'JavSP ' + getattr(sys, 'javsp_version', '未知版本/从代码运行')
    logger.debug(version_info.center(60, '='))
    check_update(Cfg().other.check_update, Cfg().other.auto_update)
    scan_target = get_scan_dir(Cfg().scanner.input_directory)
    error_exit(scan_target, '未选择要扫描的文件或文件夹')
    root = os.path.dirname(scan_target) if os.path.isfile(scan_target) else scan_target
    # 导入抓取器，必须在chdir之前
    import_crawlers()
    os.chdir(root)

    progress_event('scan', status='running')
    print(f'扫描影片文件...')
    backfill = json.loads(os.environ.get('JAVSP_BACKFILL', 'null'))
    recognized = scan_movies(scan_target, confirmed_dvdid=backfill['dvdid']) if backfill else scan_movies(scan_target)
    movie_count = len(recognized)
    recognize_fail = []
    error_exit(movie_count, '未找到影片文件')
    progress_event('scan', status='completed', total=movie_count)
    logger.info(f'扫描影片文件：共找到 {movie_count} 部影片')
    if Cfg().scanner.manual and not backfill:
        reviewMovieID(recognized, root)
    try:
        RunNormalMode(recognized + recognize_fail, backfill)
    except RuntimeError as exc:
        logger.error(str(exc))
        sys.exit(1)
    progress_event('task', status='completed', total=movie_count)

    sys.exit(0)

if __name__ == "__main__":
    entry()
