"""手动刮削面板 / 路径浏览对话框的结构与脚本静态检查。"""
from __future__ import annotations

import unittest
from pathlib import Path

ROOT = Path(__file__).resolve().parent.parent
HTML = (ROOT / "javsp_web" / "web" / "index.html").read_text(encoding="utf-8")
APP_JS = (ROOT / "javsp_web" / "web" / "assets" / "app.js").read_text(encoding="utf-8")
CSS = (ROOT / "javsp_web" / "web" / "assets" / "overrides.css").read_text(encoding="utf-8")


class ScrapePanelMarkupTests(unittest.TestCase):
    def test_path_field_groups_input_and_browse_button(self):
        self.assertIn('class="path-field"', HTML)
        field_start = HTML.index('class="path-field"')
        field_end = HTML.index("</div>", field_start)
        fragment = HTML[field_start:field_end]
        self.assertIn('id="input-directory"', fragment)
        self.assertIn('id="docker-path-browser"', fragment)

    def test_recent_path_chips_container_exists(self):
        self.assertIn('id="path-recent-chips"', HTML)

    def test_scrape_scope_and_status_ui(self):
        for marker in ('id="check-scrape-status"', 'name="scrape-scope"', 'value="skip"', 'value="all"', 'id="scrape-status-result"'):
            self.assertIn(marker, HTML)
        self.assertIn("skip_scraped", APP_JS)
        self.assertIn("/api/scrape-status", APP_JS)
        self.assertIn("checkScrapeStatus", APP_JS)

    def test_browser_marks_scraped_and_filters(self):
        self.assertIn('id="path-browser-only-unscraped"', HTML)
        self.assertIn("scrape-badge", APP_JS)
        self.assertIn("onlyUnscraped", APP_JS)
        self.assertIn(".scrape-badge.scraped", CSS)

    def test_dialog_has_breadcrumb_search_recent_and_footer(self):
        for marker in (
            'id="path-browser-breadcrumb"',
            'id="path-browser-search"',
            'id="path-browser-recent"',
            'id="path-browser-up"',
            'id="path-browser-refresh"',
            'id="path-browser-list"',
            'id="path-browser-count"',
            'id="path-browser-current"',
            'id="path-browser-choose"',
        ):
            self.assertIn(marker, HTML)

    def test_styles_present(self):
        for marker in (".path-field", ".path-recent-chips", ".path-chip", ".path-browser-breadcrumb", ".path-browser-row.selected", ".path-browser-empty", ".path-browser-loading"):
            self.assertIn(marker, CSS)


class ScrapePanelScriptTests(unittest.TestCase):
    def test_history_helpers_use_api(self):
        self.assertIn("/api/path-history", APP_JS)
        self.assertIn("async function loadPathHistory", APP_JS)
        self.assertIn("async function savePathHistory", APP_JS)
        self.assertIn("renderRecentPathChips", APP_JS)

    def test_browse_dialog_renders_breadcrumb_and_rows(self):
        self.assertIn("renderPathBreadcrumb", APP_JS)
        self.assertIn("pathBrowserVisibleEntries", APP_JS)
        self.assertIn("path-browser-entry-meta", APP_JS)

    def test_keyboard_navigation(self):
        for key in ("ArrowDown", "ArrowUp", "Backspace"):
            self.assertIn(key, APP_JS)

    def test_dialog_remembers_last_path_before_root(self):
        self.assertIn("history.last || '/'", APP_JS)

    def test_choose_and_select_persist_history(self):
        self.assertIn("savePathHistory(chosen)", APP_JS)
        self.assertIn("savePathHistory(path)", APP_JS)

    def test_row_action_button_enters_directory(self):
        self.assertIn('data-path-browser-action="enter"', APP_JS)
        self.assertIn("pathBrowserActivateRow(row)", APP_JS)

    def test_choose_prefers_selected_folder(self):
        self.assertIn("selected.kind === 'directory'", APP_JS)
        self.assertIn("let chosen = state.pathBrowser.currentPath", APP_JS)


if __name__ == "__main__":
    unittest.main()
