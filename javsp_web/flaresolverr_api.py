"""Administrator-only browser-service readiness diagnostic."""
import sys

from fastapi import APIRouter, Depends, HTTPException
from pydantic import BaseModel, Field

from .auth import require_admin
from .storage import VENDOR_DIR

router = APIRouter(prefix='/api/presets/network')


class BrowserServiceTest(BaseModel):
    url: str = Field(default='', max_length=2048)


@router.post('/flaresolverr-test')
def test_browser_service(body: BrowserServiceTest, _: dict = Depends(require_admin)):
    if str(VENDOR_DIR) not in sys.path:
        sys.path.insert(0, str(VENDOR_DIR))
    from javsp.flaresolverr import health, service_url
    from javsp.web.exceptions import WebsiteError
    try:
        return health(service_url(body.url))
    except (ValueError, WebsiteError) as exc:
        raise HTTPException(status_code=400, detail=str(exc)) from None
