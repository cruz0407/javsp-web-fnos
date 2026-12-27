import type { TaskWorkflow } from './organize/workflow';

export type User = { username: string; display_name?: string; role: 'admin' | 'operator' };
export type Metadata = {
  dvdid?: string; title?: string; actress?: string[] | string; tags?: string[] | string; genre?: string[] | string;
  publish_date?: string; producer?: string; publisher?: string; director?: string; plot?: string; series?: string;
  score?: string | number; duration?: string | number;
};
export type Decision = {
  path: string; name?: string; state: string; reason?: string; label?: string; nfo?: string;
  files?: string[]; gaps?: string[]; actions?: string[]; readonly?: boolean; preview_missing?: boolean;
  manual_plot?: boolean; availability?: Record<string, boolean | number>;
};
export type ArtworkProgress = {
  cover_status?: string; cover_done?: number; failed?: boolean;
  fanart_done?: number; fanart_total?: number; fanart_status?: string;
  fanart_failures?: number[];
  fanart_results?: Record<string, { status: string; error?: string }>;
  errors?: { kind: string; current?: number; error: string }[];
};
export type FilmCollection = {
  key: string; state: 'collection' | 'not_collection' | 'unjudged';
  source: 'manual' | 'auto' | 'unjudged';
  manual: 'collection' | 'not_collection' | null;
  rule: string; reason: string; confidence: number | null; updated_at: string;
  auto: { state: string; rule: string; reason: string; confidence: number; updated_at: string };
};
export type CoverCrop = { x: number; y: number; width: number; height: number };
export type FanartCandidate = {
  url: string; token: string; width: number; height: number; ratio: number; kind: string;
  standard: boolean; preferred?: boolean; insufficient: boolean; nonstandard?: boolean;
  reason?: string; score?: number; recommended?: boolean;
};
export type CoverEditInfo = {
  editable: boolean; reason?: string; film_id: string; source: 'local' | 'media'; source_label?: string;
  manual: boolean; backup: boolean; backup_missing?: boolean; width: number; height: number; original_width: number; original_height: number;
  bytes?: number; path?: string; updated_at?: string;
  edit_source?: 'poster' | 'fanart'; fanart_available?: boolean;
  target_mode?: 'fixed_width' | 'ratio'; target_value?: number;
  urls: { cover: string; thumbnail: string; original: string; edit?: string };
  ratio?: number; suggested_ratio?: number; warning?: string; nonstandard?: boolean;
  selected?: { url: string; token: string; width: number; height: number; ratio: number } | null;
  manual_cover?: { enabled: boolean; edited_at?: string; backup?: string; poster?: string; original_poster?: string;
    width?: number; height?: number; original_width?: number; original_height?: number;
    source_width?: number; source_height?: number; source?: string } | null;
  manual_fanart?: { enabled: boolean; edited_at?: string; backup?: string; fanart?: string; original_fanart?: string;
    width?: number; height?: number; ratio?: number; original_width?: number; original_height?: number; source?: string } | null;
};

export type CopyAttempt = { source?: string; label?: string; status?: string; result?: string; reason?: string; suggestion?: string; version?: { choice?: string; short_sha256?: string } };
export type AttemptSummary = {
  kind?: 'success' | 'all_empty' | 'request_failed' | 'mixed_failure' | 'no_sources';
  total?: number; success?: number; empty?: number; failed?: number;
  success_source?: string; empty_sources?: string[]; failed_sources?: string[];
};

export type Task = {
  id: string; status: string; task_type?: string; name?: string; title?: string; file_name?: string;
  source?: string; created_at?: string; added_at?: string; started_at?: string; batch_id?: string;
  updated_at?: string; finished_at?: string; artwork_version?: string; cover_count?: number; fanart_count?: number;
  input_directory?: string; input_files?: string[]; preset_id?: string; preset_name?: string;
  library_id?: string;
  /** Plot-only copy tasks display the associated film's existing artwork read-only. */
  linked_film_id?: string; linked_film_status?: 'available' | 'missing'; linked_film_reason?: string;
  linked_cover_count?: number; linked_fanart_count?: number;
  metadata_override?: boolean; backfill?: boolean; image_retry_running?: boolean; image_retry_available?: boolean;
  manual_verification?: { supported: boolean; reason?: string; enabled: boolean; timeout: number; hint?: string };
  copywriting_enabled?: boolean; copywriting_translate?: boolean;
  preview_status?: string; frames_done?: number; frames_total?: number;
  preview_columns?: number; preview_error?: string; preview_stage?: string;
  preview_gap?: boolean; copy_gap?: boolean; workflow?: TaskWorkflow;
  actor_backfill?: { status?: string; reason?: string; actress_count?: number; records_updated?: number; };
  google_cover_search_running?: boolean;
  progress?: {
    metadata?: Metadata; output?: { save_dir?: string }; images?: ArtworkProgress;
    stages?: Record<string, { done?: number; total?: number; percent?: number }>;
    subtitles?: { status?: string; messages?: string[] };
    image_sources?: {
      cover_urls?: string[]; preview_pics?: string[];
      preview_pic_groups?: { source?: string; urls?: string[] }[];
      fanart_source?: { url?: string; width?: number; height?: number; ratio?: number; sha12?: string;
        kind?: string; manual?: boolean; preferred?: boolean; standard?: boolean; accepted?: boolean;
        insufficient?: boolean; nonstandard?: boolean; reason?: string } | null;
    };
    crawlers?: Record<string, string>;
    crawler_details?: Record<string, { status?: string; dvdid?: string; title?: string; url?: string; reason?: string }>;
    copy?: { status?: string; source?: string; source_url?: string; plot?: string; translated?: boolean; error?: string; source_version?: { choice?: string; short_sha256?: string }; attempts?: CopyAttempt[]; attempt_summary?: AttemptSummary | null };
  };
  availability?: { nfo?: boolean };
  nfo_status?: 'present' | 'missing' | 'unknown'; nfo_file?: string;
  file_organizer?: { generated_files?: string[]; organized_files?: string[] };
  subtitle_files?: string[];
  collection?: FilmCollection;
  scan?: {
    message?: string; created_tasks?: number; discovered_files?: number; skipped_active?: number;
    decisions?: Decision[]; decisions_total?: number; incremental_counts?: Record<string, number>;
    gap_counts?: Record<string, number>; availability_counts?: Record<string, Record<string, number>>;
  };
  gap_batch?: {
    total_films: number; gap_total: number; gap_counts: Record<string, number>; created_tasks: number;
    skipped_complete: number; skipped_attention: number; skipped_active: number; failed: number;
    failures: { name?: string; reason: string }[]; message: string; child_ids?: string[];
  };
  gap_plan?: GapPlan;
  error?: string; incremental_reason?: string; log_entries?: { message: string; detail?: string }[]; log_tail?: string[];
};
export type ImageSearchVersion = { film_id: string; title: string; file_label: string };
/** Identifies the library history entry that opened a film, so its position can be restored. */
export type LibraryReturnState = { key: string; search: string };
/** Router state for the film detail: the list summary paints the first frame before the detail request lands. */
export type FilmLocationState = { imageSearchVersions?: ImageSearchVersion[]; film?: Task; libraryReturn?: LibraryReturnState };
export type TaskList = { items: Task[]; offset: number; limit: number; total: number; warnings?: (string | { error?: string; message?: string; name?: string })[] };
export type BatchRetrySkipped = { id: string; name?: string; reason: string };
export type BatchRetryResult = { tasks: Task[]; count: number; skipped: BatchRetrySkipped[]; scan?: boolean };
export type BatchClearResult = { deleted: number; deleted_ids: string[]; skipped: BatchRetrySkipped[] };
export type TaskSelectionItem = { id: string; status: string; retryable: boolean; clearable: boolean };
export type TaskSelection = { items: TaskSelectionItem[]; total: number };
export type GroupList = {
  groups: { key: string; name: string; count: number; covers: { id: string; v?: string }[]; avatar_id?: string; producer?: string }[];
  offset: number;
  total: number;
  warnings?: string[];
};
export type Preset = { id: string; name: string; form_values?: { summarizer?: { move_files?: boolean; existing_file_policy?: string; path?: { output_folder_pattern?: string } } } };
export type Inspection = { path: string; counts?: Record<string, number>; items: Decision[]; total: number; error?: string };
export type ScanInput = { input_directory: string; preset_id: string; skip_scraped: boolean; input_files?: string[] };
export type ScanResult = { tasks: Task[]; reused?: boolean; stopping?: boolean; plan?: boolean; plan_id?: string };
export type ScanSubmission = { response: ScanResult; payload: ScanInput; submittedAt: number };
export type GapPlan = {
  phase: 'queued' | 'scanning' | 'creating' | 'done'; message?: string;
  checked: number; total: number; items_total: number; items: Decision[];
  counts: Record<string, number>; gap_counts: Record<string, number>; gap_total: number;
  created: number; skipped_complete: number; skipped_attention: number; skipped_active: number;
  failed: number; failures: { name?: string; reason: string }[];
};
export type Browse = { path: string; parent: string | null; entries: { kind: 'file' | 'directory'; path: string; name: string; scraped?: boolean; unscraped?: number; size?: number; mtime?: number }[] };
export type Period = string;
export type RankSource = string;
export type Source = { id: RankSource; name: string; periods: Period[]; default_period?: Period };
export type CatalogFilm = {
  code: string; title: string; cover: string; source: string; owned: boolean; film_id: string | null;
  source_cover?: string; source_fanart?: string; backdrop?: string; source_url?: string; released_at?: string; rank?: number;
};
export type RankingVerificationInfo = {
  available: true; source: RankSource; period: Period; host: string; url: string;
  /** A challenge is pending_confirmation until an admin starts a session; refresh can reattach it. */
  auto?: boolean; id?: string; operation_id?: string; state?: string; phase?: string;
  page?: number; session_id?: string; viewable?: boolean; needs_interaction?: boolean;
  started_at?: string; expires_at?: string; version?: string; import_scope?: string;
  terminal_reason?: string; error?: string; error_code?: string;
};
export type RankingVerification = {
  id: string; state: 'starting' | 'waiting' | 'verifying' | 'done' | 'expired' | 'cancelled' | 'failed';
  source: RankSource; period: Period; host: string; session_id: string;
  expires_at: string; error: string; error_code: string;
};
export type Ranking = {
  source: RankSource; period: Period; source_url: string; fetched_at: string | null; failed_at?: string | null;
  imported_at?: string | null; import_origin?: string;
  import_scope?: 'first_page' | 'full' | '';
  imported_page?: number | null; imported_count?: number | null; total_items?: number | null;
  is_complete?: boolean;
  ttl_seconds?: number; stale: boolean; error: string | null; error_code?: string;
  verification?: RankingVerificationInfo;
  items: CatalogFilm[];
};
export type RankingSnapshots = { snapshot: Ranking | null; complete: Ranking | null };
export type Subscription = {
  id: string; kind: 'film' | 'actor'; value: string; name: string; source_url: string; paused: boolean;
  last_checked_at: string | null; last_result: 'unchecked' | 'ok' | 'empty' | 'error'; last_error: string;
  refreshing: boolean; items: CatalogFilm[];
};
export type Subscriptions = { refreshing: boolean; items: Subscription[] };
export type Actor = { id: string; name: string; url: string };
