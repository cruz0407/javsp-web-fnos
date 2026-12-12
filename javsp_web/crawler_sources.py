"""Use the same source discovery and migration in the web process and embedded core."""
import importlib.util

from .vendor_access import core_file

_spec = importlib.util.spec_from_file_location('_javsp_crawler_sources', core_file('javsp', 'crawler_sources.py'))
_module = importlib.util.module_from_spec(_spec)
_spec.loader.exec_module(_module)

RETIRED_CRAWLERS = _module.RETIRED_CRAWLERS
built_in_paths = _module.built_in_paths
custom_paths = _module.custom_paths
migrate_selection = _module.migrate_selection
