import { chromium } from 'playwright'

const [, , url, topPath, midPath, bottomPath, waitMsArg = '8000'] = process.argv

if (!url || !topPath || !midPath || !bottomPath) {
  console.error('Usage: node scripts/capture-scroll-sections.mjs <url> <topPath> <midPath> <bottomPath> [waitMs]')
  process.exit(1)
}

const waitMs = Number.parseInt(waitMsArg, 10)

const browser = await chromium.launch({ headless: true })
const page = await browser.newPage({ viewport: { width: 1440, height: 1200 } })

try {
  const resp = await page.goto(url, { waitUntil: 'domcontentloaded', timeout: 45000 })
  console.log(`status:${resp?.status() ?? 'unknown'}`)
  await page.waitForTimeout(Number.isFinite(waitMs) ? waitMs : 8000)

  await page.screenshot({ path: topPath })

  await page.evaluate(() => window.scrollTo({ top: document.body.scrollHeight * 0.45, behavior: 'instant' }))
  await page.waitForTimeout(800)
  await page.screenshot({ path: midPath })

  await page.evaluate(() => window.scrollTo({ top: document.body.scrollHeight, behavior: 'instant' }))
  await page.waitForTimeout(1000)
  await page.screenshot({ path: bottomPath })
} finally {
  await browser.close()
}
