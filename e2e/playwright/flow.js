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
  // No sandbox because the container has no user namespace to sandbox in.
  const browser = await chromium.launch({
    headless: true,
    ...(process.env.CHROMIUM ? { executablePath: process.env.CHROMIUM } : {}),
    args: ['--no-sandbox', '--disable-dev-shm-usage'],
  })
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

// step runs one UI action and reports it, so a failure names the step instead of
// leaving a screenshot of a page that looks fine.
async function step(name, fn) {
  log('step:', name)

  try {
    return await fn()
  } catch (err) {
    log('FAILED at step:', name, '-', err.message)
    throw err
  }
}

// button clicks one button by its visible text, which is the interface's own name for
// the action: an id would be a second name to keep in step with the first.
async function button(page, name) {
  // A click waits for the veil the page raises around every worker command, and that can
  // outlast the default thirty seconds on a first sync.
  await page
    .getByRole('button', { name, exact: true })
    .first()
    .click({ timeout: 120000 })
}

// waitIdle waits for the page's veil to clear. Every worker command raises it, and a
// click aimed at a control under the veil is a click that times out, which reads like a
// missing button rather than like a busy page.
async function waitIdle(page, timeout = 180000) {
  await page.waitForFunction(
    () => document.body.getAttribute('data-busy') !== 'true',
    undefined,
    { timeout },
  )
}

// showView opens one view. A view is a nav button whose name is also the body's
// data-view value, so the assertion after the click is the state, not the button.
async function showView(page, name) {
  const view = name.toLowerCase()

  const current = await page.evaluate(() => document.body.getAttribute('data-view'))

  if (current === view) {
    return
  }

  await button(page, name)
  await marker(page, 'data-view', view)
}

// marker waits for one data attribute on the body. The page sets those attributes when
// the thing actually happened, so they are the assertions.
async function marker(page, attribute, value, timeout = 60000) {
  await page.waitForFunction(
    ([attr, want]) => {
      const have = document.body.getAttribute(attr)
      return want === null ? have !== null : have === want
    },
    [attribute, value],
    { timeout },
  )
}

// The two chains' own RPC, reached from the test rather than from the app.
//
// Funding a wallet is something a person does from another wallet, so the test does it
// from each node's own wallet: the address the page showed is the address paid, and no
// call reaches into the client. The URLs are the compose service names, the credentials
// are the compose file's, and the wallet is the one mine.sh creates.
const RPC_URL = {
  btc: process.env.BTC_RPC || 'http://btc:18443',
  blake: process.env.XBT_RPC || 'http://xbt:18443',
}

async function rpc(chain, method, params = []) {
  const base = RPC_URL[chain]

  if (!base) {
    throw new Error('no RPC endpoint for ' + chain)
  }

  const auth = Buffer.from(
    (process.env.RPC_USER || 'e2e') + ':' + (process.env.RPC_PASSWORD || 'e2e'),
  ).toString('base64')

  const response = await fetch(base + '/wallet/' + (process.env.RPC_WALLET || 'e2e'), {
    method: 'POST',
    headers: {
      'content-type': 'application/json',
      authorization: 'Basic ' + auth,
    },
    body: JSON.stringify({ jsonrpc: '1.0', id: chain, method, params }),
  })

  const body = await response.json()

  if (body.error) {
    throw new Error(chain + ' ' + method + ': ' + (body.error.message || JSON.stringify(body.error)))
  }

  return body.result
}

// flow is the swap flow.
async function flow(page) {
  log('network', NETWORK, 'relay', RELAY_URL)

  await step('create the vault', async () => {
    await page.fill('#passphrase', PASSPHRASE)
    await button(page, 'Create vault')
    await marker(page, 'data-vault-open', 'true')
  })

  await step('generate the participant identity', async () => {
    await button(page, 'Generate identity')
    await marker(page, 'data-identity-set', 'true')
  })

  await step('point the market at the test relay', async () => {
    await showView(page, 'Market')
    await page.fill('#relays', RELAY_URL)
    await button(page, 'Set relays')
  })

  await step('discover the gateway and connect the heads', async () => {
    await showView(page, 'Setup')

    // A head is a wallet: it needs a seed before it can be asked to follow a chain, and
    // "New seed" fills both phrase fields. Regtest's bech32 prefix is bcrt, not bc.
    await button(page, 'New seed')
    await page.fill('#head-network', NETWORK)
    await page.fill('#head-hrp', 'bcrt')
    await page.fill('#head-relay', RELAY_URL)

    await waitIdle(page)
    await button(page, 'Include all gateways')

    // Discovery is a relay round trip, so the wait is on the result, not on a timer: the
    // selects are filled when an announcement was found, and a fixed sleep races it.
    try {
      await page.waitForFunction(
        () => document.querySelectorAll('#head-btc-gateway option').length > 0,
        undefined,
        { timeout: 60000 },
      )
    } catch (err) {
      const alert = await page.evaluate(() => {
        const el = document.querySelector('#alert')
        return el && !el.hidden ? (el.textContent || '').trim() : ''
      })
      throw new Error('discovery produced no gateway' + (alert ? ': ' + alert : ''))
    }

    const reported = await page.evaluate(() => {
      const alert = document.querySelector('#alert')
      return {
        alert: alert && !alert.hidden ? (alert.textContent || '').trim() : '',
        rowHidden: document.querySelector('#head-gateways')?.hidden ?? null,
      }
    })

    if (reported.alert) {
      log('page alert:', reported.alert)
    }

    // The selects are filled by discovery, which is the relay carrying the gateway's
    // expiring announcement: an empty select here means the announcement was not found.
    const listed = await page.evaluate(() =>
      Array.from(document.querySelectorAll('#head-btc-gateway option')).map((o) => o.value),
    )

    if (listed.length === 0) {
      throw new Error('no gateway was discovered on the relay')
    }

    log('gateways:', JSON.stringify(listed))

    // The page configures the head itself once a gateway has been chosen, so there is
    // no "Connect head" click here: it would race the command the page already sent,
    // and the veil it raises is what a click would hit.
  })

  await step('wait for the wallet read', async () => {
    // The page switches to the swap view and reads the wallets as soon as the head is
    // configured, and that read is the one command that cannot succeed without a built
    // head and a live gateway for each chain. Its marker is the assertion: a head that
    // was stored but never verified leaves the marker false and this step times out,
    // which is the failure the earlier text-only check could not see.
    await marker(page, 'data-wallets-loaded', 'true', 600000)

    const head = await page.evaluate(() =>
      (document.querySelector('#head-out')?.textContent || '').trim(),
    )

    log('head:', head)

    await showView(page, 'Swap')
    await shot(page, 'wallets')
  })

  const cards = await step('read both deposit addresses', async () => {
    // The cards are the only place a browser wallet can learn where to receive coins,
    // so this reads them through the document exactly as a person would, and refuses a
    // card that is blank. The bech32 prefix is the one the head was configured with.
    const read = await page.evaluate(() => {
      const text = (id) => (document.querySelector('#' + id)?.textContent || '').trim()

      return {
        btcAddress: text('wallet-address-btc'),
        blakeAddress: text('wallet-address-blake'),
        btcBalance: text('wallet-balance-btc'),
        blakeBalance: text('wallet-balance-blake'),
      }
    })

    log('cards:', JSON.stringify(read))

    for (const [chain, address] of [
      ['btc', read.btcAddress],
      ['blake', read.blakeAddress],
    ]) {
      if (!address.startsWith('bcrt1')) {
        throw new Error(
          'the ' + chain + ' card shows no regtest address: ' + JSON.stringify(address),
        )
      }
    }

    return read
  })

  await step('fund both chain wallets at those addresses', async () => {
    // A person funding a swap sends coins to the address the card shows. The test does
    // the same thing from each chain's own node wallet, so the address is used and not
    // merely displayed; nothing here reaches past the page into the app.
    const amount = process.env.FUND_AMOUNT || '0.5'

    for (const [chain, address] of [
      ['btc', cards.btcAddress],
      ['blake', cards.blakeAddress],
    ]) {
      const txid = await rpc(chain, 'sendtoaddress', [address, amount])

      log('funded', chain, address, txid)

      // One block confirms the payment, and a fresh address keeps the node's own wallet
      // from reusing one: the block is the chain's, not the app's.
      const reward = await rpc(chain, 'getnewaddress', [])

      await rpc(chain, 'generatetoaddress', [1, reward])
    }
  })

  await step('see the funded balances in the cards', async () => {
    await showView(page, 'Setup')

    // The head sees the coins only when a sync has passed the block that carries them, and
    // a sync pressed a moment too early scans the old tip and reports zero. So the read is
    // repeated on a deadline rather than assumed to be right the first time.
    const read = () =>
      page.evaluate(() => {
        const text = (id) => (document.querySelector('#' + id)?.textContent || '').trim()

        return {
          btc: text('wallet-balance-btc'),
          blake: text('wallet-balance-blake'),
        }
      })

    const deadline = Date.now() + 300000
    let balances = { btc: '', blake: '' }

    while (Date.now() < deadline) {
      await button(page, 'Refresh wallets')
      await waitIdle(page)

      balances = await read()

      if (Number(balances.btc) > 0 && Number(balances.blake) > 0) {
        log('balances:', JSON.stringify(balances))

        await showView(page, 'Swap')
        await shot(page, 'funded')

        // The address is on screen and one click hands it to the clipboard. The page
        // reports its own outcome on the button, which is the only observable a broken
        // copy path would fail to produce.
        await page.click('#wallet-copy-btc')

        const label = (await page.textContent('#wallet-copy-btc')).trim()

        if (label !== 'copied') {
          throw new Error('the copy control said ' + JSON.stringify(label) + ' after a click')
        }

        log('copy control: copied the btc address')

        return
      }

      log('balances not yet:', JSON.stringify(balances))

      await new Promise((resolve) => setTimeout(resolve, 5000))
    }

    throw new Error('the cards never showed the funded balances: ' + JSON.stringify(balances))
  })

  await shot(page, 'after-connect')
  return true
}

main().catch(async (err) => {
  log('FAILED:', err.message)
  process.exit(1)
})
