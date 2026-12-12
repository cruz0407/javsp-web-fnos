"""Administrator-only browser-service readiness diagnostic."""
from fastapi import APIRouter, Depends, HTTPException
from pydantic import BaseModel, Field

from .auth import require_admin
from .vendor_access import ensure_vendor_path

router = APIRouter(prefix='/api/presets/network')


class BrowserServiceTest(BaseModel):
    url: str = Field(default='', max_length=2048)


@router.post('/flaresolverr-test')
def test_browser_service(body: BrowserServiceTest, _: dict = Depends(require_admin)):
    ensure_vendor_path()
    from javsp.flaresolverr import health, service_url
    from javsp.web.exceptions import WebsiteError
    try:
        return health(service_url(body.url))
    except (ValueError, WebsiteError) as exc:
        raise HTTPException(status_code=400, detail=str(exc)) from None
