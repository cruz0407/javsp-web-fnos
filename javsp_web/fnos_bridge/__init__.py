"""fnos-nfo-bridge 集成：把 NFO 元数据同步进飞牛影视（trim.media）数据库。

本包 vendored 自 https://github.com/xiaotian89/fnos-nfo-bridge （MIT License，见 LICENSE）。
"""

from .manager import manager

__all__ = ["manager"]
