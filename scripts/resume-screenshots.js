// Capture portfolio/resume screenshots of anigraph.xyz.
//
// First run: launches a visible Chrome window. Log in with Google manually,
// then press ENTER in the terminal. The script captures the configured views
// and writes PNGs into the rgbattack portfolio repo. Cookies persist in the
// .playwright-auth/ profile dir so subsequent runs can run headless.
//
// Usage:
//   node scripts/resume-screenshots.js              # headed first time
//   node scripts/resume-screenshots.js --headless   # silent re-runs
//   node scripts/resume-screenshots.js --list home,graph   # subset
//
// Requires Playwright + the system Chrome browser.
//   npm i -D playwright    (already installed)

const { chromium } = require('playwright');
const path = require('path');
const fs = require('fs');
const readline = require('readline');

const PORTFOLIO_DIR = '/home/amx/Repos_TRUEAPPS/rgbattack';
const PROFILE_DIR = path.join(__dirname, '.playwright-auth');
const VIEWPORT = { width: 1440, height: 900 };

// Edit these to change what gets captured
const SHOTS = [
  {
    name: 'home',
    url: 'https://anigraph.xyz/home',
    waitFor: 'networkidle',
    settle: 1500,
  },
  {
    name: 'anime',
    url: 'https://anigraph.xyz/anime/30', // Evangelion
    waitFor: 'networkidle',
    settle: 2000,
  },
  {
    name: 'graph',
    url: 'https://anigraph.xyz/anime/30',
    waitFor: 'networkidle',
    settle: 1500,
    // The graph is a view-mode on the anime page (selectedSimilarByView === 'graph'),
    // exposed as a "Staff" option in the Similar-by picker. Click it, then let D3 settle.
    afterLoad: async (page) => {
      // The Similar-by picker is collapsed behind a trigger button; open it first.
      const opened = await page.evaluate(() => {
        const trigger = document.querySelector('.hero-similar-trigger');
        if (trigger) { trigger.click(); return true; }
        return false;
      });
      if (!opened) console.warn('  (could not find Similar-by trigger)');
      await page.waitForTimeout(400);
      const clicked = await page.evaluate(() => {
        const opts = Array.from(document.querySelectorAll('.hero-similar-menu button.hero-similar-option, button.hero-similar-option'));
        const target = opts.find(e => e.textContent?.trim() === 'Staff');
        if (target) { target.click(); return true; }
        return false;
      });
      if (!clicked) console.warn('  (could not find "Staff" option)');
      await page.waitForTimeout(400);
      await page.keyboard.press('Escape'); // dismiss any lingering menu without navigating
      await page.waitForTimeout(4500); // let D3 force-directed simulation settle
      // Scroll the graph section into view so the screenshot captures it
      await page.evaluate(() => {
        const el = document.querySelector('.similar-by-window__body, .graph-container, svg');
        if (el) el.scrollIntoView({ block: 'center', behavior: 'auto' });
      });
      await page.waitForTimeout(800);
    },
  },
  {
    name: 'recs',
    url: 'https://anigraph.xyz/recommendations',
    waitFor: 'networkidle',
    settle: 2000,
  },
];

const args = process.argv.slice(2);
const headless = args.includes('--headless');
const listIdx = args.indexOf('--list');
const subset = listIdx >= 0 ? args[listIdx + 1].split(',') : null;
const shots = subset ? SHOTS.filter(s => subset.includes(s.name)) : SHOTS;

(async () => {
  fs.mkdirSync(PROFILE_DIR, { recursive: true });

  // Persistent context = cookies survive across runs. Use Brave (real
  // browser) — Google OAuth blocks bundled Chromium for "security".
  const context = await chromium.launchPersistentContext(PROFILE_DIR, {
    headless,
    executablePath: '/usr/bin/brave-browser',
    viewport: VIEWPORT,
    args: ['--disable-blink-features=AutomationControlled'],
  });

  const page = context.pages()[0] || await context.newPage();

  // Disable animations / smooth scroll for cleaner captures
  await context.addInitScript(() => {
    const style = document.createElement('style');
    style.textContent = `
      *, *::before, *::after {
        animation-duration: 0s !important;
        animation-delay: 0s !important;
        transition-duration: 0s !important;
        transition-delay: 0s !important;
      }
      html { scroll-behavior: auto !important; }
    `;
    document.documentElement.appendChild(style);
  });

  if (!headless) {
    console.log('\n=== Login step ===');
    console.log('A Brave window is open at anigraph.xyz/login.');
    console.log('Log in with Google. Capture begins automatically once you land off /login.\n');
    await page.goto('https://anigraph.xyz/login', { waitUntil: 'domcontentloaded' });
    try {
      await page.waitForURL(url => {
        const u = new URL(url);
        return u.hostname.endsWith('anigraph.xyz') && !u.pathname.startsWith('/login');
      }, { timeout: 300000 });
      console.log('Login detected — proceeding with screenshots.\n');
      await page.waitForTimeout(1500);
    } catch (e) {
      console.error('Login timeout (5 min). Aborting.');
      await context.close();
      process.exit(1);
    }
  }

  for (const shot of shots) {
    const out = path.join(PORTFOLIO_DIR, `anigraph_${shot.name}.png`);
    console.log(`[${shot.name}] ${shot.url} -> ${out}`);
    try {
      await page.goto(shot.url, { waitUntil: shot.waitFor || 'networkidle', timeout: 45000 });
    } catch (e) {
      console.warn(`  goto warn: ${e.message}`);
    }
    if (shot.afterLoad) await shot.afterLoad(page);
    if (shot.settle) await page.waitForTimeout(shot.settle);
    await page.screenshot({ path: out, fullPage: false });
    console.log(`  ok`);
  }

  await context.close();
  console.log('\nDone. Screenshots in', PORTFOLIO_DIR);
})();

function waitForEnter() {
  const rl = readline.createInterface({ input: process.stdin, output: process.stdout });
  return new Promise(resolve => rl.question('Press ENTER to continue... ', () => { rl.close(); resolve(); }));
}
