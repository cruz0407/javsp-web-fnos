"""Independent wire types for the supported SakuraMedia Host API 18 surface."""
from collections.abc import Callable
from datetime import date
from typing import Any, Literal

from pydantic import BaseModel, ConfigDict, Field, field_validator

HOST_API_VERSION = MIN_SUPPORTED_HOST_API_VERSION = 18
METADATA_SOURCE_EXTENSION_KEY = 'catalog.metadata_source'
RANKING_SOURCE_EXTENSION_KEY = 'discovery.ranking_source'
REVIEWS_EXTENSION_KEY = 'catalog.movie_reviews'
STATS_SOURCE_EXTENSION_KEY = 'catalog.movie_stats'
KEY_PATTERN = r'^[a-z][a-z0-9_]{0,63}$'


class Contract(BaseModel):
    model_config = ConfigDict(extra='forbid', revalidate_instances='always')


class PluginMetadataActor(Contract):
    model_config = ConfigDict(str_strip_whitespace=True)
    name: str = Field(min_length=1, max_length=255)
    alias_names: list[str] = Field(default_factory=list, max_length=128)
    gender: int = Field(default=0, ge=0, le=2, strict=True)


class PluginMovieMetadata(Contract):
    model_config = ConfigDict(str_strip_whitespace=True)
    movie_number: str = Field(min_length=1, max_length=255)
    title: str = Field(min_length=1, max_length=4096)
    release_date: date
    duration_minutes: int = Field(gt=0, strict=True)
    cover_image_path: str = Field(min_length=1, max_length=4096)
    summary: str = ''
    maker_name: str | None = Field(default=None, max_length=255)
    director_name: str | None = Field(default=None, max_length=255)
    series_name: str | None = Field(default=None, max_length=255)
    actors: list[PluginMetadataActor] = Field(default_factory=list, max_length=256)
    tags: list[str] = Field(default_factory=list, max_length=256)
    plot_image_paths: list[str] = Field(default_factory=list, max_length=48)
    source_url: str | None = None
    source_id: str | None = None

    @field_validator('release_date', mode='before')
    @classmethod
    def calendar_date(cls, value):
        if type(value) is date:
            return value
        if isinstance(value, str) and date.fromisoformat(value).isoformat() == value:
            return value
        raise ValueError('expected ISO calendar date')

    @field_validator('actors', 'tags', 'plot_image_paths', mode='before')
    @classmethod
    def optional_lists(cls, value):
        return [] if value is None else value

    @field_validator('summary', mode='before')
    @classmethod
    def optional_summary(cls, value):
        return '' if value is None else value


class PluginActorRef(PluginMetadataActor):
    actor_id: int = Field(gt=0, strict=True)


class PluginActorMovieQuery(Contract):
    actor: PluginActorRef
    cursor: str | None = Field(default=None, max_length=512)
    mode: Literal['incremental', 'full'] = 'incremental'


class PluginActorMoviePage(Contract):
    movie_numbers: list[str] = Field(default_factory=list, max_length=500)
    next_cursor: str | None = Field(default=None, max_length=512)

    @field_validator('movie_numbers', mode='before')
    @classmethod
    def optional_numbers(cls, value):
        return [] if value is None else value


class PluginMetadataSource(Contract):
    fetch_movie: Callable
    fetch_actor_movies: Callable | None = None


class PluginRankingBoard(Contract):
    key: str = Field(pattern=KEY_PATTERN)
    name: str = Field(min_length=1)
    name_i18n: dict[str, str] = Field(default_factory=dict)
    supported_periods: tuple[str, ...] = ()
    supported_periods_provider: Callable | None = None
    default_period: str | None = None
    should_fetch: Callable | None = None
    fetch_numbers: Callable


class PluginRankingSource(Contract):
    source_key: str = Field(pattern=KEY_PATTERN)
    name: str = Field(min_length=1)
    name_i18n: dict[str, str] = Field(default_factory=dict)
    boards: tuple[PluginRankingBoard, ...] = Field(min_length=1, max_length=48)


class PluginExtension(Contract):
    key: str = Field(pattern=r'^[a-z][a-z0-9_]*(\.[a-z][a-z0-9_]*)*$')
    data: Any


class PluginRegistration(Contract):
    plugin_id: str = Field(pattern=KEY_PATTERN)
    version: str = Field(min_length=1)
    display_name: str = Field(min_length=1)
    display_name_i18n: dict[str, str] = Field(default_factory=dict)
    host_api_version: int = Field(default=HOST_API_VERSION, strict=True)
    test_movie_number: str | None = None
    jobs: tuple[Any, ...] = ()
    extensions: tuple[PluginExtension, ...] = Field(default_factory=tuple, max_length=64)


class Manifest(Contract):
    model_config = ConfigDict(str_strip_whitespace=True, strict=True)
    plugin_id: str = Field(pattern=KEY_PATTERN)
    display_name: str = Field(min_length=1, max_length=255)
    version: str = Field(min_length=1, max_length=80)
    host_api_version: int = Field(ge=1)
    settings_model: str | None = Field(default=None, pattern=r'^[A-Za-z_]\w*$')
    requires_python: str | None = None
    dependencies: list[str] = Field(default_factory=list, max_length=64)
    display_name_i18n: dict[str, str] = Field(default_factory=dict)
    description: str | None = None
    description_i18n: dict[str, str] = Field(default_factory=dict)
    author: str | None = None
    homepage: str | None = None
    release_api_url: str | None = None


class JobDefinition(Contract):
    """Record the SDK task declaration. JavSP never executes these handlers."""
    task_key: str
    log_name: str
    cli_name: str
    cli_help: str
    handler: Callable
    cli_help_i18n: dict[str, str] = Field(default_factory=dict)
    default_cron: str | None = None
    manual_only: bool = False
    params_schema: Any = None
    cron_setting: str | None = None
    business_recovery: Callable | None = None
    manual_trigger_allowed: bool = True
    lane: str = 'default'
    notify_result: bool = True
    plugin_id: str | None = None


class UnsupportedCapability(RuntimeError):
    pass


class PluginMovieReview(BaseModel):
    model_config = ConfigDict(extra='allow')


class PluginMovieStatsSnapshot(PluginMovieReview):
    pass


class PluginMovieReviewSource(PluginMovieReview):
    pass


class PluginMovieStatsSource(PluginMovieReview):
    pass


class PluginMovieStatsField(PluginMovieReview):
    pass
