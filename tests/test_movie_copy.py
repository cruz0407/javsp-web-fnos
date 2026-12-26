"""Offline coverage for DMM plot preview, translation and confirmed saving."""
from __future__ import annotations

import json
import tempfile
import unittest
from pathlib import Path
from unittest.mock import Mock, patch

import requests
from fastapi import FastAPI
from fastapi.testclient import TestClient

from javsp_web import copy_translate, movie_copy, movie_copy_api, storage, tasks
from javsp_web.auth import current_user

FIXTURES = Path(__file__).parent / 'fixtures' / 'plot-fallback'


def dmm_response(payload, status=200):
    response = Mock(status_code=status)
    response.json.return_value = payload
    return response


def detail(title="日本語タイトル", plot="日本語の紹介", cid="test00001", maker="TEST-001"):
    item = {"id": cid, "title": title, "makerContentId": maker}
    if plot is not None:
        item["description"] = plot
    return {"data": {"ppvContent": item}}


def html_response(body, url, status=200):
    response = Mock(status_code=status, url=url)
    response.content = body.encode("utf-8")
    return response


class DmmFetchTests(unittest.TestCase):
    def setUp(self):
        self.enterContext(patch.object(movie_copy, "_network", return_value={}))
        self.post = self.enterContext(patch.object(movie_copy.requests, "post"))
        self.fallback = self.enterContext(patch.object(movie_copy, "_jav321_plot", return_value=None))

    def test_sanitized_dmm_response_returns_only_japanese_plot(self):
        self.post.return_value = dmm_response(detail())
        result = movie_copy.fetch_copy("TEST-001")
        self.assertEqual(result["original"], {"plot": "日本語の紹介"})
        self.assertEqual(result["source_url"], "https://video.dmm.co.jp/av/content/?id=test00001")
        self.assertEqual(set(result), {"code", "source", "source_url", "original"})
        self.assertNotIn("title", result["original"])
        self.assertEqual(self.post.call_args.kwargs["json"]["variables"], {"id": "test00001"})

    def test_missing_plot_is_rejected(self):
        self.post.return_value = dmm_response(detail(plot=None))
        with self.assertRaises(movie_copy.CopyError) as caught:
            movie_copy.fetch_copy("TEST-001")
        self.assertEqual(str(caught.exception), movie_copy.MISSING_PLOT)

    def test_search_fallback_keeps_only_the_matching_contract_number(self):
        missing = {"data": {"ppvContent": None}}
        search = {"data": {"legacySearchPPV": {"result": {"contents": [
            {"id": "h_1721fkos00006"}, {"id": "h_1721fkos00060"}]}}}}
        self.post.side_effect = [dmm_response(missing), dmm_response(missing), dmm_response(search),
                                 dmm_response(detail(cid="h_1721fkos00006", maker="FKOS-006"))]
        result = movie_copy.fetch_copy("FKOS-006")
        self.assertEqual(result["original"], {"plot": "日本語の紹介"})
        self.assertEqual(result["source_url"], "https://video.dmm.co.jp/av/content/?id=h_1721fkos00006")
        self.assertEqual(self.post.call_count, 4)

    def test_two_prefixed_catalogue_id_is_tried_and_identity_checked(self):
        missing = {"data": {"ppvContent": None}}
        self.post.side_effect = [dmm_response(missing),
                                 dmm_response(detail(cid="2smra00006", maker="SMRA-006"))]
        result = movie_copy.fetch_copy("SMRA-006")
        self.assertEqual(result["original"], {"plot": "日本語の紹介"})
        self.assertEqual(result["source_url"], "https://video.dmm.co.jp/av/content/?id=2smra00006")

    def test_two_prefixed_catalogue_id_still_rejects_a_different_film(self):
        missing = {"data": {"ppvContent": None}}
        self.post.side_effect = [dmm_response(missing),
                                 dmm_response(detail(cid="2smra00007", maker="SMRA-007")),
                                 dmm_response({"data": {"legacySearchPPV": {"result": {"contents": []}}}})]
        with self.assertRaises(movie_copy.CopyError) as caught:
            movie_copy.fetch_copy("SMRA-006")
        self.assertEqual(str(caught.exception), movie_copy.NOT_FOUND)

    def test_catalogue_ids_with_digit_letters_are_matched_without_a_wrong_neighbour(self):
        self.assertTrue(movie_copy._cid_matches("ABC2-009", "abc200009"))
        self.assertTrue(movie_copy._cid_matches("ABC2-009", "h_1abc200009"))
        self.assertFalse(movie_copy._cid_matches("ABC2-009", "abc200090"))
        self.assertFalse(movie_copy._cid_matches("ABC2-009", "abc100009"))

    def test_not_found_does_not_echo_upstream_body(self):
        self.post.side_effect = [dmm_response({"data": {"ppvContent": None}}),
                                 dmm_response({"data": {"ppvContent": None}}),
                                 dmm_response({"data": {"legacySearchPPV": {"result": {"contents": []}}}})]
        with self.assertRaises(movie_copy.CopyError) as caught:
            movie_copy.fetch_copy("TEST-001")
        self.assertEqual(str(caught.exception), movie_copy.NOT_FOUND)

    def test_blocked_timeout_and_parse_errors_stay_safe(self):
        cases = [
            (dmm_response({"secret": "sk-private-upstream"}, status=403), movie_copy.BLOCKED),
            (requests.Timeout("sk-private-proxy"), movie_copy.TIMEOUT),
            (dmm_response({"errors": [{"message": "sk-private-graphql"}]}), movie_copy.PARSE),
        ]
        for outcome, expected in cases:
            with self.subTest(expected=expected):
                self.post.side_effect = outcome if isinstance(outcome, Exception) else None
                self.post.return_value = None if isinstance(outcome, Exception) else outcome
                with self.assertRaises(movie_copy.CopyError) as caught:
                    movie_copy.fetch_copy("TEST-001")
                self.assertEqual(str(caught.exception), expected)
                self.assertNotIn("sk-private", str(caught.exception))
                self.fallback.assert_called()
                self.assertEqual(caught.exception.attempts[0]["source"], "dmm")
                self.assertEqual(caught.exception.attempts[0]["status"], "skipped")

    def test_numeric_prefix_is_kept_for_mium_queries_and_wrong_episode_is_rejected(self):
        self.assertEqual(movie_copy._guessed_cid("300MIUM-1436"), "300mium01436")
        self.assertTrue(movie_copy._cid_matches("300MIUM-1436", "300mium01436"))
        self.assertFalse(movie_copy._cid_matches("300MIUM-1436", "mium01436"))
        missing = {"data": {"ppvContent": None}}
        self.post.side_effect = [dmm_response(missing), dmm_response(missing),
                                 dmm_response({"data": {"legacySearchPPV": {"result": {"contents": [
                                     {"id": "300mium01437"}]}}}}),
                                 dmm_response(detail(cid="300mium01437", maker="300MIUM-1437"))]
        with self.assertRaises(movie_copy.CopyError) as caught:
            movie_copy.fetch_copy("300MIUM-1436")
        self.assertEqual(str(caught.exception), movie_copy.NOT_FOUND)

    def test_unrecognised_number_is_rejected_before_network(self):
        with self.assertRaisesRegex(movie_copy.CopyError, "番号格式"):
            movie_copy.fetch_copy("not a number")
        self.post.assert_not_called()


class PresetNetworkParityTests(unittest.TestCase):
    def test_manual_preset_fetch_and_explicit_network_send_same_request_options(self):
        network = {'timeout': 'PT9S', 'proxy_server': 'http://proxy.example.test:8080'}
        config = {'copywriting': {'copy_crawlers': ['dmm']}, 'network': network}
        reply = dmm_response(detail())
        with patch.object(movie_copy, '_copy_config', return_value=config), \
             patch.object(movie_copy.requests, 'post', return_value=reply) as manual_post:
            movie_copy.fetch_copy('TEST-001', preset_id='manual')
            manual_kwargs = dict(manual_post.call_args.kwargs)
        with patch.object(movie_copy.requests, 'post', return_value=reply) as auto_post:
            movie_copy.fetch_copy('TEST-001', preset_id='manual', network=dict(network),
                                  crawlers=['dmm'], config={})
            auto_kwargs = dict(auto_post.call_args.kwargs)
        self.assertEqual(manual_kwargs['timeout'], 9.0)
        self.assertEqual(manual_kwargs['timeout'], auto_kwargs['timeout'])
        self.assertEqual(manual_kwargs['proxies'],
                         {'http': 'http://proxy.example.test:8080',
                          'https': 'http://proxy.example.test:8080'})
        self.assertEqual(manual_kwargs['proxies'], auto_kwargs['proxies'])


class Jav321FallbackTests(unittest.TestCase):
    def setUp(self):
        self.enterContext(patch.object(movie_copy, "_network", return_value={}))
        self.post = self.enterContext(patch.object(movie_copy.requests, "post"))

    def dispatch(self, response_url, body=None, status=200):
        def post(url, **kwargs):
            if "json" in kwargs:
                variables = kwargs["json"].get("variables") or {}
                if "id" in variables:
                    return dmm_response({"data": {"ppvContent": None}})
                return dmm_response({"data": {"legacySearchPPV": {"result": {"contents": []}}}})
            return html_response(body or "", response_url, status)
        self.post.side_effect = post

    def test_dmm_missing_items_use_the_matching_jav321_plot(self):
        cases = [
            ("MIDE-307", "jav321-MIDE-307.html", "https://www.jav321.com/video/mide00307",
             "MIDE-307 の日本語あらすじ（フィクスチャ）。"),
            ("IPX-247", "jav321-IPX-247.html", "https://www.jav321.com/video/ipx00247",
             "IPX-247 の日本語あらすじ（フィクスチャ）。"),
        ]
        for code, fixture, source_url, plot in cases:
            with self.subTest(code=code):
                self.dispatch(source_url, FIXTURES.joinpath(fixture).read_text(encoding="utf-8"))
                result = movie_copy.fetch_copy(code)
                self.assertEqual(result, {
                    "code": code, "source": "jav321", "source_url": source_url,
                    "original": {"plot": plot},
                })

    def test_dmm_item_without_a_description_uses_the_matching_fallback(self):
        fallback = {
            "code": "MIDE-307", "source": "jav321",
            "source_url": "https://www.jav321.com/video/mide00307",
            "original": {"plot": "MIDE-307 の日本語あらすじ（フィクスチャ）。"},
        }

        def post(url, **kwargs):
            if "json" in kwargs:
                variables = kwargs["json"].get("variables") or {}
                if "id" in variables:
                    return dmm_response(detail(plot=None, cid="mide00307", maker="MIDE-307"))
                return dmm_response({"data": {"legacySearchPPV": {"result": {"contents": []}}}})
            return html_response(FIXTURES.joinpath("jav321-MIDE-307.html").read_text(encoding="utf-8"),
                                 "https://www.jav321.com/video/mide00307")
        self.post.side_effect = post
        with patch.object(movie_copy, "_jav321_plot", return_value=fallback):
            self.assertEqual(movie_copy.fetch_copy("MIDE-307"), fallback)

    def test_entry_without_a_description_does_not_publish_an_empty_plot(self):
        self.dispatch("https://www.jav321.com/video/300mium-1457",
                      FIXTURES.joinpath("jav321-MIUM-1457.html").read_text(encoding="utf-8"))
        with self.assertRaises(movie_copy.CopyError) as caught:
            movie_copy.fetch_copy("MIUM-1457")
        self.assertEqual(str(caught.exception), movie_copy.NOT_FOUND)

    def test_jav321_404_keeps_the_original_not_found_result(self):
        self.dispatch("https://www.jav321.com/search", status=404)
        with self.assertRaises(movie_copy.CopyError) as caught:
            movie_copy.fetch_copy("PPPD-451")
        self.assertEqual(str(caught.exception), movie_copy.NOT_FOUND)

    def test_numeric_prefix_is_ignored_for_the_same_series_and_episode(self):
        self.dispatch("https://www.jav321.com/video/300mium-1457",
                      FIXTURES.joinpath("jav321-300MIUM-1457.html").read_text(encoding="utf-8"))
        result = movie_copy.fetch_copy("300MIUM-1457", network={}, crawlers=["jav321"], config={})
        self.assertEqual(result["source"], "jav321")
        self.assertIn("prefix フィクスチャ", result["original"]["plot"])
        self.assertTrue(movie_copy._same_film("300MIUM-1457", "MIUM-1457"))
        self.assertFalse(movie_copy._same_film("300MIUM-1436", "300MIUM-1437"))

    def test_a_different_number_from_jav321_is_rejected(self):
        self.dispatch("https://www.jav321.com/video/ipx00247",
                      FIXTURES.joinpath("jav321-IPX-247.html").read_text(encoding="utf-8"))
        with self.assertRaises(movie_copy.CopyError) as caught:
            movie_copy.fetch_copy("MIDE-307")
        self.assertEqual(str(caught.exception), movie_copy.NOT_FOUND)


class Jav321DiscoveryTests(unittest.TestCase):
    def setUp(self):
        self.enterContext(patch.object(movie_copy, "_network", return_value={}))
        self.post = self.enterContext(patch.object(movie_copy.requests, "post"))
        self.get = self.enterContext(patch.object(movie_copy.requests, "get"))

    def fixture(self, name):
        return FIXTURES.joinpath(name).read_text(encoding="utf-8")

    def routes(self, post_url, post_body, get_routes=None, post_status=200):
        def post(url, **kwargs):
            if isinstance(post_body, Exception):
                raise post_body
            return html_response(post_body, post_url, post_status)

        def get(url, **kwargs):
            for key, value in (get_routes or {}).items():
                if url.endswith(key):
                    if isinstance(value, Exception):
                        raise value
                    body, status = value if isinstance(value, tuple) else (value, 200)
                    return html_response(body, url, status)
            return html_response("", url, 404)

        self.post.side_effect = post
        self.get.side_effect = get

    def test_current_panel_layout_reads_the_plot_row(self):
        page = self.fixture("jav321-SAMPLE-001-current.html")
        self.routes("https://www.jav321.com/video/sample00001", page)
        result = movie_copy.fetch_copy("SAMPLE-001", network={}, crawlers=["jav321"], config={})
        self.assertEqual(result["source"], "jav321")
        self.assertEqual(result["source_url"], "https://www.jav321.com/video/sample00001")
        self.assertEqual(result["original"],
                         {"plot": "SAMPLE-001 の日本語あらすじ（合成フィクスチャ）。"})
        self.assertNotIn("OTHER-001", result["original"]["plot"])
        self.assertNotIn("合成作品", result["original"]["plot"])

    def test_nested_description_layout_keeps_nested_text(self):
        page = self.fixture("jav321-SAMPLE-002-nested.html")
        self.routes("https://www.jav321.com/video/sample00002", page)
        result = movie_copy._jav321_plot("SAMPLE-002", {})
        self.assertEqual(result["original"],
                         {"plot": "SAMPLE-002 の入れ子あらすじ（合成フィクスチャ）。 二行目も読み取る。"})

    def test_search_result_list_matches_the_code_then_fetches_its_detail(self):
        listing = self.fixture("jav321-SAMPLE-003-list.html")
        detail = self.fixture("jav321-SAMPLE-001-current.html")
        self.routes("https://www.jav321.com/snp/sample/1", listing,
                    {"/video/sample00001": detail})
        result = movie_copy._jav321_plot("SAMPLE-001", {})
        self.assertEqual(result["source_url"], "https://www.jav321.com/video/sample00001")
        self.assertIn("SAMPLE-001 の日本語あらすじ", result["original"]["plot"])
        self.assertEqual(self.get.call_count, 1)
        self.assertTrue(self.get.call_args.args[0].endswith("/video/sample00001"))

    def test_generated_detail_candidate_is_used_when_search_page_is_unrecognized(self):
        vague = self.fixture("jav321-SAMPLE-006-unexpected.html")
        detail = self.fixture("jav321-SAMPLE-001-current.html")
        self.routes("https://www.jav321.com/search", vague,
                    {"/video/sample00001": detail})
        result = movie_copy._jav321_plot("SAMPLE-001", {})
        self.assertEqual(result["source_url"], "https://www.jav321.com/video/sample00001")
        self.assertEqual(result["original"],
                         {"plot": "SAMPLE-001 の日本語あらすじ（合成フィクスチャ）。"})

    def test_no_result_page_is_not_found_for_fc2_and_caribbean_codes(self):
        page = self.fixture("jav321-SAMPLE-004-noresult.html")
        from javsp_web.copy_crawlers import attempt_bucket

        for code in ("FC2-0000001", "121914-760"):
            with self.subTest(code=code):
                self.routes("https://www.jav321.com/search", page)
                with self.assertRaises(movie_copy.CopyError) as caught:
                    movie_copy.fetch_copy(code, network={}, crawlers=["jav321"], config={})
                attempt = caught.exception.attempts[0]
                self.assertEqual(attempt["source"], "jav321")
                self.assertEqual(attempt["result"], "not_found")
                self.assertEqual(attempt["reason"], movie_copy.JAV321_NOT_FOUND)
                self.assertEqual(attempt_bucket(attempt["result"]), "empty")
                self.assertEqual(str(caught.exception), movie_copy.NOT_FOUND)

    def test_explicit_no_result_page_keeps_candidate_detail_timeout(self):
        page = self.fixture("jav321-SAMPLE-004-noresult.html")
        self.routes("https://www.jav321.com/search", page,
                    {"/video/sample00001": requests.Timeout("sk-private-timeout")})
        with self.assertRaises(movie_copy.CopyError) as caught:
            movie_copy.fetch_copy("SAMPLE-001", network={}, crawlers=["jav321"], config={})
        attempt = caught.exception.attempts[0]
        self.assertEqual(attempt["result"], "timeout")
        self.assertEqual(attempt["reason"], movie_copy.JAV321_TIMEOUT)
        self.assertEqual(str(caught.exception), movie_copy.JAV321_TIMEOUT)
        self.assertNotIn("sk-private", str(caught.exception))
        # Control: same empty result page with every candidate detail 404.
        self.routes("https://www.jav321.com/search", page)
        with self.assertRaises(movie_copy.CopyError) as caught:
            movie_copy.fetch_copy("SAMPLE-001", network={}, crawlers=["jav321"], config={})
        self.assertEqual(caught.exception.attempts[0]["result"], "not_found")
        self.assertEqual(str(caught.exception), movie_copy.NOT_FOUND)

    def test_unrecognized_page_is_parse_error_and_never_echoes_the_body(self):
        page = self.fixture("jav321-SAMPLE-006-unexpected.html")
        self.routes("https://www.jav321.com/search", page)
        with self.assertRaises(movie_copy.CopyError) as caught:
            movie_copy.fetch_copy("SAMPLE-001", network={}, crawlers=["jav321"], config={})
        attempt = caught.exception.attempts[0]
        self.assertEqual(attempt["result"], "parse_error")
        self.assertEqual(str(caught.exception), movie_copy.JAV321_PARSE)
        self.assertNotIn("SENTINEL-RAW-PAGE-BODY", str(caught.exception))
        self.assertNotIn("SENTINEL-RAW-PAGE-BODY", attempt["reason"])

    def test_challenge_page_is_blocked_and_keeps_the_message_safe(self):
        page = self.fixture("jav321-SAMPLE-005-challenge.html")
        self.routes("https://www.jav321.com/search", page)
        with self.assertRaises(movie_copy.CopyError) as caught:
            movie_copy.fetch_copy("SAMPLE-001", network={}, crawlers=["jav321"], config={})
        attempt = caught.exception.attempts[0]
        self.assertEqual(attempt["result"], "blocked")
        self.assertEqual(str(caught.exception), movie_copy.JAV321_BLOCKED)
        self.assertNotIn("合成验证页", str(caught.exception))
        self.assertNotIn("Just a moment", attempt["reason"])

    def test_matching_detail_without_plot_is_empty_plot(self):
        page = self.fixture("jav321-SAMPLE-007-empty.html")
        self.routes("https://www.jav321.com/video/sample00003", page)
        with self.assertRaises(movie_copy.CopyError) as caught:
            movie_copy.fetch_copy("SAMPLE-003", network={}, crawlers=["jav321"], config={})
        attempt = caught.exception.attempts[0]
        self.assertEqual(attempt["result"], "empty_plot")
        self.assertEqual(attempt["reason"], movie_copy.JAV321_NO_PLOT)
        self.assertEqual(str(caught.exception), movie_copy.NOT_FOUND)

    def test_search_timeout_and_network_errors_keep_their_status(self):
        cases = [
            (requests.Timeout("sk-private-timeout"), "timeout", movie_copy.JAV321_TIMEOUT),
            (requests.ConnectionError("sk-private-network"), "network_error", movie_copy.JAV321_NETWORK),
        ]
        for outcome, status, message in cases:
            with self.subTest(status=status):
                self.routes("https://www.jav321.com/search", outcome)
                with self.assertRaises(movie_copy.CopyError) as caught:
                    movie_copy.fetch_copy("SAMPLE-001", network={}, crawlers=["jav321"], config={})
                attempt = caught.exception.attempts[0]
                self.assertEqual(attempt["result"], status)
                self.assertEqual(attempt["reason"], message)
                self.assertEqual(str(caught.exception), message)
                self.assertNotIn("sk-private", str(caught.exception))

    def test_candidate_detail_timeout_and_blocked_are_not_parse_errors(self):
        vague = self.fixture("jav321-SAMPLE-006-unexpected.html")
        self.routes("https://www.jav321.com/search", vague,
                    {"/video/sample00001": requests.Timeout("sk-private-timeout")})
        with self.assertRaises(movie_copy.CopyError) as caught:
            movie_copy.fetch_copy("SAMPLE-001", network={}, crawlers=["jav321"], config={})
        self.assertEqual(caught.exception.attempts[0]["result"], "timeout")
        self.assertEqual(str(caught.exception), movie_copy.JAV321_TIMEOUT)

        self.routes("https://www.jav321.com/search", vague,
                    {"/video/sample00001": (
                        self.fixture("jav321-SAMPLE-005-challenge.html"), 200)})
        with self.assertRaises(movie_copy.CopyError) as caught:
            movie_copy.fetch_copy("SAMPLE-001", network={}, crawlers=["jav321"], config={})
        self.assertEqual(caught.exception.attempts[0]["result"], "blocked")


class NumericPrefixCodeTests(unittest.TestCase):
    def test_filename_detection_keeps_the_numeric_maker_prefix(self):
        from javsp.avid import get_id

        self.assertEqual(get_id('300MIUM-1436.mp4'), '300MIUM-1436')
        self.assertEqual(get_id('300MIUM1436.mp4'), '300MIUM-1436')
        self.assertEqual(get_id('SMRA-006.mp4'), 'SMRA-006')

    def test_grouping_identity_is_stable_for_old_and_new_mium_numbers(self):
        from javsp_web.incremental import identity

        self.assertEqual(identity('300MIUM-1436'), identity('MIUM-1436'))
        self.assertNotEqual(identity('300MIUM-1436'), identity('300MIUM-1437'))


class AirAVCopyChainTests(unittest.TestCase):
    def setUp(self):
        from lxml import html as lxml_html
        from javsp.web import airavfix

        self.airavfix = airavfix
        self.lxml_html = lxml_html
        root = FIXTURES
        self.search = (root / "airav-IPX-999-search.html").read_text(encoding="utf-8")
        self.detail = (root / "airav-IPX-999-detail.html").read_text(encoding="utf-8")
        self.empty = (root / "airav-IPX-999-empty.html").read_text(encoding="utf-8")
        self.wrong = (root / "airav-MIDE-307-wrong.html").read_text(encoding="utf-8")

    def fake_fetch(self, detail=None):
        def fetch(url, dvdid):
            return self.lxml_html.fromstring(self.search if "search_result" in url else (detail or self.detail))
        return fetch

    def test_first_unreachable_source_uses_airav_and_stops(self):
        fallback = self.enterContext(patch.object(movie_copy, "_jav321_plot"))
        with patch.object(movie_copy, "_dmm_copy", side_effect=movie_copy.CopyError(movie_copy.NOT_FOUND)), \
             patch.object(self.airavfix, "_fetch", side_effect=self.fake_fetch()):
            result = movie_copy.fetch_copy("IPX-999", network={}, crawlers=["dmm", "airavfix", "jav321"],
                                           config={})
        self.assertEqual(result["source"], "airavfix")
        self.assertEqual(result["original"], {"plot": "IPX-999 の日本語あらすじ（AirAV フィクスチャ）。"})
        self.assertEqual([item["status"] for item in result.attempts], ["skipped", "success"])
        self.assertEqual(result.attempts[0]["source"], "dmm")
        fallback.assert_not_called()

    def test_wrong_code_from_airav_is_rejected_and_next_source_wins(self):
        fallback = {"code": "MIDE-307", "source": "jav321", "source_url": "https://www.jav321.com/video/mide00307",
                    "original": {"plot": "MIDE-307 の日本語あらすじ（フィクスチャ）。"}}
        with patch.object(self.airavfix, "_fetch", side_effect=self.fake_fetch(self.wrong)), \
             patch.object(movie_copy, "_jav321_plot", return_value=fallback):
            result = movie_copy.fetch_copy("MIDE-307", network={}, crawlers=["airavfix", "jav321"], config={})
        self.assertEqual(result["source"], "jav321")
        self.assertEqual(result["original"]["plot"], fallback["original"]["plot"])
        self.assertEqual(result.attempts[0]["status"], "skipped")
        self.assertIn("抓取失败", result.attempts[0]["reason"])

    def test_empty_airav_plot_continues_to_next_source(self):
        fallback = {"code": "IPX-999", "source": "jav321", "source_url": "https://www.jav321.com/video/ipx00999",
                    "original": {"plot": "IPX-999 の予備あらすじ。"}}
        with patch.object(self.airavfix, "_fetch", side_effect=self.fake_fetch(self.empty)), \
             patch.object(movie_copy, "_jav321_plot", return_value=fallback):
            result = movie_copy.fetch_copy("IPX-999", network={}, crawlers=["airavfix", "jav321"], config={})
        self.assertEqual(result["source"], "jav321")
        self.assertIn("未返回简介", result.attempts[0]["reason"])

    def test_crawler_result_for_another_code_is_rejected_even_without_an_exception(self):
        fake = type("Fake", (), {})()
        def parse(movie):
            movie.dvdid = "OTHER-001"
            movie.plot = "别人的简介"
            movie.url = "https://example.invalid/other"
        fake.parse_data = parse
        fallback = {"code": "IPX-999", "source": "jav321", "source_url": "https://www.jav321.com/video/ipx00999",
                    "original": {"plot": "IPX-999 の予備あらすじ。"}}
        with patch("javsp.crawler_sources.load_crawler", return_value=fake), \
             patch.object(movie_copy, "_jav321_plot", return_value=fallback):
            result = movie_copy.fetch_copy("IPX-999", network={}, crawlers=["airavfix", "jav321"], config={})
        self.assertEqual(result["source"], "jav321")
        self.assertIn("番号与目标不一致", result.attempts[0]["reason"])


class MovieCopyApiTests(unittest.TestCase):
    def setUp(self):
        temporary = tempfile.TemporaryDirectory()
        self.addCleanup(temporary.cleanup)
        self.folder = Path(temporary.name)
        old = storage.DATA_DIR
        for name, value in list(vars(storage).items()):
            if isinstance(value, Path) and value.is_relative_to(old):
                self.enterContext(patch.object(storage, name, self.folder / value.relative_to(old)))
        self.enterContext(patch.object(tasks, "DATA_DIR", self.folder))
        self.enterContext(patch.object(tasks, "_logs", {}))
        self.folder.joinpath("copy-one.mp4").write_bytes(b"video")
        self.record = self.task("copy-one")
        storage.save_tasks([self.record])
        self.fetch = self.enterContext(patch.object(movie_copy, "fetch_copy", return_value={
            "code": "TEST-001", "source": "dmm",
            "source_url": "https://video.dmm.co.jp/av/content/?id=test00001",
            "original": {"plot": "日本語の紹介"},
        }))
        self.translate = self.enterContext(patch.object(
            copy_translate, "translate_values_with_engines",
            return_value=({"plot": "中文简介"}, "", "google")))
        self.client = self.make_client({"username": "editor", "role": "operator"})

    def task(self, task_id, **kw):
        return dict(id=task_id, created_at="2026-09-23T12:00:00+00:00", status="succeeded",
                    input_directory=str(self.folder / f"{task_id}.mp4"), file_name=task_id,
                    log_tail=["JAVSP_PROGRESS " + json.dumps({
                        "stage": "metadata", "dvdid": "TEST-001", "title": "旧标题",
                        "plot": "旧简介", "actress": ["演员A"],
                    }, ensure_ascii=False)], **kw)

    def make_client(self, user):
        app = FastAPI()
        app.include_router(movie_copy_api.router)
        if user is not None:
            app.dependency_overrides[current_user] = lambda: user
        client = TestClient(app)
        self.addCleanup(client.close)
        return client

    def metadata(self, task_id="copy-one"):
        return tasks.get_task(task_id)["progress"]["metadata"]

    def test_metadata_edit_requires_login_but_existing_editor_role_can_fetch_and_save(self):
        anonymous = self.make_client(None)
        self.assertEqual(anonymous.post("/api/tasks/copy-one/copy/fetch", json={}).status_code, 401)
        self.assertEqual(anonymous.put("/api/tasks/copy-one/copy", json={"plot": "x"}).status_code, 401)
        preview = self.client.post("/api/tasks/copy-one/copy/fetch", json={})
        self.assertEqual(preview.status_code, 200)
        self.assertEqual(preview.json()["original"], {"plot": "日本語の紹介"})
        saved = self.client.put("/api/tasks/copy-one/copy", json={"plot": "中文简介"})
        self.assertEqual(saved.status_code, 200)
        self.assertEqual(self.metadata()["plot"], "中文简介")

    def test_fetch_only_previews_original_and_never_changes_saved_copy(self):
        response = self.client.post("/api/tasks/copy-one/copy/fetch", json={"translate": False})
        self.assertEqual(response.status_code, 200)
        data = response.json()
        self.assertEqual(data["original"], {"plot": "日本語の紹介"})
        self.assertNotIn("title", data["original"])
        self.assertIsNone(data["translated"])
        self.assertEqual(data["translation_error"], "")
        self.assertNotIn("api_key", json.dumps(data))
        self.translate.assert_not_called()
        self.assertEqual((self.metadata()["title"], self.metadata()["plot"]), ("旧标题", "旧简介"))

    def test_translation_preview_is_optional_and_only_sends_plot(self):
        response = self.client.post("/api/tasks/copy-one/copy/fetch", json={"translate": True})
        self.assertEqual(response.status_code, 200)
        self.assertEqual(response.json()["translated"], {"plot": "中文简介"})
        self.translate.assert_called_once_with("TEST-001", ["演员A"],
                                               {"plot": "日本語の紹介"},
                                               copy_translate.DEFAULT_ENGINES)
        self.assertEqual(self.metadata()["title"], "旧标题")

    def test_partial_save_updates_plot_and_leaves_title_intact(self):
        self.fetch.return_value["original"] = {"plot": ""}
        preview = self.client.post("/api/tasks/copy-one/copy/fetch", json={}).json()
        self.assertEqual(preview["original"]["plot"], "")
        response = self.client.put("/api/tasks/copy-one/copy", json={"title": "非法标题", "plot": "新简介"})
        self.assertEqual(response.status_code, 200)
        self.assertEqual((self.metadata()["title"], self.metadata()["plot"]), ("旧标题", "新简介"))

    def test_translation_failure_keeps_original_preview_and_reports_safe_error(self):
        self.translate.return_value = (None, "简介：google: 请求超时；mymemory: 服务不可用", "")
        response = self.client.post("/api/tasks/copy-one/copy/fetch", json={"translate": True})
        self.assertEqual(response.status_code, 200)
        data = response.json()
        self.assertIsNone(data["translated"])
        self.assertEqual(data["original"]["plot"], "日本語の紹介")
        self.assertIn("google", data["translation_error"])
        self.assertEqual((self.metadata()["title"], self.metadata()["plot"]), ("旧标题", "旧简介"))

    def test_save_refreshes_plot_and_preserves_title_and_other_manual_fields(self):
        self.record["metadata_override"] = {"dvdid": "TEST-001", "producer": "手工片商", "actress": ["手工演员"]}
        storage.save_tasks([self.record])
        preview = self.client.post("/api/tasks/copy-one/copy/fetch", json={}).json()
        self.assertFalse(preview["existing"]["manual"])
        self.assertEqual((self.metadata()["title"], self.metadata()["plot"]), ("旧标题", "旧简介"))
        response = self.client.put("/api/tasks/copy-one/copy",
                                   json={"title": "非法标题", "plot": "中文简介"})
        self.assertEqual(response.status_code, 200)
        metadata = self.metadata()
        self.assertEqual((metadata["title"], metadata["plot"]), ("旧标题", "中文简介"))
        self.assertEqual((metadata["producer"], metadata["actress"]), ("手工片商", ["手工演员"]))

    def test_existing_manual_plot_is_reported_and_never_overwritten_by_fetch(self):
        self.record["metadata_override"] = {"dvdid": "TEST-001", "title": "手工标题", "plot": "手工简介"}
        storage.save_tasks([self.record])
        data = self.client.post("/api/tasks/copy-one/copy/fetch", json={"translate": True}).json()
        self.assertTrue(data["existing"]["manual"])
        self.assertEqual(data["existing"]["plot"], "手工简介")
        self.assertEqual((self.metadata()["title"], self.metadata()["plot"]), ("手工标题", "手工简介"))

    def test_fetch_failure_is_safe_and_does_not_touch_saved_copy(self):
        self.fetch.side_effect = movie_copy.CopyError(movie_copy.BLOCKED)
        response = self.client.post("/api/tasks/copy-one/copy/fetch", json={})
        self.assertEqual(response.status_code, 502)
        self.assertEqual(response.json()["detail"], movie_copy.BLOCKED)
        self.assertEqual((self.metadata()["title"], self.metadata()["plot"]), ("旧标题", "旧简介"))

    def test_empty_save_request_is_rejected(self):
        response = self.client.put("/api/tasks/copy-one/copy", json={"plot": "   "})
        self.assertEqual(response.status_code, 400)
        self.assertEqual(self.metadata()["title"], "旧标题")


if __name__ == "__main__":
    unittest.main()
