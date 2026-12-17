package tasks

import (
	"testing"

	"javsp-go/internal/contracts/pyjson"
)

// Python golden (javsp_web/task_logs.build_log_entries / log_text) for the
// detail log-entry projection. The expected strings are the exact compact JSON
// bytes Python produces (key order group/message/level/detail included).
type taskLogsGolden struct {
	Name              string         `json:"name"`
	Lines             []string       `json:"lines"`
	Status            string         `json:"status"`
	Error             string         `json:"error"`
	ImageRetryRunning bool           `json:"image_retry_running"`
	Organizer         map[string]any `json:"organizer"`
	Entries           string         `json:"entries"`
	Text              string         `json:"text"`
}

var taskLogsGoldens = []taskLogsGolden{
	{

		Name: "FixtureLogs",

		Lines: []string{"JAVSP_PROGRESS {\"stage\": \"metadata\", \"dvdid\": \"FIX-001\", \"title\": \"午夜信号\", \"duration\": 145, \"genre\": [\"Drama\"], \"actress\": [\"演员甲\"], \"producer\": \"片商甲\", \"publish_date\": \"2026-01-01\"}", "JAVSP_PROGRESS {\"stage\": \"output\", \"save_dir\": \"C:\\\\Users\\\\CRUZ\\\\AppData\\\\Local\\\\Temp\\\\b6-baseline-shadow\\\\fixture\\\\media\\\\FIX-001\", \"poster_file\": \"C:\\\\Users\\\\CRUZ\\\\AppData\\\\Local\\\\Temp\\\\b6-baseline-shadow\\\\fixture\\\\media\\\\FIX-001\\\\poster.png\", \"fanart_file\": \"C:\\\\Users\\\\CRUZ\\\\AppData\\\\Local\\\\Temp\\\\b6-baseline-shadow\\\\fixture\\\\media\\\\FIX-001\\\\fanart.jpg\"}", "metadata: 100% 午夜信号", "images: 100% done"},

		Status: "succeeded",

		Error: "",

		ImageRetryRunning: false,

		Organizer: nil,

		Entries: "[{\"group\":\"process\",\"message\":\"FIX-001 · 午夜信号\",\"level\":\"success\",\"detail\":\"\"},{\"group\":\"notes\",\"message\":\"metadata: 100% 午夜信号\",\"level\":\"info\",\"detail\":\"\"},{\"group\":\"notes\",\"message\":\"images: 100% done\",\"level\":\"info\",\"detail\":\"\"},{\"group\":\"result\",\"message\":\"任务完成\",\"level\":\"success\",\"detail\":\"\"}]",

		Text: "[\"FIX-001 · 午夜信号\",\"metadata: 100% 午夜信号\",\"images: 100% done\",\"任务完成\"]",
	},

	{

		Name: "FailedPlainLines",

		Lines: []string{"开始扫描", "CERTIFICATE_VERIFY_FAILED boom", "Traceback (most recent call last)", "  File \"x.py\", line 1", "ValueError: bad", "=> 捕获成功", "保留已有影片，跳过本次整理（never）", "https://example.com/a?token=1 失败"},

		Status: "failed",

		Error: "JavSP \u9000\u51fa\u7801: 1",

		ImageRetryRunning: false,

		Organizer: nil,

		Entries: "[{\"group\":\"notes\",\"message\":\"开始扫描\",\"level\":\"info\",\"detail\":\"\"},{\"group\":\"notes\",\"message\":\"HTTPS 证书验证失败，请检查系统 CA、代理证书及站点证书链\",\"level\":\"info\",\"detail\":\"\"},{\"group\":\"notes\",\"message\":\"=> 捕获成功\",\"level\":\"info\",\"detail\":\"\"},{\"group\":\"notes\",\"message\":\"保留已有影片，跳过本次整理（never）\",\"level\":\"info\",\"detail\":\"\"},{\"group\":\"notes\",\"message\":\"[站点地址] 失败\",\"level\":\"warning\",\"detail\":\"\"},{\"group\":\"result\",\"message\":\"任务失败\",\"level\":\"error\",\"detail\":\"JavSP 退出码: 1\"}]",

		Text: "[\"开始扫描\",\"HTTPS 证书验证失败，请检查系统 CA、代理证书及站点证书链\",\"=> 捕获成功\",\"保留已有影片，跳过本次整理（never）\",\"[站点地址] 失败\",\"任务失败：JavSP 退出码: 1\"]",
	},

	{

		Name: "StructuredEvents",

		Lines: []string{"JAVSP_PROGRESS {\"stage\": \"task\", \"status\": \"running\", \"total\": 2}", "JAVSP_PROGRESS {\"stage\": \"movie\", \"status\": \"running\", \"index\": 1, \"total\": 2}", "JAVSP_PROGRESS {\"stage\": \"metadata\", \"dvdid\": \"ABC-123\", \"title\": \"Title\"}", "JAVSP_PROGRESS {\"stage\": \"crawler\", \"name\": \"javsp.web.javbus\", \"status\": \"success\"}", "JAVSP_PROGRESS {\"stage\": \"crawler\", \"name\": \"javsp.web.javdb\", \"status\": \"retrying\", \"attempt\": 2}", "JAVSP_PROGRESS {\"stage\": \"crawler\", \"name\": \"javsp.web.jav321\", \"status\": \"failed\", \"reason\": \"HTTP 403 Forbidden\"}", "JAVSP_PROGRESS {\"stage\": \"images\", \"kind\": \"cover\", \"done\": 1, \"total\": 1, \"status\": \"completed\"}", "JAVSP_PROGRESS {\"stage\": \"images\", \"kind\": \"fanart\", \"done\": 2, \"total\": 3, \"status\": \"completed\", \"current\": 2}", "JAVSP_PROGRESS {\"stage\": \"images\", \"kind\": \"fanart\", \"done\": 2, \"total\": 3, \"status\": \"failed\", \"current\": 3, \"error\": \"timed out\"}", "JAVSP_PROGRESS {\"stage\": \"copy\", \"status\": \"translated\"}", "JAVSP_PROGRESS {\"stage\": \"summary\", \"done\": 1}", "JAVSP_PROGRESS {\"stage\": \"organization\", \"status\": \"skipped\", \"policy\": \"never\", \"reason\": \"existing_video\"}", "JAVSP_PROGRESS {\"stage\": \"movie\", \"status\": \"completed\", \"policy\": \"never\", \"retained_existing\": 1}", "JAVSP_PROGRESS {\"stage\": \"movie\", \"status\": \"running\", \"index\": 2, \"total\": 2}", "JAVSP_PROGRESS {\"stage\": \"file_organizer\", \"replaced_existing\": true, \"policy\": \"always\"}", "JAVSP_PROGRESS {\"stage\": \"movie\", \"status\": \"completed\"}", "JAVSP_PROGRESS {\"stage\": \"notice\", \"message\": \"hello 403\"}", "JAVSP_PROGRESS {\"stage\": \"task\", \"status\": \"completed\", \"total\": 2}"},

		Status: "succeeded",

		Error: "",

		ImageRetryRunning: false,

		Organizer: map[string]any{"replaced_existing": true},

		Entries: "[{\"group\":\"process\",\"message\":\"刮削影片 1/2\",\"level\":\"info\",\"detail\":\"\"},{\"group\":\"process\",\"message\":\"ABC-123 · Title\",\"level\":\"success\",\"detail\":\"\"},{\"group\":\"sources\",\"message\":\"javbus · 已取得资料\",\"level\":\"success\",\"detail\":\"\"},{\"group\":\"sources\",\"message\":\"javdb · 正在重试\",\"level\":\"muted\",\"detail\":\"任务已结束，未收到此步骤的完成结果\"},{\"group\":\"sources\",\"message\":\"jav321 · 失败\",\"level\":\"warning\",\"detail\":\"站点拒绝访问（403），请检查代理出口及该域名的 CookieCloud 登录状态\"},{\"group\":\"images\",\"message\":\"封面已下载\",\"level\":\"success\",\"detail\":\"\"},{\"group\":\"images\",\"message\":\"剧照 · 已下载 2/3 · 1 张失败\",\"level\":\"warning\",\"detail\":\"\"},{\"group\":\"images\",\"message\":\"第 3 张剧照下载失败\",\"level\":\"warning\",\"detail\":\"连接或读取超时，请检查网络后重试\"},{\"group\":\"process\",\"message\":\"影片简介 · 已写入中文简介并保留日文原文\",\"level\":\"success\",\"detail\":\"\"},{\"group\":\"process\",\"message\":\"资料汇总完成\",\"level\":\"success\",\"detail\":\"\"},{\"group\":\"result\",\"message\":\"已跳过整理 · 保留已有影片（不覆盖）\",\"level\":\"info\",\"detail\":\"\"},{\"group\":\"process\",\"message\":\"刮削影片 2/2\",\"level\":\"info\",\"detail\":\"\"},{\"group\":\"result\",\"message\":\"已覆盖已有影片（总是覆盖）\",\"level\":\"success\",\"detail\":\"\"},{\"group\":\"notes\",\"message\":\"站点拒绝访问（403），请检查代理出口及该域名的 CookieCloud 登录状态\",\"level\":\"info\",\"detail\":\"\"},{\"group\":\"result\",\"message\":\"任务完成\",\"level\":\"success\",\"detail\":\"跳过 1 部 · 覆盖 1 部\"}]",

		Text: "[\"刮削影片 1/2\",\"ABC-123 · Title\",\"javbus · 已取得资料\",\"javdb · 正在重试：任务已结束，未收到此步骤的完成结果\",\"jav321 · 失败：站点拒绝访问（403），请检查代理出口及该域名的 CookieCloud 登录状态\",\"封面已下载\",\"剧照 · 已下载 2/3 · 1 张失败\",\"第 3 张剧照下载失败：连接或读取超时，请检查网络后重试\",\"影片简介 · 已写入中文简介并保留日文原文\",\"资料汇总完成\",\"已跳过整理 · 保留已有影片（不覆盖）\",\"刮削影片 2/2\",\"已覆盖已有影片（总是覆盖）\",\"站点拒绝访问（403），请检查代理出口及该域名的 CookieCloud 登录状态\",\"任务完成：跳过 1 部 · 覆盖 1 部\"]",
	},
}

func TestBuildLogEntriesPythonGolden(t *testing.T) {
	for _, golden := range taskLogsGoldens {
		entries := BuildLogEntries(golden.Lines, golden.Status, golden.Error, golden.ImageRetryRunning, golden.Organizer)
		values := make([]any, len(entries))
		for i, entry := range entries {
			values[i] = entry
		}
		got, err := pyjson.Encode(values)
		if err != nil {
			t.Fatalf("%s: encode: %v", golden.Name, err)
		}
		if string(got) != golden.Entries {
			t.Fatalf("%s entries mismatch\n got: %s\nwant: %s", golden.Name, got, golden.Entries)
		}
		text, err := pyjson.Encode(LogText(entries))
		if err != nil {
			t.Fatalf("%s: encode text: %v", golden.Name, err)
		}
		if string(text) != golden.Text {
			t.Fatalf("%s text mismatch\n got: %s\nwant: %s", golden.Name, text, golden.Text)
		}
	}
}

func TestReadableErrorContract(t *testing.T) {
	cases := map[string]string{
		"HTTP 403 Forbidden":        "站点拒绝访问（403），请检查代理出口及该域名的 CookieCloud 登录状态",
		"certificate verify failed": "HTTPS 证书验证失败，请检查系统 CA、代理证书及站点证书链",
		"read timed out":            "连接或读取超时，请检查网络后重试",
		"未找到影片 ABC":                 "未找到匹配影片",
		"3 个抓取器均未获取到影片信息":           "所有数据源均未取得影片信息，请查看站点结果",
		"WinError 183 文件已存在":        "整理目标中的文件或目录已存在，请检查“整理输出目录”中已有的影片、封面或剧照后重试",
		"":                          "未知错误",
	}
	for input, want := range cases {
		if got := ReadableError(input); got != want {
			t.Fatalf("ReadableError(%q) = %q want %q", input, got, want)
		}
	}
}
