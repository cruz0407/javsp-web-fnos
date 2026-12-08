// Separate probe for the real JavLibrary/F101W source. It does not use a
// fixture, extension, cookies or any verification bypass, and is not part of
// the fixture E2E. Run: node frontend/tests/javlibrary-real-source-probe.cjs
const { mkdir } = require('node:fs/promises');
const path = require('node:path');
const { chromium } = require('playwright');

const url = 'https://www.f101w.com/cn/vl_bestrated.php?mode=1&page=1';
const shots = path.resolve(__dirname, '../../docs/reports/javlibrary-browser-refresh');

(async () => {
  const browser = await chromium.launch();
  try {
    const page = await browser.newPage({ viewport: { width: 1440, height: 900 } });
    const response = await page.goto(url, { waitUntil: 'domcontentloaded', timeout: 30000 });
    await page.waitForTimeout(1500);
    const evidence = {
      requested_url: url,
      final_url: page.url(),
      status: response?.status() ?? null,
      server: response?.headers().server ?? '',
      cf_mitigated: response?.headers()['cf-mitigated'] ?? '',
      title: await page.title().catch(() => ''),
      body_prefix: (await page.locator('body').innerText().catch(() => '')).slice(0, 240),
    };
    await mkdir(shots, { recursive: true });
    await page.screenshot({ path: path.join(shots, 'real-source-probe.png'), animations: 'disabled' });
    console.log(JSON.stringify(evidence, null, 2));
  } finally {
    await browser.close();
  }
})().catch(error => { console.error(error); process.exitCode = 1; });
