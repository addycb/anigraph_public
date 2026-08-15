// Capture portfolio GIFs of anigraph.xyz interactions.
//
// Single persistent Brave context records one continuous webm; we mark
// time offsets per scenario and ffmpeg-trim each into its own GIF.
//
// Usage:
//   node scripts/resume-gifs.js                      # all scenarios
//   node scripts/resume-gifs.js --only search,graph  # subset
//   node scripts/resume-gifs.js --headed             # show browser

const { chromium } = require('playwright');
const path = require('path');
const fs = require('fs');
const { execSync } = require('child_process');
const os = require('os');

const PORTFOLIO_DIR = '/home/amx/Repos_TRUEAPPS/rgbattack';
const PROFILE_DIR = path.join(__dirname, '.playwright-auth');
const TMP_BASE = fs.mkdtempSync(path.join(os.tmpdir(), 'anigraph-gifs-'));
const VIEWPORT = { width: 1440, height: 900 };

const args = process.argv.slice(2);
const headless = !args.includes('--headed');
const onlyIdx = args.indexOf('--only');
const onlyList = onlyIdx >= 0 ? args[onlyIdx + 1].split(',') : null;

const SCENARIOS = [
  {
    name: 'search',
    description: 'Multi-facet filtering on /home',
    fps: 14,
    width: 900,
    run: async (page) => {
      await page.goto('https://anigraph.xyz/home', { waitUntil: 'networkidle', timeout: 45000 });
      await page.waitForTimeout(1400);
      await page.goto('https://anigraph.xyz/home?genres=Action', { waitUntil: 'networkidle', timeout: 30000 });
      await page.waitForTimeout(1200);
      await page.goto('https://anigraph.xyz/home?genres=Action,Mystery', { waitUntil: 'networkidle', timeout: 30000 });
      await page.waitForTimeout(1200);
      await page.goto('https://anigraph.xyz/home?genres=Action,Mystery&tags=Detective', { waitUntil: 'networkidle', timeout: 30000 });
      await page.waitForTimeout(1200);
      await page.goto('https://anigraph.xyz/home?genres=Action,Mystery&tags=Detective&sort=top', { waitUntil: 'networkidle', timeout: 30000 });
      await page.waitForTimeout(1400);
    },
  },
  {
    name: 'graph',
    description: 'Staff connection graph + drag interaction',
    fps: 20,
    width: 960,
    run: async (page) => {
      await page.goto('https://anigraph.xyz/anime/30', { waitUntil: 'networkidle', timeout: 45000 });
      await page.waitForTimeout(1500);
      await page.evaluate(() => {
        const trigger = document.querySelector('.hero-similar-trigger');
        if (trigger) trigger.click();
      });
      await page.waitForTimeout(500);
      await page.evaluate(() => {
        const opts = Array.from(document.querySelectorAll('.hero-similar-menu button.hero-similar-option, button.hero-similar-option'));
        const target = opts.find(e => e.textContent?.trim() === 'Staff');
        if (target) target.click();
      });
      await page.keyboard.press('Escape');
      await page.waitForTimeout(4500);
      await page.evaluate(() => {
        const el = document.querySelector('.similar-by-window__body, .graph-container, svg');
        if (el) el.scrollIntoView({ block: 'center', behavior: 'auto' });
      });
      await page.waitForTimeout(800);
      const nodeBox = await page.evaluate(() => {
        const nodes = Array.from(document.querySelectorAll('svg circle, svg .node, svg g.node'));
        const vh = window.innerHeight, vw = window.innerWidth;
        const candidate = nodes.find(n => {
          const r = n.getBoundingClientRect();
          return r.x > vw * 0.2 && r.x < vw * 0.8 && r.y > vh * 0.25 && r.y < vh * 0.75 && r.width > 4;
        }) || nodes[0];
        if (!candidate) return null;
        const r = candidate.getBoundingClientRect();
        return { x: r.x + r.width / 2, y: r.y + r.height / 2 };
      });
      if (nodeBox) {
        await page.mouse.move(nodeBox.x, nodeBox.y);
        await page.waitForTimeout(400);
        await page.mouse.down();
        const steps = 30;
        for (let i = 1; i <= steps; i++) {
          const t = i / steps;
          const dx = 180 * Math.sin(t * Math.PI);
          const dy = -120 * t;
          await page.mouse.move(nodeBox.x + dx, nodeBox.y + dy, { steps: 1 });
          await page.waitForTimeout(20);
        }
        await page.waitForTimeout(400);
        await page.mouse.up();
        await page.waitForTimeout(2000);
      } else {
        await page.waitForTimeout(3000);
      }
    },
  },
  {
    name: 'recs',
    description: 'Recommendations page scroll',
    fps: 14,
    width: 900,
    run: async (page) => {
      try {
        await page.goto('https://anigraph.xyz/recommendations', { waitUntil: 'domcontentloaded', timeout: 45000 });
      } catch (e) {
        console.warn(`    goto warn: ${e.message}`);
      }
      await page.waitForTimeout(3500);
      const totalScroll = 2200;
      const stepSize = 60;
      const steps = totalScroll / stepSize;
      for (let i = 0; i < steps; i++) {
        await page.evaluate(s => window.scrollBy(0, s), stepSize);
        await page.waitForTimeout(50);
      }
      await page.waitForTimeout(800);
    },
  },
  {
    name: 'detail',
    description: 'Anime detail page scroll-through',
    fps: 14,
    width: 900,
    run: async (page) => {
      await page.goto('https://anigraph.xyz/anime/1', { waitUntil: 'domcontentloaded', timeout: 45000 });
      // Wait for the hero to actually render
      try { await page.waitForSelector('.anime-hero, .hero-similar-trigger, h1', { timeout: 15000 }); } catch {}
      await page.waitForTimeout(2200);
      const totalScroll = 2000;
      const stepSize = 50;
      const steps = totalScroll / stepSize;
      for (let i = 0; i < steps; i++) {
        await page.evaluate(s => window.scrollBy(0, s), stepSize);
        await page.waitForTimeout(55);
      }
      await page.waitForTimeout(800);
      // Scroll back to top quickly
      await page.evaluate(() => window.scrollTo({ top: 0, behavior: 'auto' }));
      await page.waitForTimeout(600);
    },
  },
  {
    name: 'searchbar',
    description: 'Live search typing with autocomplete',
    fps: 16,
    width: 900,
    run: async (page) => {
      await page.goto('https://anigraph.xyz/home', { waitUntil: 'domcontentloaded', timeout: 45000 });
      try { await page.waitForSelector('input', { timeout: 15000 }); } catch {}
      await page.waitForTimeout(1800);
      // Find the search bar input — placeholder is "Start typing to search..."
      const candidates = [
        'input[placeholder*="search" i]',
        'input[placeholder*="typing" i]',
        '.floating-search-input input',
        '.search-bar input',
        'header input[type="text"]',
      ];
      let input = null;
      for (const sel of candidates) {
        const el = await page.$(sel);
        if (el) { input = el; break; }
      }
      if (!input) {
        console.warn('    search input not found — skipping typing');
        await page.waitForTimeout(1500);
        return;
      }
      await input.scrollIntoViewIfNeeded();
      await input.click();
      await page.waitForTimeout(500);
      const query = 'evangelion';
      for (const ch of query) {
        await page.keyboard.type(ch);
        await page.waitForTimeout(130);
      }
      await page.waitForTimeout(1800);
      for (let i = 0; i < query.length; i++) {
        await page.keyboard.press('Backspace');
        await page.waitForTimeout(45);
      }
      await page.waitForTimeout(300);
      const q2 = 'spirited';
      for (const ch of q2) {
        await page.keyboard.type(ch);
        await page.waitForTimeout(130);
      }
      await page.waitForTimeout(1800);
    },
  },
  {
    name: 'filters',
    description: 'Open More Filters and shift sort',
    fps: 14,
    width: 900,
    run: async (page) => {
      await page.goto('https://anigraph.xyz/home?sort=top', { waitUntil: 'networkidle', timeout: 45000 });
      await page.waitForTimeout(1800);
      const moreBtn = page.locator('button:has-text("More Filters")').first();
      try { await moreBtn.click({ timeout: 3000 }); } catch {}
      await page.waitForTimeout(1500);
      await page.goto('https://anigraph.xyz/home?sort=year', { waitUntil: 'networkidle', timeout: 30000 });
      await page.waitForTimeout(1500);
      await page.goto('https://anigraph.xyz/home?sort=score', { waitUntil: 'networkidle', timeout: 30000 });
      await page.waitForTimeout(1600);
    },
  },
];

const targets = onlyList ? SCENARIOS.filter(s => onlyList.includes(s.name)) : SCENARIOS;

function ffEncode(srcWebm, startSec, durSec, outGif, fps, width, maxColors = 128) {
  const palette = path.join(path.dirname(outGif), `palette_${path.basename(outGif, '.gif')}.png`);
  const trim = `-ss ${startSec.toFixed(2)} -t ${durSec.toFixed(2)}`;
  execSync(
    `ffmpeg -y ${trim} -i "${srcWebm}" -vf "fps=${fps},scale=${width}:-2:flags=lanczos,palettegen=max_colors=${maxColors}:stats_mode=diff" "${palette}"`,
    { stdio: 'pipe' }
  );
  execSync(
    `ffmpeg -y ${trim} -i "${srcWebm}" -i "${palette}" -lavfi "fps=${fps},scale=${width}:-2:flags=lanczos [x]; [x][1:v] paletteuse=dither=bayer:bayer_scale=5:diff_mode=rectangle" "${outGif}"`,
    { stdio: 'pipe' }
  );
}

(async () => {
  fs.mkdirSync(PROFILE_DIR, { recursive: true });

  const recordDir = path.join(TMP_BASE, 'session');
  fs.mkdirSync(recordDir, { recursive: true });

  const context = await chromium.launchPersistentContext(PROFILE_DIR, {
    headless,
    executablePath: '/usr/bin/brave-browser',
    viewport: VIEWPORT,
    args: ['--disable-blink-features=AutomationControlled'],
    recordVideo: { dir: recordDir, size: VIEWPORT },
  });
  await context.addInitScript(() => {
    const style = document.createElement('style');
    style.textContent = `html { scroll-behavior: auto !important; }`;
    document.documentElement.appendChild(style);
  });

  const page = context.pages()[0] || await context.newPage();
  await page.setViewportSize(VIEWPORT);

  // Warm-up: navigate to a neutral page so the recording starts on something sensible
  try { await page.goto('https://anigraph.xyz/home', { waitUntil: 'domcontentloaded', timeout: 30000 }); } catch {}
  await page.waitForTimeout(1500);

  const t0 = Date.now();
  const segments = [];
  for (const scenario of targets) {
    const startMs = Date.now() - t0;
    console.log(`[${scenario.name}] ${scenario.description}  (start +${(startMs / 1000).toFixed(1)}s)`);
    try {
      await scenario.run(page);
    } catch (e) {
      console.warn(`  scenario error: ${e.message}`);
    }
    const endMs = Date.now() - t0;
    segments.push({ scenario, startMs, endMs });
    // Brief separator between scenarios so trims don't bleed
    await page.waitForTimeout(400);
  }

  await page.close();
  await context.close();

  const files = fs.readdirSync(recordDir).filter(f => f.endsWith('.webm'));
  if (files.length === 0) { console.error('No video produced'); process.exit(1); }
  const webm = path.join(recordDir, files[0]);
  console.log(`\nRecorded video: ${webm}`);

  const produced = [];
  for (const seg of segments) {
    const { scenario, startMs, endMs } = seg;
    const startSec = startMs / 1000;
    const durSec = Math.max(1, (endMs - startMs) / 1000);
    const outGif = path.join(PORTFOLIO_DIR, `anigraph_${scenario.name}.gif`);
    try {
      ffEncode(webm, startSec, durSec, outGif, scenario.fps, scenario.width, 128);
      let stat = fs.statSync(outGif);
      if (stat.size > 5 * 1024 * 1024) {
        console.log(`  ${scenario.name}: ${(stat.size / 1024 / 1024).toFixed(1)}MB > 5MB — re-encode`);
        ffEncode(webm, startSec, durSec, outGif, 12, 720, 96);
        stat = fs.statSync(outGif);
      }
      if (stat.size > 5 * 1024 * 1024) {
        console.log(`  ${scenario.name}: still ${(stat.size / 1024 / 1024).toFixed(1)}MB — last-resort`);
        ffEncode(webm, startSec, durSec, outGif, 10, 640, 64);
        stat = fs.statSync(outGif);
      }
      console.log(`  -> ${outGif}  (${(stat.size / 1024 / 1024).toFixed(2)}MB, ${durSec.toFixed(1)}s)`);
      produced.push({ name: scenario.name, size: stat.size, dur: durSec });
    } catch (e) {
      console.error(`  ENCODE FAILED ${scenario.name}: ${e.message}`);
    }
  }

  console.log('\nDone:');
  for (const p of produced) {
    console.log(`  ${p.name}: ${(p.size / 1024 / 1024).toFixed(2)}MB  (${p.dur.toFixed(1)}s)`);
  }
})();
