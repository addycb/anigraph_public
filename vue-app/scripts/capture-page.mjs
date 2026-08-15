import { chromium } from 'playwright'

const [, , url, path, waitMsArg = '7000', widthArg = '1440', heightArg = '1400', fullPageArg = 'false'] = process.argv

if (!url || !path) {
  console.error('Usage: node scripts/capture-page.mjs <url> <path> [waitMs] [width] [height]')
  process.exit(1)
}

const waitMs = Number.parseInt(waitMsArg, 10)
const width = Number.parseInt(widthArg, 10)
const height = Number.parseInt(heightArg, 10)
const fullPage = fullPageArg === 'true'

const browser = await chromium.launch({ headless: true })
const page = await browser.newPage({ viewport: { width, height } })

try {
  const resp = await page.goto(url, { waitUntil: 'domcontentloaded', timeout: 45000 })
  console.log(`status:${resp?.status() ?? 'unknown'}`)
  await page.waitForTimeout(Number.isFinite(waitMs) ? waitMs : 7000)
  const body = await page.locator('body').innerText()
  console.log(`body:${JSON.stringify(body.slice(0, 2600))}`)
  await page.screenshot({ path, fullPage })
} finally {
  await browser.close()
}
