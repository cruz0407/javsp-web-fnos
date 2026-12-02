"""Load the core's configuration-free validator without changing sys.path."""
import importlib.util
from .storage import VENDOR_DIR

_spec = importlib.util.spec_from_file_location('_javsp_artwork_validation', VENDOR_DIR / 'javsp' / 'artwork_validation.py')
_module = importlib.util.module_from_spec(_spec)
_spec.loader.exec_module(_module)
validate_image = _module.validate_image
valid_artwork = _module.valid_artwork
check_response_artwork = _module.check_response_artwork
is_placeholder = _module.is_placeholder
candidate_url = _module.candidate_url
StillDuplicates = _module.StillDuplicates

_spec = importlib.util.spec_from_file_location('_javsp_sakura_artwork', VENDOR_DIR / 'javsp' / 'sakura_artwork.py')
_module = importlib.util.module_from_spec(_spec)
_spec.loader.exec_module(_module)
SakuraArtwork = _module.SakuraArtwork
