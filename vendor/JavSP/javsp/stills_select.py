"""Order stills by their crawler source instead of downloading every duplicate."""
from .artwork_validation import candidate_url

FILL_STOP = 'stop'
FILL_ADOPT = 'adopt'
FILL_NEXT = 'next'


def normalize_urls(values):
    """Return usable still URLs, deduplicated in their original order."""
    if isinstance(values, str):
        values = [values]
    if not isinstance(values, (list, tuple)):
        return []
    urls, seen = [], set()
    for value in values:
        url = candidate_url(value)
        if url and url not in seen:
            seen.add(url)
            urls.append(url)
    return urls


def rank_groups(groups):
    """Rank source groups by usable URL count; ties keep the configured order."""
    cleaned = []
    for group in groups or ():
        if not isinstance(group, dict):
            continue
        urls = normalize_urls(group.get('urls'))
        if urls:
            cleaned.append({'source': str(group.get('source') or ''), 'urls': urls})
    return sorted(cleaned, key=lambda group: -len(group['urls']))


def public_groups(groups, public_images):
    """Apply the event-side visibility filter to every source group."""
    visible = []
    for group in groups:
        urls = list(public_images(group['urls']))
        if urls:
            visible.append({'source': group['source'], 'urls': urls})
    return visible


def primary_selection(preview_pics, groups):
    """Return the urls to scan first and the groups kept as fallbacks.

    preview_pics records what this movie already selected. When those urls are
    part of the crawler groups they are the recorded selection and win; when the
    list carries extra candidates (raw crawl results) the ranked groups win.
    """
    groups = list(groups or ())
    flat = normalize_urls(preview_pics or ())
    if not groups:
        return flat, []
    if not flat:
        return list(groups[0]['urls']), groups[1:]
    union = {url for group in groups for url in group['urls']}
    if not set(flat) <= union or set(flat) == union:
        return list(groups[0]['urls']), groups[1:]
    for index, group in enumerate(groups):
        if group['urls'] == flat:
            return list(flat), groups[index + 1:]
    return list(flat), groups


def untried_urls(urls, tried):
    """Position/URL pairs that have not been requested yet."""
    return [(index, url) for index, url in enumerate(urls) if url not in tried]


def fill_verdict(missing, attempted, failures, started_with, used):
    """Decide how gap filling continues after one source group.

    A group with no new URL (mirror of an attempted source) or with failures is
    skipped. A group that only added stills is authoritative: filling stops and,
    when the first group produced nothing, that group becomes the adopted one.
    """
    if not missing:
        return FILL_STOP
    if attempted and not failures:
        return FILL_ADOPT if started_with == 0 and used else FILL_STOP
    return FILL_NEXT