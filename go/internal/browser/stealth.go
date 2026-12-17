package browser

import (
	"encoding/json"
	"strings"
)

// stealthJSTemplate is a direct port of javsp_web/browser_stealth.py STEALTH_JS
// (via the P3a browserspike port, kept byte-identical).
// The only change is that the three host-specific constants (navigator.platform
// and the WebGL vendor/renderer pair) are substituted from the PlatformProfile
// so that navigator.platform cannot contradict the UA / Sec-CH-UA-Platform on a
// non-Linux host (the Python version hardcodes "Linux x86_64", which is correct
// for the Debian container but would be a contradiction on Windows).
//
// Placeholders use __X__ tokens instead of Go templates so the JS braces stay
// untouched.
const stealthJSTemplate = `
(() => {
  const defineGetter = (obj, prop, getter) => {
    try { Object.defineProperty(obj, prop, {get: getter, configurable: true}); } catch (error) {}
  };
  defineGetter(Navigator.prototype, 'webdriver', () => undefined);
  defineGetter(navigator, 'webdriver', () => undefined);
  defineGetter(Navigator.prototype, 'languages', () => ['zh-CN', 'zh']);
  defineGetter(navigator, 'languages', () => ['zh-CN', 'zh']);
  defineGetter(Navigator.prototype, 'language', () => 'zh-CN');
  defineGetter(Navigator.prototype, 'platform', () => '__NAV_PLATFORM__');
  defineGetter(Navigator.prototype, 'hardwareConcurrency', () => 8);
  defineGetter(Navigator.prototype, 'deviceMemory', () => 8);

  const makeMime = (type, suffixes, description, plugin) => ({
    type, suffixes, description, enabledPlugin: plugin,
  });
  const makeList = (items) => {
    const list = {};
    items.forEach((item, index) => {
      list[index] = item;
      if (item.name) list[item.name] = item;
      if (item.type) list[item.type] = item;
    });
    Object.defineProperty(list, 'length', {value: items.length, enumerable: false});
    list.item = (index) => items[index] || null;
    list.namedItem = (name) => items.find((item) => item.name === name || item.type === name) || null;
    list.refresh = () => {};
    try { Object.defineProperty(list, Symbol.iterator, {value: function* () { yield* items; }}); } catch (error) {}
    return list;
  };
  const pluginNames = [
    ['PDF Viewer', 'internal-pdf-viewer', 'Portable Document Format'],
    ['Chrome PDF Viewer', 'internal-pdf-viewer', 'Portable Document Format'],
    ['Chromium PDF Viewer', 'internal-pdf-viewer', 'Portable Document Format'],
    ['Microsoft Edge PDF Viewer', 'internal-pdf-viewer', 'Portable Document Format'],
    ['WebKit built-in PDF', 'internal-pdf-viewer', 'Portable Document Format'],
  ];
  const plugins = pluginNames.map(([name, filename, description]) => ({
    name, filename, description, length: 2,
  }));
  const pdfPlugin = plugins[0];
  const mimeTypes = [
    makeMime('application/pdf', 'pdf', 'Portable Document Format', pdfPlugin),
    makeMime('text/pdf', 'pdf', 'Portable Document Format', pdfPlugin),
  ];
  pdfPlugin[0] = mimeTypes[0];
  pdfPlugin[1] = mimeTypes[1];
  pdfPlugin.item = (index) => mimeTypes[index] || null;
  pdfPlugin.namedItem = (name) => mimeTypes.find((item) => item.type === name) || null;
  const pluginList = makeList(plugins);
  const mimeList = makeList(mimeTypes);
  defineGetter(Navigator.prototype, 'plugins', () => pluginList);
  defineGetter(navigator, 'plugins', () => pluginList);
  defineGetter(Navigator.prototype, 'mimeTypes', () => mimeList);
  defineGetter(navigator, 'mimeTypes', () => mimeList);

  if (window.Permissions && Permissions.prototype) {
    const originalQuery = Permissions.prototype.query;
    Permissions.prototype.query = function (parameters) {
      if (parameters && parameters.name === 'notifications' && window.Notification) {
        return Promise.resolve({state: Notification.permission, onchange: null});
      }
      return originalQuery.apply(this, arguments);
    };
  }

  window.chrome = window.chrome || {};
  if (!window.chrome.runtime) {
    window.chrome.runtime = {
      connect: function () {},
      sendMessage: function () {},
      onConnect: {addListener: function () {}, removeListener: function () {}},
      onMessage: {addListener: function () {}, removeListener: function () {}},
    };
  }

  const patchWebGL = (proto) => {
    if (!proto || !proto.getParameter) return;
    const original = proto.getParameter;
    proto.getParameter = function (parameter) {
      if (parameter === 0x9245) return '__WEBGL_VENDOR__';
      if (parameter === 0x9246) {
        return '__WEBGL_RENDERER__';
      }
      return original.apply(this, arguments);
    };
  };
  if (window.WebGLRenderingContext) patchWebGL(WebGLRenderingContext.prototype);
  if (window.WebGL2RenderingContext) patchWebGL(WebGL2RenderingContext.prototype);
})();
`

// StealthJS renders the ported stealth script for a platform profile.
func StealthJS(p PlatformProfile) string {
	replacer := strings.NewReplacer(
		"__NAV_PLATFORM__", jsStringEscape(p.NavigatorPlatform),
		"__WEBGL_VENDOR__", jsStringEscape(p.WebGLVendor),
		"__WEBGL_RENDERER__", jsStringEscape(p.WebGLRenderer),
	)
	return replacer.Replace(stealthJSTemplate)
}

func jsStringEscape(s string) string {
	return strings.ReplaceAll(strings.ReplaceAll(s, `\`, `\\`), "'", `\'`)
}

// UADataJSON is the JSON shape returned by navigator.userAgentData.toJSON().
type UADataJSON struct {
	Brands          []BrandVersion `json:"brands"`
	FullVersionList []BrandVersion `json:"fullVersionList"`
	Platform        string         `json:"platform"`
	PlatformVersion string         `json:"platformVersion"`
	Architecture    string         `json:"architecture"`
	Bitness         string         `json:"bitness"`
	Model           string         `json:"model"`
	Mobile          bool           `json:"mobile"`
	Wow64           bool           `json:"wow64"`
}

// ParseUAData converts the live browser's navigator.userAgentData JSON into
// CDP metadata. Reading the live values instead of guessing them keeps the
// GREASE brand text, platformVersion and full-version list byte-identical to
// what the installed Chrome would send natively, which is the whole point of
// "correct userAgentMetadata".
func ParseUAData(raw string) (UAMetadata, bool) {
	raw = strings.TrimSpace(raw)
	if raw == "" || raw == "null" {
		return UAMetadata{}, false
	}
	var data UADataJSON
	if err := json.Unmarshal([]byte(raw), &data); err != nil {
		return UAMetadata{}, false
	}
	if len(data.Brands) == 0 && data.Platform == "" {
		return UAMetadata{}, false
	}
	meta := UAMetadata{
		Brands:          data.Brands,
		FullVersionList: data.FullVersionList,
		Platform:        data.Platform,
		PlatformVersion: data.PlatformVersion,
		Architecture:    data.Architecture,
		Model:           data.Model,
		Mobile:          data.Mobile,
		Bitness:         data.Bitness,
		Wow64:           data.Wow64,
	}
	if meta.Brands == nil {
		meta.Brands = []BrandVersion{}
	}
	if meta.FullVersionList == nil {
		meta.FullVersionList = []BrandVersion{}
	}
	return meta, true
}

// JSReadUAData reads the live navigator.userAgentData (including high-entropy
// values via getHighEntropyValues) on the current page. toJSON() alone only
// carries the low-entropy brands/platform fields, which would leave
// fullVersionList/platformVersion/architecture/bitness empty in CDP metadata.
const JSReadUAData = `async () => {
  if (!navigator.userAgentData) return JSON.stringify(null);
  try {
    const high = await navigator.userAgentData.getHighEntropyValues([
      'brands', 'fullVersionList', 'platform', 'platformVersion',
      'architecture', 'model', 'mobile', 'bitness', 'wow64', 'uaFullVersion'
    ]);
    const low = navigator.userAgentData.toJSON ? navigator.userAgentData.toJSON() : {};
    return JSON.stringify(Object.assign({}, low, high));
  } catch (error) {
    return JSON.stringify(navigator.userAgentData.toJSON ? navigator.userAgentData.toJSON() : null);
  }
}`

// JSReadUA reads the live user agent string.
const JSReadUA = `() => navigator.userAgent`
