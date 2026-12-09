// The browser leg of the end-to-end test.
//
// It drives the real client: two participants in two browser contexts, the page and worker
// each, one relay, and one gateway in front of two regtest nodes. Nothing here reaches past
// the UI into Go code except the chain's own RPC, which is how a person funds a wallet: the
// address the page shows is the address paid.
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

// The terms one participant advertises and the other takes, and what the test pays into
// each head wallet. The balances are generous on purpose: two swaps would fit.
const BLAKE_AMOUNT = process.env.BLAKE_AMOUNT || '0.1'
const BTC_SATS = process.env.BTC_SATS || '25000'
const FUND_AMOUNT = process.env.FUND_AMOUNT || '0.5'
const SWAP_SECONDS = Number(process.env.SWAP_SECONDS || 1800)

// BALANCE_SECONDS bounds the wait for a funded balance. The default is five minutes; a run
// that sets it to one second is how the timeout branch is exercised rather than assumed.
const BALANCE_SECONDS = Number(process.env.BALANCE_SECONDS || 300)

// LONG_BUDGET is for a press that must happen: the command it asks for is the swap's next
// step, and waiting is the work.
const LONG_BUDGET = { idle: 300000, click: 300000 }

// SHORT_BUDGET is for a press that is only worth making if the page is ready for it: the
// coordination buttons are always offered, and one of them refusing is an answer.
const SHORT_BUDGET = { idle: 60000, click: 60000 }

// lastEconomic remembers what each participant last did, by the state and recommendation it
// was done in, so a chain that has not caught up does not cause a second broadcast.
const lastEconomic = new Map()

// ECONOMIC is the actions that move money, and the only ones that need a block afterwards.
// Mining after a coordination step would inflate the heights the swap's absolute timeouts
// are measured against, and a swap one block past its window is refused.
const ECONOMIC = new Set([
  'fund-blake', 'fund-btc', 'claim-btc', 'claim-blake', 'refund-btc', 'refund-blake',
])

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

// launch starts one browser instance.
//
// Each participant gets its own, not a context in one browser. Two pages of the same origin
// can share a renderer process, and a wasm worker is one thread: one participant's chain
// pass then holds the other participant's relay reads past their budget. Two machines is
// also what two participants are; a tab is not a peer.
async function launch() {
  return chromium.launch({
    headless: true,
    ...(process.env.CHROMIUM ? { executablePath: process.env.CHROMIUM } : {}),
    args: [
      '--no-sandbox',
      '--disable-dev-shm-usage',
      '--disable-background-timer-throttling',
      '--disable-backgrounding-occluded-windows',
      '--disable-renderer-backgrounding',
    ],
  })
}

async function main() {
  // No sandbox because the container has no user namespace to sandbox in.
  const browser = await launch()

  if (process.env.PROBE === '1') {
    const context = await browser.newContext({ viewport: { width: 1280, height: 900 } })
    const page = await context.newPage()

    page.on('console', (message) => log('page:', message.type(), message.text()))
    page.on('pageerror', (err) => log('page error:', err.message))

    await page.goto(APP_URL, { waitUntil: 'domcontentloaded', timeout: 60000 })
    await page.waitForSelector('body[data-hello-verified="true"]', { timeout: 120000 })
    await probe(page)
    await shot(page, 'probe')
    await browser.close()

    return
  }

  await browser.close()

  const result = await flow()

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
  await page.bringToFront()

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

  await page.bringToFront()

  const current = await page.evaluate(() => document.body.getAttribute('data-view'))

  if (current === view) {
    return
  }

  await button(page, name)

  // The view switch is local, but the page holds it behind the command in flight, and a
  // relay that answers slowly makes that a wait rather than a state.
  await marker(page, 'data-view', view, 180000)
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

// until polls an async check until it answers something truthy, and reports what it saw.
//
// Every wait in this file is on an observable result rather than on a sleep: a relay round
// trip, a chain sync and a confirmation all take a different amount of time, and a fixed
// delay is either a race or a waste.
async function until(what, check, timeout = 120000, interval = 2000) {
  const deadline = Date.now() + timeout
  let last = null

  while (Date.now() < deadline) {
    try {
      last = await check()

      if (last) {
        return last
      }
    } catch (err) {
      last = err.message
    }

    await new Promise((resolve) => setTimeout(resolve, interval))
  }

  throw new Error('timed out waiting for ' + what + ', last: ' + JSON.stringify(last))
}

// refusal is the page's own last refusal, empty when the last command was accepted.
//
// A confirmation that finished is not a command that worked, and a run that reports "did
// X" on a refusal sends the next reader looking in the wrong place. The page already says
// what was wrong in #alert, so the flow reads it.
async function refusal(page) {
  return page.evaluate(() => {
    const alert = document.querySelector('#alert')

    if (!alert || alert.hidden) {
      return ''
    }

    const command = (document.querySelector('#alert-command')?.textContent || '').trim()
    const text = (document.querySelector('#alert-text')?.textContent || '').trim()

    return (command + ': ' + text).trim()
  })
}

// transient reports a refusal that is a relay or browser hiccup rather than an answer.
//
// The commands themselves are idempotent: an accept that already happened is re-reported,
// an import that already happened reuses the swap. So the test presses again, which is what
// a person does when the page says the relay did not answer.
function transient(text) {
  return [
    'did not report an open',
    'context deadline exceeded',
    'could not read the event',
    'no configured relay',
    'websocket',
  ].some((marker) => text.includes(marker))
}


// dismissAlert closes the page's refusal panel.
//
// A failed command leaves its refusal on screen, and the panel sits over the controls under
// it. A retry loop exists for exactly the transient failures that raise a refusal, and a
// retry cannot press through an overlay, so every loop that presses a control clears it
// first. The refusal is read by refusal(), which is where a real failure is reported.
async function dismissAlert(page) {
  const open = await page.evaluate(() => {
    const alert = document.querySelector('#alert')
    return !!alert && !alert.hidden
  })

  if (!open) {
    return
  }

  await page.evaluate(() => {
    const button = document.querySelector('#alert button')
    if (button) button.click()
  })
}

// refusal reads the page's own last refusal, empty when the last command was accepted.
//
// A confirmation that closed is not a command that worked, and a run that reports "did X" on
// a refusal sends the next reader looking in the wrong place.
async function refusal(page) {
  return page.evaluate(() => {
    const alert = document.querySelector('#alert')

    if (!alert || alert.hidden) {
      return ''
    }

    const command = (document.querySelector('#alert-command')?.textContent || '').trim()
    const text = (document.querySelector('#alert-text')?.textContent || '').trim()

    return (command + ': ' + text).trim()
  })
}

// runAction presses a control that opens the one confirmation dialog, confirms it, and
// presses again while the refusal is a transport hiccup. It returns the dialog's title.
async function runAction(page, selector, attempts = 4, budgets = LONG_BUDGET) {
  let last = null

  for (let attempt = 1; attempt <= attempts; attempt++) {
    try {
      return await pressAndConfirm(page, selector, budgets)
    } catch (err) {
      last = err

      // A click can fail on its own: the page re-renders the action row after every
      // reconcile, so the element a locator resolved a moment ago can be detached before
      // the click lands. That is a retry, not a refusal.
      if (transient(err.message) || err.message.includes('detached')) {
        log('retrying', selector, 'after:', err.message.slice(0, 120))

        await new Promise((resolve) => setTimeout(resolve, 2000))

        continue
      }

      throw err
    }
  }

  throw last
}

// pressAndConfirm is one attempt: click the control, confirm, and check for a refusal.
async function pressAndConfirm(page, selector, budgets) {
  await page.bringToFront()

  // A click waits for the veil to clear, and the veil covers a command that is talking to a
  // relay: the page is not idle because it is doing the work the next click asks for. The
  // budget is the command's, not the click's.
  await waitIdle(page, budgets.idle)

  await page.locator(selector).first().click({ timeout: budgets.click })
  await page.waitForSelector('#confirm-dialog[data-confirm-open="true"]', { timeout: 60000 })

  const title = (await page.textContent('#confirm-title') || '').trim()

  await page.click('#confirm-ok')
  await waitIdle(page)

  const said = await refusal(page)

  if (said) {
    throw new Error(title + ' was refused: ' + said)
  }

  return title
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

// mineOneBlock puts one block on each chain, which is what confirms whatever the last
// action broadcast. Both chains are always mined: a swap step on one side can be waiting
// on the other, and an extra empty block costs nothing on regtest.
async function mineOneBlock() {
  for (const chain of ['btc', 'blake']) {
    const reward = await rpc(chain, 'getnewaddress', [])

    await rpc(chain, 'generatetoaddress', [1, reward])
  }
}

// openParticipant gives one browser context a vault, an identity, a head with both chains
// and two funded wallets, and returns the handle the rest of the flow uses.
async function openParticipant(label) {
  const browser = await launch()
  const context = await browser.newContext({ viewport: { width: 1280, height: 900 } })
  const page = await context.newPage()

  page.on('console', (message) => log(label, 'page:', message.type(), message.text()))
  page.on('pageerror', (err) => log(label, 'page error:', err.message))

  log(label, 'opening', APP_URL)
  await page.goto(APP_URL, { waitUntil: 'domcontentloaded', timeout: 60000 })

  // The boot gate is the marker the page sets when the worker answered: a page that
  // cannot start its worker is a broken bundle, and every later step would be a lie.
  await page.waitForSelector('body[data-hello-verified="true"]', { timeout: 120000 })
  log(label, 'boot gate cleared')

  await step(label + ': create the vault', async () => {
    await page.fill('#passphrase', PASSPHRASE)
    await button(page, 'Create vault')
    await marker(page, 'data-vault-open', 'true')
  })

  await step(label + ': generate the participant identity', async () => {
    await button(page, 'Generate identity')
    await marker(page, 'data-identity-set', 'true')
  })

  await step(label + ': point the market at the test relay', async () => {
    await showView(page, 'Market')
    await page.fill('#relays', RELAY_URL)
    await button(page, 'Set relays')
  })

  await step(label + ': connect the head', async () => {
    await showView(page, 'Setup')

    // A head is a wallet: it needs a seed before it can be asked to follow a chain, and
    // "New seed" fills both phrase fields. Regtest's bech32 prefix is bcrt, not bc.
    //
    // The network, prefix and relay go in *before* the seed, because the page configures
    // the head by itself as soon as the form has seeds and a relay: pressing New seed with
    // the network field still holding its mainnet default is a mainnet head, and the
    // configure that follows reads the fields it was given, not the ones typed after it.
    await page.fill('#head-network', NETWORK)
    await page.fill('#head-hrp', 'bcrt')
    await page.fill('#head-relay', RELAY_URL)
    await button(page, 'New seed')

    await waitIdle(page)

    //
    // The page configures the head itself once the seeds and the relay are there:
    // head.configure runs discovery, dials the gateway it finds and stores the plan.
    // Clicking "Include all gateways" or "Connect head" here races that command, and the
    // veil it raises is what a click would hit, so the only action is to wait for it.
    //
    // The wait is on the marker a successful configure sets. If it has not appeared, the
    // page did not send the command (a page that has not noticed the fields), and one
    // explicit press is the fallback: still bounded, still the page's own button.
    const configured = await until('the page to configure the head', async () =>
      page.evaluate(() => document.body.getAttribute('data-head-configured') !== null),
    20000, 500).catch(() => false)

    if (!configured) {
      log(label, 'the page did not configure the head itself; pressing Connect head')

      await button(page, 'Connect head')
      await waitIdle(page)
      await marker(page, 'data-head-configured', null, 60000)
    }

    log(label, 'head configured')
  })

  const cards = await step(label + ': wait for the wallet read, then read the addresses', async () => {
    // The page switches to the swap view and reads the wallets as soon as the head is
    // configured, and that read is the one command that cannot succeed without a built
    // head and a live gateway for each chain. Its marker is the assertion.
    await marker(page, 'data-wallets-loaded', 'true', 600000)

    log(label, 'head:', (await page.evaluate(() =>
      (document.querySelector('#head-out')?.textContent || '').trim())).slice(0, 200))

    await showView(page, 'Swap')

    const read = await page.evaluate(() => {
      const text = (id) => (document.querySelector('#' + id)?.textContent || '').trim()

      return {
        btcAddress: text('wallet-address-btc'),
        blakeAddress: text('wallet-address-blake'),
      }
    })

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

  await step(label + ': fund both chain wallets at those addresses', async () => {
    for (const [chain, address] of [
      ['btc', cards.btcAddress],
      ['blake', cards.blakeAddress],
    ]) {
      const txid = await rpc(chain, 'sendtoaddress', [address, FUND_AMOUNT])

      log(label, 'funded', chain, address, txid)
    }

    await mineOneBlock()
  })

  await step(label + ': see the funded balances in the cards', async () => {
    await showView(page, 'Setup')

    const read = () =>
      page.evaluate(() => {
        const text = (id) => (document.querySelector('#' + id)?.textContent || '').trim()

        return {
          btc: text('wallet-balance-btc'),
          blake: text('wallet-balance-blake'),
        }
      })

    // The head sees the coins only when a sync has passed the block that carries them, and
    // a sync pressed a moment too early scans the old tip and reports zero. So the read is
    // repeated on a deadline rather than assumed to be right the first time.
    await until('the funded balances', async () => {
      await showView(page, 'Setup')
      await dismissAlert(page)
      await button(page, 'Refresh wallets')
      await waitIdle(page)

      const seen = await read()

      log(label, 'balances:', JSON.stringify(seen))

      return Number(seen.btc) > 0 && Number(seen.blake) > 0 ? seen : null
    }, BALANCE_SECONDS * 1000, 5000)

    await shot(page, label + '-funded')
  })

  return { label, browser, context, page }
}

// publishOffer puts one offer on the relay from the maker's side.
async function publishOffer(maker) {
  const { page, label } = maker

  await step(label + ': publish an offer', async () => {
    await showView(page, 'Market')
    await page.fill('#market-blake', BLAKE_AMOUNT)
    await page.fill('#market-sats', BTC_SATS)
    await page.fill('#market-minutes', '60')
    await page.selectOption('#market-direction', 'blake-for-btc')
    const title = await runAction(page, '[data-uicmd="market-publish"]')

    log(label, 'published:', title)

    await until('the offer to appear in Your offers', () =>
      page.evaluate(() => document.querySelectorAll('#market-mine-rows tr').length > 0), 60000)
  })
}

// takeOffer has the taker take the maker's open offer.
async function takeOffer(taker) {
  const { page, label } = taker

  await step(label + ': take the maker offer', async () => {
    await showView(page, 'Market')
    await page.fill('#relays', RELAY_URL)
    await button(page, 'Set relays')

    // The offer is found by its terms, not by being the first row: a relay keeps what it
    // was given, and a previous run's advertisement is a different trade.
    const offer = page.locator('#market-open-rows tr').filter({ hasText: BLAKE_AMOUNT })

    await until('an open offer with these terms', async () => {
      await dismissAlert(page)
      await button(page, 'Refresh market')
      await waitIdle(page)

      return (await offer.count()) > 0
    }, 120000)

    const title = await runAction(page, '#market-open-rows tr:has-text("' + BLAKE_AMOUNT + '") button')

    log(label, 'took:', title)
  })
}

// acceptTake is the maker's second step: accept the take, which either creates the swap
// (blake-for-btc) or reserves the swap id and publishes the match (the reverse direction).
async function acceptTake(maker) {
  const { page, label } = maker

  await step(label + ': accept the take', async () => {
    await showView(page, 'Market')

    await until('a take on the maker offer', async () => {
      await dismissAlert(page)
      await button(page, 'Refresh market')
      await waitIdle(page)

      return page.evaluate(() => document.querySelectorAll('#market-takes-rows button').length > 0)
    }, 120000)

    const title = await runAction(page, '#market-takes-rows button')

    log(label, 'accepted:', title)
  })
}

// importMatch is the taker's step after a reverse take: the maker published a match that
// reserves the swap id, and the taker creates its side of the swap from it.
async function importMatch(taker) {
  const { page, label } = taker

  await step(label + ': import the match', async () => {
    await showView(page, 'Market')

    await until('a match to import', async () => {
      await dismissAlert(page)
      await button(page, 'Refresh matches')
      await waitIdle(page)

      return page.evaluate(() => document.querySelectorAll('#market-matches-rows button').length > 0)
    }, 180000)

    const title = await runAction(page, '#market-matches-rows button')

    log(label, 'imported:', title)
  })
}

// importOffer is the maker's last market step: the taker published the protocol offer, and
// the maker's record is created from it.
async function importOffer(maker) {
  const { page, label } = maker

  await step(label + ': import the counterparty offer', async () => {
    await showView(page, 'Market')

    await until('the counterparty offer to import', async () => {
      await dismissAlert(page)
      await button(page, 'Refresh matches')
      await waitIdle(page)

      return page.evaluate(() => document.querySelectorAll('#market-matches-rows button').length > 0)
    }, 180000)

    const title = await runAction(page, '#market-matches-rows button')

    log(label, 'imported:', title)
  })
}

// readSwap is the swap view's own state: the checkpoint, the recommended next action, and
// the id the view is showing.
async function readSwap(page) {
  return page.evaluate(() => ({
    state: document.body.getAttribute('data-swap-state') || '',
    next: document.body.getAttribute('data-next-action') || '',
    id: (document.querySelector('#swap-title')?.textContent || '').trim(),
    // The page's own sentence about why it recommends nothing, which is what a person
    // reads when the recommendation is manual attention.
    reason: (document.querySelector('#swap-reason')?.textContent || '').trim(),
    terms: (document.querySelector('#swap-terms')?.textContent || '').replace(/\s+/g, ' ').trim(),
  }))
}

// tryAction presses an action and reports what it said, including a refusal.
//
// The handshake buttons are always available because the page cannot know from the record
// whether the counterparty's message has arrived: "receive acceptance" refuses until it has,
// and that refusal is an answer, not a failure. So this one never throws.
async function tryAction(page, selector) {
  try {
    return await runAction(page, selector, 2, SHORT_BUDGET)
  } catch (err) {
    return 'refused: ' + err.message.slice(0, 120)
  }
}

// handshake presses the coordination actions a participant can always take.
//
// A market swap is created from the match, and the two sides still have to exchange the
// acceptance that pins the HTLC keys: Bob sends it, Alice reads it. Neither is a economic
// step, so neither is ever the recommendation, and a driver that only presses the
// recommendation sits at manual attention forever.
async function handshake(participant) {
  const { page, label } = participant

  for (const kind of ['accept-offer', 'receive-accept', 'watch-htlc', 'sync-funding', 'sync-settlement']) {
    const selector = 'button[data-uicmd="swap-action:' + kind + '"]'

    if ((await page.locator(selector).count()) === 0) {
      continue
    }

    const said = await tryAction(page, selector)

    if (said.startsWith('refused:')) {
      continue
    }

    log(label, 'handshake', kind, 'as', said)

    if (kind === 'watch-htlc') {
      // A watched script is only a scan set entry until the chain is read, and the coin the
      // claim spends exists in the wallet only after that read.
      await refreshWallets(page)
    }
  }
}

// refreshWallets syncs this participant's head and returns to the swap.
//
// It is best effort: the head's background service reads the chain every half minute anyway,
// so a page too busy to take the refresh must not end the run. What it buys is the read
// happening now rather than at the next tick.
async function refreshWallets(page) {
  try {
    await showView(page, 'Setup')
    await button(page, 'Refresh wallets')
    await waitIdle(page, 300000)
  } catch (err) {
    log('wallet refresh skipped:', err.message.slice(0, 120))
  }

  try {
    await showView(page, 'Swap')
  } catch (err) {
    log('return to the swap view skipped:', err.message.slice(0, 120))
  }
}

// advanceOnce presses the one action this side's reconciliation recommends, if there is a
// button for it, and mines a block so the action can confirm. It reports whether it did
// anything.
async function advanceOnce(participant) {
  const { page, label } = participant

  // The same economic action recommended against the same state means the chain has not
  // caught up with the action already taken: pressing it again would either refuse or
  // broadcast a second funding. The wait belongs to the head's own sync, which runs every
  // half minute.
  const signature = (snap) => snap.state + ':' + snap.next



  await showView(page, 'Swap')
  await button(page, 'Refresh')
  await waitIdle(page)

  // A command that created the swap queues its reconciliation, and the queue can hand over
  // between two results: the document is idle for a moment with nothing in it yet. The
  // read waits for the view to have a swap rather than reading that gap.
  const now = await until('the swap view to reconcile', async () => {
    const snap = await readSwap(page)

    return snap.state !== '' ? snap : null
  }, 300000, 1000)

  log(label, 'swap', now.id, now.state, 'next', now.next, '|', now.reason.slice(0, 200),
    '| terms', now.terms.slice(0, 300))

  //
  // Press whatever the recommendation names, if the page offers it. The recommendation is
  // the protocol's own order; the page only renders a button for a known action, and the
  // actions that are only coordination are pressed by handshake() below.
  //
  const selector = 'button[data-uicmd="swap-action:' + now.next + '"]'

  if ((await page.locator(selector).count()) === 0) {
    await handshake(participant)

    return false
  }

  // The same economic action recommended against the same state means the chain has not
  // caught up with the action already taken: pressing it again would either refuse or
  // broadcast a second funding. The wait belongs to the head's own sync.
  if (ECONOMIC.has(now.next) && lastEconomic.get(label) === signature(now)) {
    log(label, 'waiting for the chain to catch up with', now.next)

    await new Promise((resolve) => setTimeout(resolve, 10000))

    return false
  }

  if (ECONOMIC.has(now.next)) {
    lastEconomic.set(label, signature(now))
  }

  const title = await runAction(page, selector, 4, LONG_BUDGET)

  log(label, 'did', now.next, 'as', title)

  if (ECONOMIC.has(now.next)) {
    await mineOneBlock()

    // The funding or claim is in a block now, and this participant's head has to read it
    // before its own reconciliation can move: the background service would get there within
    // half a minute, and the explicit refresh is the same read done now.
    await refreshWallets(page)
  }

  return true
}

// driveSwap presses whatever each side's reconciliation recommends's reconciliation recommends, one action at a time,
// and mines a block between actions. It is the loop a person runs by hand: press the
// primary button, wait for the chain, refresh, press the next one.
async function driveSwap(participants) {
  // A run that ends on a refund is not the happy path. It used to count as a pass, so a
  // timelock run looked like a completed swap; the refund branches have their own
  // scenarios and this one accepts only COMPLETE.
  const done = (state) => state === 'COMPLETE'
  const final = (state) => state === 'COMPLETE' || state.endsWith('_REFUNDED')

  const snapshot = async () => {
    const out = []

    for (const participant of participants) {
      out.push({ participant, swap: await readSwap(participant.page) })
    }

    return out
  }

  await step('swap: drive both sides to a final state', async () => {
    const deadline = Date.now() + SWAP_SECONDS * 1000
    let last = ''

    while (Date.now() < deadline) {
      let acted = false

      for (const participant of participants) {
        const state = (await readSwap(participant.page)).state

        if (final(state)) {
          continue
        }

        if (await advanceOnce(participant)) {
          acted = true
        }
      }

      const states = await snapshot()

      last = states.map((s) => s.participant.label + '=' + s.swap.state).join(' ')

      if (states.every((s) => final(s.swap.state))) {
        if (!states.every((s) => done(s.swap.state))) {
          throw new Error('the swap ended on a refund, not a completion: ' + last)
        }

        // Both sides name the same swap, which is the record the two of them built from
        // the offer, the take and the match: two different ids would mean two swaps.
        const ids = states.map((s) => s.swap.id).filter((id) => id !== '' && id !== '—')

        if (ids.length === 2 && ids[0] !== ids[1]) {
          throw new Error('the two sides name different swaps: ' + JSON.stringify(ids))
        }

        log('swap: final', last)

        await shot(participants[0].page, 'maker-complete')
        await shot(participants[1].page, 'taker-complete')

        return
      }

      if (!acted) {
        // Nothing to press: the head is probably a block behind the chain and its own
        // service will catch up within half a minute. Waiting is the right move here, not
        // mining: heights are the swap's clock.
        await new Promise((resolve) => setTimeout(resolve, 3000))
      }
    }

    throw new Error('the swap did not finish: ' + last)
  })
}

// flow is the whole exchange: two participants, one offer, one take, one swap, both sides
// to a final state.
async function flow() {
  log('network', NETWORK, 'relay', RELAY_URL, 'terms', BLAKE_AMOUNT, '/', BTC_SATS)

  const maker = await openParticipant('maker')
  const taker = await openParticipant('taker')

  await shot(maker.page, 'maker-ready')
  await shot(taker.page, 'taker-ready')

  await publishOffer(maker)
  await takeOffer(taker)
  await acceptTake(maker)

  //
  // Which side creates the swap is the take's direction, not the page's choice. In the
  // blake-for-btc direction the maker's acceptance creates the record and the taker
  // imports the match; in the reverse direction the maker only reserves the id, the taker
  // creates the record, and the maker imports the taker's protocol offer afterwards.
  //
  const makerCreated = await until('the maker swap view to show its swap', async () => {
    const snap = await readSwap(maker.page)

    return snap.state !== '' ? snap : null
  }, 60000, 1000).catch(() => null)

  await importMatch(taker)

  // The taker's side is what publishes the protocol offer the maker imports, so it gets
  // one turn before the maker's market read looks for that offer. Whichever action it
  // recommends is safe here; the maker cannot fund until it has imported anyway.
  await step('taker: take its first swap action', async () => {
    for (let turn = 0; turn < 2; turn++) {
      if (!(await advanceOnce(taker))) {
        return
      }
    }
  })

  if (!makerCreated) {
    await importOffer(maker)
  }

  await driveSwap([maker, taker])

  await maker.browser.close()
  await taker.browser.close()

  return true
}

main().catch(async (err) => {
  log('FAILED:', err.message)
  process.exit(1)
})
