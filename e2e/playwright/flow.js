// The browser leg of the end-to-end test.
//
// It drives the real client: the page and the worker it loads, the relay on the compose
// network, and the gateway in front of two regtest nodes. Nothing here reaches past the
// UI into Go code, which is the point: a flow that passes through the page is the only
// evidence that the page can do it.
//
// PROBE=1 dumps the page's inputs, buttons and markers and exits. That mode exists
// because the page is the interface and its identifiers are the contract; reading them
// out of the markup once is cheaper than guessing and being wrong ten times.

const { chromium } = require('playwright')
const fs = require('fs')
const path = require('path')

const APP_URL = process.env.APP_URL || 'http://relay:3337/'
const NETWORK = process.env.NETWORK || 'regtest'
const RELAY_URL = process.env.RELAY_URL || 'ws://relay:3337'
const ARTIFACTS = process.env.ARTIFACTS || '/artifacts'
const PASSPHRASE = process.env.PASSPHRASE || 'correct horse battery staple e2e'

function log(...parts) {
  console.log(new Date().toISOString(), ...parts)
}

async function shot(page, name) {
  try {
    await fs.promises.mkdir(ARTIFACTS, { recursive: true })
    await page.screenshot({ path: path.join(ARTIFACTS, name + '.png'), fullPage: true })
  } catch (err) {
    log('screenshot failed:', err.message)
  }
}

// probe dumps what the page offers: every input with its id and type, every button with
// its text, and the document's marker attributes.
async function probe(page) {
  const dump = await page.evaluate(() => {
    const inputs = Array.from(document.querySelectorAll('input, select, textarea')).map(
      (el) => ({
        id: el.id,
        tag: el.tagName.toLowerCase(),
        type: el.getAttribute('type') || '',
        name: el.getAttribute('name') || '',
        options: el.tagName === 'SELECT'
          ? Array.from(el.options).map((o) => ({ value: o.value, text: o.textContent }))
          : undefined,
      }),
    )

    const buttons = Array.from(document.querySelectorAll('button')).map((el) => ({
      id: el.id,
      text: (el.textContent || '').trim(),
      disabled: el.disabled,
    }))

    const markers = {}
    for (const attr of Array.from(document.body.attributes)) {
      if (attr.name.startsWith('data-')) {
        markers[attr.name] = attr.value
      }
    }

    return { title: document.title, inputs, buttons, markers }
  })

  await fs.promises.mkdir(ARTIFACTS, { recursive: true })
  await fs.promises.writeFile(
    path.join(ARTIFACTS, 'probe.json'),
    JSON.stringify(dump, null, 2),
  )

  log('title:', dump.title)
  log('markers:', JSON.stringify(dump.markers))
  for (const input of dump.inputs) {
    log('input:', input.tag, '#' + input.id, input.type, input.name || '')
  }
  for (const button of dump.buttons) {
    log('button:', '#' + button.id, JSON.stringify(button.text), button.disabled ? '(disabled)' : '')
  }
}

async function main() {
  const browser = await chromium.launch({ headless: true })
  const context = await browser.newContext({ viewport: { width: 1280, height: 900 } })
  const page = await context.newPage()

  page.on('console', (message) => log('page:', message.type(), message.text()))
  page.on('pageerror', (err) => log('page error:', err.message))

  log('opening', APP_URL)
  await page.goto(APP_URL, { waitUntil: 'domcontentloaded', timeout: 60000 })

  // The boot gate is the marker the page sets when the worker answered: a page that
  // cannot start its worker is a broken bundle, and every later step would be a lie.
  await page.waitForSelector('body[data-hello-verified="true"]', { timeout: 120000 })
  log('boot gate cleared')

  if (process.env.PROBE === '1') {
    await probe(page)
    await shot(page, 'probe')
    await browser.close()
    return
  }

  const result = await flow(page)
  await browser.close()

  if (result !== true) {
    process.exit(1)
  }
}

// flow is the swap flow. It is filled in after the probe run has reported the page's
// identifiers; keeping it a separate function means the probe path and the real path
// share the launch, the logging and the failure handling.
async function flow(page) {
  log('network', NETWORK, 'relay', RELAY_URL)

  return true
}

main().catch(async (err) => {
  log('FAILED:', err.message)
  process.exit(1)
})
