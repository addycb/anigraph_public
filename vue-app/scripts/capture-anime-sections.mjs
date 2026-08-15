import fs from 'node:fs/promises'
import { chromium } from 'playwright'

const [, , url, outDir, waitMsArg = '8000'] = process.argv

if (!url || !outDir) {
  console.error('Usage: node scripts/capture-anime-sections.mjs <url> <outDir> [waitMs]')
  process.exit(1)
}

const waitMs = Number.parseInt(waitMsArg, 10)

const browser = await chromium.launch({ headless: true })

const sectionSpecs = [
  { id: 'hero', name: 'hero' },
  { id: 'next-picks', name: 'next-picks' },
  { id: 'related-works', name: 'related-works' },
  { id: 'advanced-details', name: 'advanced-details' },
]

const viewports = [
  { name: 'desktop', width: 1440, height: 1200 },
  { name: 'tablet', width: 1024, height: 1200 },
  { name: 'mobile', width: 430, height: 1200 },
]

try {
  await fs.mkdir(outDir, { recursive: true })

  for (const viewport of viewports) {
    const page = await browser.newPage({ viewport })
    const prefix = `${outDir}/${viewport.name}`

    const resp = await page.goto(url, { waitUntil: 'domcontentloaded', timeout: 45000 })
    console.log(`${viewport.name}:status:${resp?.status() ?? 'unknown'}`)
    await page.waitForTimeout(Number.isFinite(waitMs) ? waitMs : 8000)

    await page.screenshot({ path: `${prefix}-full-page.png`, fullPage: true })

    for (const spec of sectionSpecs) {
      const locator = page.locator(`#${spec.id}`).first()
      const count = await locator.count()
      if (count === 0) {
        console.log(`${viewport.name}:missing:${spec.id}`)
        continue
      }

      await locator.scrollIntoViewIfNeeded()
      await page.waitForTimeout(500)
      await page.screenshot({ path: `${prefix}-${spec.name}-viewport.png` })
      await locator.screenshot({ path: `${prefix}-${spec.name}-element.png` })
    }

    await page.evaluate(() => window.scrollTo({ top: document.body.scrollHeight, behavior: 'instant' }))
    await page.waitForTimeout(1000)
    await page.screenshot({ path: `${prefix}-bottom-viewport.png` })
    await page.close()
  }
} finally {
  await browser.close()
}
