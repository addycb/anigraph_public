// Print every clickable label in the "Similar by" picker on /anime/30,
// so we can pick the right selector for the graph screenshot.
const { chromium } = require('playwright');
const path = require('path');

(async () => {
  const ctx = await chromium.launchPersistentContext(
    path.join(__dirname, '.playwright-auth'),
    { headless: true, executablePath: '/usr/bin/brave-browser', viewport: { width: 1440, height: 900 } }
  );
  const page = ctx.pages()[0] || await ctx.newPage();
  await page.goto('https://anigraph.xyz/anime/30', { waitUntil: 'networkidle', timeout: 60000 });
  await page.waitForTimeout(2500);

  const candidates = await page.evaluate(() => {
    const out = [];
    document.querySelectorAll('button, [role="tab"], [role="option"], a, .chip, .tab, [class*="similar" i] *').forEach(el => {
      const txt = (el.textContent || '').trim();
      if (!txt || txt.length > 60) return;
      const cls = el.className?.toString?.() || '';
      const ariaLabel = el.getAttribute?.('aria-label') || '';
      out.push({ tag: el.tagName, text: txt, class: cls.slice(0, 80), aria: ariaLabel });
    });
    // dedupe by text
    const seen = new Set();
    return out.filter(o => { if (seen.has(o.text)) return false; seen.add(o.text); return true; });
  });

  console.log(JSON.stringify(candidates, null, 2));
  await ctx.close();
})();
