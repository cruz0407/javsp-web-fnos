"""Order stills by their crawler source instead of downloading every duplicate."""
from .artwork_validation import candidate_url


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