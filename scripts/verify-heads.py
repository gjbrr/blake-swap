#!/usr/bin/env python3
"""Prove the two browser heads follow both chains through the gateway.

Each origin is opened in its own browser process with its own profile, so the
two heads share no storage. The script creates each vault, points it at the
relay, connects the head (two seeds, two nostr+chaindata URIs), waits for the
two wallet cards, funds the four addresses from the node wallets, asks both
pages to refresh, and checks that each head sees its own coins and nobody
else's address.

It also writes one screenshot per head, because the last gate before the UI is
someone looking at the two panes.

Usage: scripts/verify-heads.py [--budget SECONDS] [--keep]
Exit:  0 pass, 1 fail, 77 skipped (no browser).
"""

from __future__ import annotations

import argparse
import asyncio
import base64
import importlib.util
import json
import shutil
import subprocess
import sys
import tempfile
import time
import urllib.request
from decimal import Decimal
from pathlib import Path

ROOT = Path(__file__).resolve().parent.parent

spec = importlib.util.spec_from_file_location(
    "verify_browser", ROOT / "scripts" / "verify-browser.py",
)
vb = importlib.util.module_from_spec(spec)
spec.loader.exec_module(vb)

# Both rendezvous relays. The chain-data URIs already name both; the market and
# coordination traffic must too, or losing one relay loses every message.
RELAY = "ws://127.0.0.1:7777 ws://127.0.0.1:7778"

# The demo seeds are fixed, so their first receive addresses are too. A head
# that shows a different address is a head that derived a different seed.
HEADS = {
    "alice": {
        "url": "http://127.0.0.1:8787/?headauto=0",
        "btc": "bcrt1qc74th7kymdhva56ntt26yzzsn5ujz2wtz3al4w",
        "blake": "bcrt1ql4crvnqa03yxj7qwqw7r56q7q0hdwjdl24sz2k",
    },
    "bob": {
        "url": "http://127.0.0.1:8788/?headauto=0",
        "btc": "bcrt1q8ks2gl5934232qeg44g2en0u948akr2ue8fgu9",
        "blake": "bcrt1qwxx5466zc0dq478zh6dwmhc899f885ra3fwnqq",
    },
}

CARDS_JS = """(() => {
  const cards = [...document.querySelectorAll('#wallet-cards .wallet-card')];
  return JSON.stringify(cards.map((card) => {
    const facts = {};
    const names = [...card.querySelectorAll('dt')];
    const values = [...card.querySelectorAll('dd')];
    names.forEach((dt, i) => { facts[dt.innerText.trim()] = values[i] ? values[i].innerText.trim() : ''; });
    return { label: (card.querySelector('h3') || {}).innerText || '', facts };
  }));
})()"""


def browser() -> str:
    found = vb.find_browser()

    if not found:
        print("SKIP: no browser found", file=sys.stderr)
        raise SystemExit(77)

    return found


def launch(binary: str, url: str, work: Path, name: str):
    port = vb.free_port()
    profile = work / name
    profile.mkdir(parents=True)

    console = open(work / f"{name}.chrome.log", "w")

    process = subprocess.Popen(
        [
            binary,
            "--headless=new",
            "--disable-gpu",
            "--no-sandbox",
            "--enable-logging=stderr",
            "--v=0",
            f"--user-data-dir={profile}",
            f"--remote-debugging-port={port}",
            "--window-size=1440,1800",
            "--hide-scrollbars",
            url,
        ],
        stdout=console,
        stderr=subprocess.STDOUT,
    )

    deadline = time.time() + 30

    while time.time() < deadline:
        try:
            urllib.request.urlopen(
                f"http://127.0.0.1:{port}/json/version", timeout=1,
            )

            return process, port
        except Exception:
            time.sleep(0.2)

    process.terminate()
    raise RuntimeError("the browser never opened a debugging port")


async def session(port: int, budget: float):
    targets = json.load(
        urllib.request.urlopen(f"http://127.0.0.1:{port}/json/list"),
    )
    pages = [target for target in targets if target.get("type") == "page"]

    if not pages:
        raise RuntimeError("the browser opened no page target")

    ws = await vb.websockets.connect(
        pages[0]["webSocketDebuggerUrl"], max_size=8 << 20,
    )

    await ws.send(json.dumps({"id": 1, "method": "Runtime.enable", "params": {}}))

    while True:
        message = json.loads(await asyncio.wait_for(ws.recv(), timeout=10))

        if message.get("id") == 1:
            break

    ui = vb.Ui(ws, budget)
    ui.counter = [1000]

    return ws, ui


async def screenshot(ws, ui, path: Path) -> None:
    await vb.cdp(ws, "Page.enable", {}, ui.counter)

    result = await vb.cdp(
        ws, "Page.captureScreenshot", {"format": "png", "captureBeyondViewport": True},
        ui.counter,
    )

    data = result.get("result", {}).get("data", "")

    if not data:
        print(f"  screenshot failed: {result}", file=sys.stderr)

    if data:
        path.write_bytes(base64.b64decode(data))
        print(f"  screenshot: {path}")


async def click_until(ui, uicmd: str, settled, budget: float) -> bool:
    """Click a control until the page shows the effect.

    A command sent while another is in flight is dropped by design, so a check
    that clicks once is a check that races the page's own startup queue.
    """
    deadline = time.time() + budget

    while time.time() < deadline:
        if await settled():
            return True

        if not await ui.click(uicmd):
            return False

        await asyncio.sleep(0.25)

    return await settled()


async def cards(ui) -> list[dict]:
    raw = await ui.js(CARDS_JS)

    return json.loads(raw)


async def bring_up(ui, name: str, expected: dict, shot: Path) -> dict:
    if not await ui.wait_boot(120):
        print(f"FAIL: {name}: the boot gate never cleared", file=sys.stderr)

        return False

    if not await vb.open_vault(ui, "head"):
        print(f"FAIL: {name}: the vault or identity was not set", file=sys.stderr)

        return False

    # The page runs a startup queue as soon as the vault opens, and a click
    # that lands while a command is in flight is ignored on purpose. Wait for
    # the queue to drain, then retry the one click that configures the client.
    if not await ui.wait_busy_idle(120):
        print(f"FAIL: {name}: the startup queue never drained", file=sys.stderr)

        return False

    await ui.view("setup")
    await ui.set("relays", RELAY)

    if not await click_until(
        ui, "market-set-relays",
        lambda: ui.wait_panel("market-relays-out", "relays set", 2), 60,
    ):
        print(
            f"FAIL: {name}: the relay was not set\n"
            f"  panel: {await ui.panel('market-relays-out')}",
            file=sys.stderr,
        )

        return False

    print(f"PASS: {name}: relay configured")

    if not await click_until(
        ui, "head-configure",
        lambda: ui.wait_attr("headConfigured", budget=2), 60,
    ):
        print(
            f"FAIL: {name}: the head was never configured\n"
            f"  head out: {await ui.panel('head-out')}\n"
            f"  alert:    {await ui.panel('alert-text')}",
            file=sys.stderr,
        )

        return False

    # Two cards are not enough: the bootstrap draws two rows for the RPC
    # wallets before the head exists. The head's cards are the ones whose
    # labels are the two chains and whose addresses are derived.
    reached = await vb.poll(
        ui.ws,
        "(() => {"
        "  const cards = [...document.querySelectorAll('#wallet-cards .wallet-card')];"
        "  if (cards.length !== 2) return '';"
        "  const labels = cards.map(c => ((c.querySelector('h3') || {}).innerText || '').trim()).sort().join('|');"
        "  if (labels !== 'BLAKE|BTC') return '';"
        "  const addresses = cards.map(c => {"
        "    const values = [...c.querySelectorAll('dd')];"
        "    return values[2] ? values[2].innerText.trim() : '';"
        "  });"
        "  return addresses.every(a => a.startsWith('bcrt1')) ? 'true' : '';"
        "})()",
        ui.budget,
    )

    if reached != "true":
        print(
            f"FAIL: {name}: the wallet cards never filled\n"
            f"  head out: {await ui.panel('head-out')}\n"
            f"  wallets:  {await ui.panel('wallets')}\n"
            f"  alert:    {await ui.panel('alert-text')}",
            file=sys.stderr,
        )

        return False

    got = await cards(ui)
    by_label = {card["label"].strip().upper(): card["facts"] for card in got}

    for label, address in (("BTC", expected["btc"]), ("BLAKE", expected["blake"])):
        facts = by_label.get(label)

        if facts is None:
            print(f"FAIL: {name}: no {label} card", file=sys.stderr)

            return False

        if facts.get("address") != address:
            print(
                f"FAIL: {name}: {label} address {facts.get('address')!r} != {address!r}",
                file=sys.stderr,
            )

            return False

        print(f"PASS: {name}: {label} wallet at {address} (balance {facts.get('balance')})")

    await screenshot(ui.ws, ui, shot)

    return {label: Decimal(facts.get("balance", "0") or "0") for label, facts in by_label.items()}


async def refresh(ui, name: str, before: dict) -> bool:
    if not await ui.click("head-sync"):
        print(f"FAIL: {name}: the refresh control was not found", file=sys.stderr)

        return False

    if not await ui.wait_idle(ui.budget):
        print(f"FAIL: {name}: the refresh never finished", file=sys.stderr)

        return False

    if error := await ui.last_error():
        print(f"FAIL: {name}: the refresh was refused: {error}", file=sys.stderr)

        return False

    got = await cards(ui)
    by_label = {card["label"].strip().upper(): card["facts"] for card in got}

    for label, added in (("BTC", Decimal("0.01")), ("BLAKE", Decimal("1"))):
        facts = by_label.get(label, {})
        balance = facts.get("balance", "")
        want = before[label] + added

        try:
            got_balance = Decimal(balance)
        except Exception:
            got_balance = Decimal(-1)

        if got_balance != want:
            print(
                f"FAIL: {name}: {label} balance {balance!r}, want {want} "
                f"(birthday {before[label]} + {added})\n"
                f"  cards: {got}",
                file=sys.stderr,
            )

            return False

        print(f"PASS: {name}: {label} balance {before[label]} -> {balance}")

    return True


async def drive(ports: dict[str, int], budget: float, work: Path) -> int:
    sessions = {}

    try:
        for name, port in ports.items():
            sessions[name] = await session(port, budget)

        initial = {}

        for name, expected in HEADS.items():
            _, ui = sessions[name]
            balances = await bring_up(ui, name, expected, work / f"head-{name}.png")

            if not balances:
                return 1

            initial[name] = balances

        # Fund all four wallets from the node wallets. Each head is already
        # parked at its birthday, so this is the only history they should see.
        for name, expected in HEADS.items():
            vb.node_cli("btc", "sendtoaddress", expected["btc"], "0.01", wallet="alice")
            vb.node_cli("blake", "sendtoaddress", expected["blake"], "1", wallet="alice")

        vb.mine("btc")
        vb.mine("blake")

        print("PASS: funded the four head addresses")

        for name in HEADS:
            _, ui = sessions[name]

            if not await refresh(ui, name, initial[name]):
                return 1

        return 0
    finally:
        for _, (ws, _) in sessions.items():
            await ws.close()


def main() -> int:
    parser = argparse.ArgumentParser()
    parser.add_argument("--budget", type=float, default=300.0)
    parser.add_argument("--keep", action="store_true")
    args = parser.parse_args()

    binary = browser()
    work = Path(tempfile.mkdtemp(prefix="verify-heads."))
    processes = []

    try:
        ports = {}

        for name, expected in HEADS.items():
            process, port = launch(binary, expected["url"], work, name)
            processes.append(process)
            ports[name] = port

        code = asyncio.run(drive(ports, args.budget, work))

        for name in HEADS:
            chrome_log = work / f"{name}.chrome.log"

            if chrome_log.is_file():
                kept_log = ROOT / "rig" / f"head-{name}.console.log"
                kept_log.parent.mkdir(parents=True, exist_ok=True)
                shutil.copyfile(chrome_log, kept_log)
                print(f"head {name} console: {kept_log}")

            shot = work / f"head-{name}.png"
            kept = ROOT / "rig" / f"head-{name}.png"

            if shot.is_file():
                kept.parent.mkdir(parents=True, exist_ok=True)
                shutil.copyfile(shot, kept)
                print(f"head {name}: {kept}")

        return code
    finally:
        for process in processes:
            process.terminate()

            try:
                process.wait(timeout=10)
            except subprocess.TimeoutExpired:
                process.kill()

        if not args.keep:
            shutil.rmtree(work, ignore_errors=True)


if __name__ == "__main__":
    raise SystemExit(main())
