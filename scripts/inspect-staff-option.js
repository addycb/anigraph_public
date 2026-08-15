const { chromium } = require('playwright');
const path = require('path');

(async () => {
  const ctx = await chromium.launchPersistentContext(
    path.join(__dirname, '.playwright-auth'),
    { headless: true, executablePath: '/usr/bin/brave-browser', viewport: { width: 1440, height: 900 } }
  );
  const page = ctx.pages()[0] || await ctx.newPage();
  await page.goto('https://anigraph.xyz/anime/30', { waitUntil: 'networkidle', timeout: 60000 });
  await page.waitForTimeout(2000);

  // Open the picker
  await page.evaluate(() => document.querySelector('.hero-similar-trigger')?.click());
  await page.waitForTimeout(500);

  // Find all visible elements containing exactly "Staff" with full location info
  const matches = await page.evaluate(() => {
    const out = [];
    document.querySelectorAll('*').forEach(el => {
      if (el.children.length === 0 && (el.textContent || '').trim() === 'Staff') {
        const r = el.getBoundingClientRect();
        if (r.width === 0 || r.height === 0) return;
        const path = [];
        let cur = el;
        for (let i = 0; i < 5 && cur; i++) {
          path.push(`${cur.tagName.toLowerCase()}${cur.className ? '.' + String(cur.className).split(' ').slice(0,2).join('.') : ''}`);
          cur = cur.parentElement;
        }
        out.push({
          tag: el.tagName,
          x: Math.round(r.x), y: Math.round(r.y), w: Math.round(r.width), h: Math.round(r.height),
          path: path.join(' < '),
          role: el.getAttribute('role'),
          href: el.getAttribute('href'),
        });
      }
    });
    return out;
  });
  console.log(JSON.stringify(matches, null, 2));
  await ctx.close();
})();
