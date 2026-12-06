"""网页翻译接口"""
# 由于翻译服务不走代理，而且需要自己的错误处理机制，因此不通过base.py来管理网络请求
import time
from typing import Union
import uuid
import random
import logging
from pydantic_core import Url
import requests
from hashlib import md5


__all__ = ['translate', 'translate_movie_info', 'translate_with_engines']


from javsp.config import BaiduTranslateEngine, BingTranslateEngine, Cfg, ClaudeTranslateEngine, GoogleTranslateEngine, OpenAITranslateEngine, TranslateEngine
from javsp.datatype import MovieInfo
from javsp.web.base import read_proxy
from javsp.network_budget import bounded_request, network_deadline, deadline_sleep


logger = logging.getLogger(__name__)


def _valid_translation(source: str, translated) -> bool:
    if not isinstance(translated, str) or not translated.strip():
        return False
    return translated.strip() != str(source or '').strip()


def _engine_name(engine) -> str:
    value = getattr(engine, 'name', None)
    if value is None and isinstance(engine, dict):
        value = engine.get('name')
    return str(value or 'engine')


def translate_with_engines(texts, engines, actress=[]):
    """Try engines in order and stop at the first non-empty, plausible translation."""
    attempts = []
    for engine in engines or []:
        if engine is None:
            continue
        name = _engine_name(engine)
        try:
            result = translate(texts, engine, actress)
        except Exception as exc:
            attempts.append({'engine': name, 'error': f'{name}: {type(exc).__name__}'})
            continue
        translated = result.get('trans') if isinstance(result, dict) else None
        if _valid_translation(texts, translated):
            return {**result, 'engine': name}, attempts
        error = str(result.get('error') or f'{name}: 空或无效译文') if isinstance(result, dict) else f'{name}: 空或无效译文'
        attempts.append({'engine': name, 'error': error})
        logger.warning('%s 翻译失败，尝试下一引擎：%s', name, error)
    return {'error': '；'.join(item['error'] for item in attempts) or '没有可用的翻译引擎'}, attempts


def translate_movie_info(info: MovieInfo):
    """Translate configured fields with the preset's ordered engine chain."""
    translator = Cfg().translator
    if getattr(translator, 'ai_enabled', False):
        from javsp_web import ai, ai_translate
        try:
            ai_translate.translate_movie(info, translator.fields)
        except ai.AIError as exc:
            raise ValueError(f'AI 翻译失败：{exc}') from exc
        return True
    engines = getattr(translator, 'translation_engines', None)
    if engines is None:
        engine = getattr(translator, 'engine', None)
        engines = [engine] if engine is not None else []
    if not engines:
        return True
    requested = 0
    translated = 0
    errors = []
    if info.title and translator.fields.title and info.ori_title is None:
        requested += 1
        result, _ = translate_with_engines(info.title, engines, info.actress)
        if 'trans' in result:
            info.ori_title = info.title
            info.title = result['trans']
            translated += 1
            if 'orig_break' in result:
                setattr(info, 'ori_title_break', result['orig_break'])
            if 'trans_break' in result:
                setattr(info, 'title_break', result['trans_break'])
        else:
            errors.append('标题：' + result['error'])
    if info.plot and translator.fields.plot:
        requested += 1
        result, _ = translate_with_engines(info.plot, engines, info.actress)
        if 'trans' in result:
            setattr(info, 'ori_plot', info.plot)
            info.plot = result['trans']
            translated += 1
        else:
            errors.append('简介：' + result['error'])
    if errors:
        logger.error('翻译失败：' + '；'.join(errors))
    return translated > 0 or requested == 0

def translate(texts, engine: Union[
        BaiduTranslateEngine,
        BingTranslateEngine,
        ClaudeTranslateEngine,
        OpenAITranslateEngine,
        None
    ], actress=[]):
    """
    翻译入口：对错误进行处理并且统一返回格式

    Returns:
        dict: 翻译正常: {'trans': '译文', 'orig_break':['原句1', ...], 'trans_break': ['译句1', ...]}
              仅在能判断分句时有breaks字段，子句末尾可能有换行符\n
              翻译出错: {'error': 'baidu: 54000: PARAM_FROM_TO_OR_Q_EMPTY'}
    """
    rtn = {}
    err_msg = ''
    if engine.name == 'baidu':
        result = baidu_translate(texts, engine.app_id, engine.api_key)
        if 'error_code' not in result:
            # 百度翻译的结果中的组表示的是按换行符分隔的不同段落，而不是句子
            paragraphs = [i['dst'] for i in result['trans_result']]
            rtn = {'trans': '\n'.join(paragraphs)}
        else:
            err_msg = "{}: {}: {}".format(engine.name, result['error_code'], result['error_msg'])
    elif engine.name == 'bing':
        # 使用动态词典保护原文中的女优名，防止翻译后认不出来
        for i in actress:
            texts = texts.replace(i, f'<mstrans:dictionary translation="{i}">{i}</mstrans:dictionary>')
        result = bing_translate(texts, api_key=engine.api_key)
        if 'error' not in result:
            sentLen = result[0]['translations'][0]['sentLen']
            orig_break, trans_break = [], []
            # 对原文进行断句
            remaining = texts
            for i in sentLen['srcSentLen']:
                orig_break.append(remaining[:i])
                remaining = remaining[i:]
            # 对译文进行断句
            remaining = result[0]['translations'][0]['text']
            for i in sentLen['transSentLen']:
                # Bing会在译文的每个句尾添加一个空格，这并不符合中文的标点习惯，所以去掉这个空格
                trans_break.append(remaining[:i].rstrip(' '))
                remaining = remaining[i:]
            trans = ''.join(trans_break)
            rtn = {'trans': trans, 'orig_break': orig_break, 'trans_break': trans_break}
        else:
            err_msg = "{}: {}: {}".format(engine.name, result['error']['code'], result['error']['message'])
    elif engine.name == 'claude':
        try:
            result = claude_translate(texts, engine.api_key)
            if 'error_code' not in result:
                rtn = {'trans': result}
            else:
                err_msg = "{}: {}: {}".format(engine.name, result['error_code'], result['error_msg'])
        except Exception as e:
            err_msg = "{}: Exception: {}".format(engine.name, type(e).__name__)
    elif engine.name == 'openai':
        try:
            result = openai_translate(texts, engine.url, engine.api_key, engine.model)
            if 'error_code' not in result:
                rtn = {'trans': result}
            else:
                err_msg = "{}: {}: {}".format(engine.name, result['error_code'], result['error_msg'])
        except Exception as e:
            err_msg = "{}: Exception: {}".format(engine.name, type(e).__name__)
    elif engine.name == 'mymemory':
        return mymemory_translate(texts)
    elif engine.name == 'google':
        try:
            result = google_trans(texts)
            # 经测试，翻译成功时会带有'sentences'字段；失败时不带，也没有故障码
            if 'sentences' in result:
                # Google会对句子分组，完整的译文需要自行拼接
                orig_break = [i['orig'] for i in result['sentences']]
                trans_break = [i['trans'] for i in result['sentences']]
                trans = ''.join(trans_break)
                rtn = {'trans': trans, 'orig_break': orig_break, 'trans_break': trans_break}
            else:
                err_msg = "{}: {}".format(engine.name, result.get('error_msg') or '未返回有效译文')
        except Exception as e:
            err_msg = "{}: Exception: {}".format(engine.name, type(e).__name__)
    else:
        return {'trans': texts}

    if rtn == {}:
        rtn['error'] = err_msg

    return rtn

def baidu_translate(texts, app_id, api_key, to='zh'):
    """使用百度翻译文本（默认翻译为简体中文）"""
    api_url = "https://api.fanyi.baidu.com/api/trans/vip/translate"
    headers = {'Content-Type': 'application/x-www-form-urlencoded'}
    salt = random.randint(0, 0x7FFFFFFF)
    sign_input = app_id + texts + str(salt) + api_key
    sign = md5(sign_input.encode('utf-8')).hexdigest()
    payload = {'appid': app_id, 'q': texts, 'from': 'auto', 'to': to, 'salt': salt, 'sign': sign}
    # 由于百度标准版限制QPS为1，连续翻译标题和简介会超限，因此需要添加延时
    now = time.perf_counter()
    last_access = getattr(baidu_translate, '_last_access', -1)
    wait = 1.0 - (now - last_access)
    if wait > 0:
        deadline_sleep(wait)
    r = bounded_request(requests.post, api_url, params=payload, headers=headers)
    result = r.json()
    baidu_translate._last_access = time.perf_counter()
    return result


def bing_translate(texts, api_key, to='zh-Hans'):
    """使用Bing翻译文本（默认翻译为简体中文）"""
    api_url = "https://api.cognitive.microsofttranslator.com/translate"
    params = {'api-version': '3.0', 'to': to, 'includeSentenceLength': True}
    headers = {
        'Ocp-Apim-Subscription-Key': api_key,
        'Ocp-Apim-Subscription-Region': 'global',
        'Content-type': 'application/json',
        'X-ClientTraceId': str(uuid.uuid4())
    }
    body = [{'text': texts}]
    r = bounded_request(requests.post, api_url, params=params, headers=headers, json=body)
    result = r.json()
    return result


def mymemory_translate(text):
    chunks = []
    start = size = 0
    for index, character in enumerate(text):
        width = len(character.encode('utf-8'))
        if size + width > 500:
            chunks.append(text[start:index])
            start, size = index, 0
        size += width
    if start < len(text):
        chunks.append(text[start:])

    translations = []
    try:
        with network_deadline(30):
            for chunk in chunks:
                response = bounded_request(requests.get, 'https://api.mymemory.translated.net/get',
                                           params={'q': chunk, 'langpair': 'ja|zh-CN'})
                response.raise_for_status()
                data = response.json()
                if str(data.get('responseStatus')) != '200':
                    return {'error': f"MyMemory 返回错误状态 {data.get('responseStatus')}"}
                translated = (data.get('responseData') or {}).get('translatedText')
                if not isinstance(translated, str) or not translated.strip():
                    return {'error': 'MyMemory 未返回有效译文'}
                translations.append(translated)
    except (requests.RequestException, ValueError, TimeoutError, AttributeError) as exc:
        return {'error': f'MyMemory 请求或响应处理失败（{type(exc).__name__}）'}
    return {'trans': ''.join(translations)}


def google_trans(texts, to='zh_CN'):
    """Translate with at most three attempts inside one finite deadline."""
    url = 'https://translate.google.com.hk/translate_a/single'
    params = {'client': 'gtx', 'dt': 't', 'dj': '1', 'ie': 'UTF-8', 'sl': 'auto', 'tl': to, 'q': texts}
    with network_deadline(60):
        for attempt in range(3):
            response = bounded_request(requests.get, url, proxies=read_proxy(), params=params)
            if response.status_code != 429 or attempt == 2:
                if response.status_code == 200:
                    result = response.json()
                    deadline_sleep(4)
                    return result
                return {'error_code': response.status_code, 'error_msg': response.reason}
            wait = 2 ** attempt
            logger.warning('Google translation rate limited; retrying in %s seconds', wait)
            deadline_sleep(wait)


def claude_translate(texts, api_key, to="zh_CN"):
    """使用Claude翻译文本（默认翻译为简体中文）"""
    api_url = "https://api.anthropic.com/v1/messages"
    headers = {
        "x-api-key": api_key,
        "context-type": "application/json",
        "anthropic-version": "2023-06-01",
    }
    data = {
        "model": "claude-3-haiku-20240307",
        "system": f"Translate the following Japanese paragraph into {to}, while leaving non-Japanese text, names, or text that does not look like Japanese untranslated. Reply with the translated text only, do not add any text that is not in the original content.",
        "max_tokens": 1024,
        "messages": [{"role": "user", "content": texts}],
    }
    r = bounded_request(requests.post, api_url, headers=headers, json=data)
    if r.status_code == 200:
        result = r.json().get("content", [{}])[0].get("text", "").strip()
    else:
        result = {
            "error_code": r.status_code,
            "error_msg": r.json().get("error", {}).get("message", r.reason),
        }
    return result

def openai_translate(texts, url: Url, api_key: str, model: str, to="zh_CN"):
    """使用 OpenAI 翻译文本（默认翻译为简体中文）"""
    api_url = str(url)
    headers = {
        "Content-Type": "application/json",
        "Authorization": f"Bearer {api_key}",
    }
    data = {
         "messages": [
           {
             "role": "system",
             "content": f"Translate the following Japanese paragraph into {to}, while leaving non-Japanese text, names, or text that does not look like Japanese untranslated. Reply with the translated text only, do not add any text that is not in the original content."
           },
           {
             "role": "user",
             "content": texts
           }
         ],
         "model": model,
         "temperature": 0,
         "max_tokens": 1024,
    }
    r = bounded_request(requests.post, api_url, headers=headers, json=data)
    if r.status_code == 200:
        if 'error' in r.json():
            result = {
                "error_code": r.status_code,
                "error_msg": r.json().get("error", {}).get("message", ""),
            }
        else:
            result = r.json().get("choices", [{}])[0].get("message", {}).get("content", "").strip()
    else:
        result = {
            "error_code": r.status_code,
            "error_msg": r.reason,
        }
    return result
