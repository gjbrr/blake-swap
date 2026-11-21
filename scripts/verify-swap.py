#!/usr/bin/env python3
"""Run one whole swap between the two browser heads.

Both sides are pages: Alice creates and publishes, Bob accepts by id, and every
funding, claim and announcement is a button on the page. The only things this
script does from outside are mining a block and funding nothing: the two heads
already hold their coins from the page's own wallet.

The chain data is the head's, so after every mine the page is told to refresh
both chains (the same Refresh wallets a person presses) before the settlement
command that needs the new block.

Usage: scripts/verify-swap.py [--budget SECONDS] [--keep]
Exit:  0 pass, 1 fail, 77 skipped (no browser).
"""

from __future__ import annotations

import argparse
import asyncio
import importlib.util
import json
import shutil
import subprocess
import sys
import tempfile
import time
from pathlib import Path

ROOT = Path(__file__).resolve().parent.parent

spec = importlib.util.spec_from_file_location(
    "verify_heads", ROOT / "scripts" / "verify-heads.py",
)
vh = importlib.util.module_from_spec(spec)
spec.loader.exec_module(vh)

vb = vh.vb

RELAY = vh.RELAY
ALICE_SECRET = "11" * 32
BOB_SECRET = "22" * 32


def mine(chain: str) -> None:
    vb.mine(chain)


def wait_mempool(chain: str, budget: float = 30) -> bool:
    """Wait until the node has the broadcast transaction, before mining it."""
    deadline = time.time() + budget

    while time.time() < deadline:
        try:
            held = json.loads(vb.node_cli(chain, "getrawmempool") or "[]")
        except Exception:
            held = []

        if held:
            return True

        time.sleep(0.1)

    print(f"FAIL: nothing reached the {chain} mempool", file=sys.stderr)

    return False


async def wait_state(ui, want: str, budget: float = 120) -> bool:
    reached = await vb.poll(
        ui.ws, f"document.body.dataset.swapState === {want!r} ? 'true' : ''", budget,
    )

    if reached != "true":
        print(
            f"FAIL: state {await _attr(ui, 'swapState')!r}, want {want!r}; "
            f"next {await _attr(ui, 'nextAction')!r}; "
            f"error {await _attr(ui, 'lastError')!r}\n"
            f"actions: {await _attr(ui, 'swapActions')!r}\n"
            f"panel:\n{await _panel(ui, 'swap-action-out')}",
            file=sys.stderr,
        )

        return False

    return True


async def _attr(ui, name: str) -> str:
    return str(await ui.js(f"document.body.dataset['{name}'] || ''"))


async def _panel(ui, element_id: str) -> str:
    return str(await ui.js(f"document.getElementById('{element_id}').innerText"))


async def refresh_swap(ui, budget: float = 120) -> bool:
    if not await ui.click("swap-refresh"):
        print("FAIL: the swap refresh control was not found", file=sys.stderr)

        return False

    if not await ui.wait_idle(budget):
        print("FAIL: the swap refresh never finished", file=sys.stderr)

        return False

    error = await _attr(ui, "lastError")

    if error:
        print(f"FAIL: the swap refresh was refused: {error}", file=sys.stderr)

        return False

    return True


async def action(ui, name: str, budget: float = 180) -> bool:
    """Refresh, wait for one action button, click it, and insist it worked."""
    for _ in range(3):
        if not await refresh_swap(ui, budget):
            return False

        present = await vb.poll(
            ui.ws,
            f"document.querySelector(\"[data-uicmd='swap-action:{name}']\") ? 'true' : ''",
            20,
        )

        if present == "true":
            break
    else:
        print(
            f"FAIL: action {name} was never offered; "
            f"actions {await _attr(ui, 'swapActions')!r}; "
            f"state {await _attr(ui, 'swapState')!r}",
            file=sys.stderr,
        )

        return False

    if not await ui.swap_action(name):
        return False

    print(f"PASS: action {name}")

    return True


async def optional_action(ui, name: str, budget: float = 180) -> bool:
    """Click an action when the page offers it; it is not every state that needs it."""
    for _ in range(2):
        if not await refresh_swap(ui, budget):
            return False

        present = await vb.poll(
            ui.ws,
            f"document.querySelector(\"[data-uicmd='swap-action:{name}']\") ? 'true' : ''",
            5,
        )

        if present == "true":
            return await ui.swap_action(name)

    return True


async def head_sync(ui, name: str, budget: float = 240) -> bool:
    if not await ui.click("head-sync"):
        print(f"FAIL: {name}: the Refresh wallets control was not found", file=sys.stderr)

        return False

    if not await ui.wait_idle(budget):
        print(f"FAIL: {name}: Refresh wallets never finished", file=sys.stderr)

        return False

    error = await _attr(ui, "lastError")

    if error:
        print(f"FAIL: {name}: Refresh wallets was refused: {error}", file=sys.stderr)

        return False

    print(f"PASS: {name}: wallets refreshed")

    return True


async def identity_public(ui) -> str:
    text = await _panel(ui, "identity")
    value = text.split("identity:", 1)[-1].strip()

    return value


async def bring_up(ui, name: str, secret: str) -> str:
    """Create the vault, set this head's identity and relays, and connect it."""
    if not await ui.wait_boot(120):
        return ""

    if not await vb.open_vault(ui, "head"):
        print(f"FAIL: {name}: the vault was not created", file=sys.stderr)

        return ""

    await ui.view("setup")
    await ui.set("identity-secret", secret)

    if not await ui.act("identity-set", confirm=False):
        print(f"FAIL: {name}: the identity was not set", file=sys.stderr)

        return ""

    if not await ui.wait_idle(120):
        print(f"FAIL: {name}: setting the identity never finished", file=sys.stderr)

        return ""

    await ui.set("relays", RELAY)

    if not await vh.click_until(
        ui, "market-set-relays",
        lambda: ui.wait_panel("market-relays-out", "relays set", 2), 60,
    ):
        print(f"FAIL: {name}: the relay was not set", file=sys.stderr)

        return ""

    if not await vh.click_until(
        ui, "head-configure",
        lambda: ui.wait_attr("headConfigured", budget=2), 60,
    ):
        print(
            f"FAIL: {name}: the head was not configured\n"
            f"  out: {await _panel(ui, 'head-out')}\n"
            f"  alert: {await _panel(ui, 'alert-text')}",
            file=sys.stderr,
        )

        return ""

    reached = await vb.poll(
        ui.ws,
        "(() => {"
        "  const cards = [...document.querySelectorAll('#wallet-cards .wallet-card')];"
        "  if (cards.length !== 2) return '';"
        "  const labels = cards.map(c => ((c.querySelector('h3') || {}).innerText || '').trim()).sort().join('|');"
        "  if (labels !== 'BLAKE|BTC') return '';"
        "  return 'true';"
        "})()",
        ui.budget,
    )

    if reached != "true":
        print(
            f"FAIL: {name}: the head cards never filled\n"
            f"  out: {await _panel(ui, 'head-out')}\n"
            f"  alert: {await _panel(ui, 'alert-text')}",
            file=sys.stderr,
        )

        return ""

    public = await identity_public(ui)

    if len(public) != 64:
        print(f"FAIL: {name}: identity is {public!r}", file=sys.stderr)

        return ""

    print(f"PASS: {name}: head connected, identity {public[:12]}…")

    return public


async def drive(ports: dict[str, int], budget: float, work: Path) -> int:
    sessions = {}

    try:
        for name, port in ports.items():
            sessions[name] = await vh.session(port, budget)

        alice_ui = sessions["alice"][1]
        bob_ui = sessions["bob"][1]

        alice_pub = await bring_up(alice_ui, "alice", ALICE_SECRET)
        bob_pub = await bring_up(bob_ui, "bob", BOB_SECRET)

        if not alice_pub or not bob_pub:
            return 1

        if alice_pub == bob_pub:
            print("FAIL: the two heads share one identity", file=sys.stderr)

            return 1

        # Fund the four head wallets: 0.01 BTC and 1 BLAKE each. The nodes do
        # this once, before the swap; the pages find the coins with their own
        # chain clients.
        for expected in vh.HEADS.values():
            vb.node_cli("btc", "sendtoaddress", expected["btc"], "0.01", wallet="alice")
            vb.node_cli("blake", "sendtoaddress", expected["blake"], "1", wallet="alice")

        mine("btc")
        mine("blake")

        for name, ui in (("alice", alice_ui), ("bob", bob_ui)):
            if not await head_sync(ui, name):
                return 1

        print("PASS: the four head wallets are funded")

        # Alice creates the swap and publishes the offer.
        await alice_ui.view("swap")
        await alice_ui.wait_idle(60)
        await alice_ui.set("new-blake", "0.1")
        await alice_ui.set("new-sats", "25000")

        if not await alice_ui.act("engine-new", confirm=False):
            print("FAIL: creating the swap was not confirmed", file=sys.stderr)

            return 1

        if not await alice_ui.wait_idle(240):
            print("FAIL: creating the swap never finished", file=sys.stderr)

            return 1

        swap_id = str(await vb.poll(
            alice_ui.ws,
            "(document.body.dataset.selectedSwap || '').trim()",
            60,
        ) or "")

        if len(swap_id) != 12:
            print(f"FAIL: swap id {swap_id!r}", file=sys.stderr)

            return 1

        print(f"PASS: Alice created swap {swap_id}")

        if not await action(alice_ui, "publish-offer"):
            return 1

        # Bob accepts the offer by id, pinning Alice's key.
        await bob_ui.view("swaps")
        await bob_ui.wait_idle(60)
        await bob_ui.set("accept-swap-id", swap_id)
        await bob_ui.set("accept-alice-pub", alice_pub)

        if not await bob_ui.act("engine-accept-offer"):
            print("FAIL: accepting the offer was not confirmed", file=sys.stderr)

            return 1

        if not await bob_ui.wait_idle(240):
            print("FAIL: accepting the offer never finished", file=sys.stderr)

            return 1

        if not await wait_state(bob_ui, "OFFERED"):
            return 1

        print("PASS: Bob accepted the offer")

        if not await action(alice_ui, "receive-accept"):
            return 1

        # BLAKE funding.
        if not await action(alice_ui, "fund-blake"):
            return 1

        if not wait_mempool("blake"):
            return 1

        mine("blake")

        if not await head_sync(alice_ui, "alice"):
            return 1

        if not await action(alice_ui, "sync-funding"):
            return 1

        if not await wait_state(alice_ui, "BLAKE_FUNDED"):
            return 1

        if not await action(alice_ui, "publish-blake-funded"):
            return 1

        # Bob's chain has to pass the funding block before his wallet can answer
        # for the HTLC output; the message carries the txid, not the block.
        if not await head_sync(bob_ui, "bob"):
            return 1

        if not await action(bob_ui, "receive-blake-funded"):
            return 1

        if not await action(bob_ui, "watch-htlc"):
            return 1

        if not await head_sync(bob_ui, "bob"):
            return 1

        # BTC funding.
        if not await action(bob_ui, "fund-btc"):
            return 1

        if not wait_mempool("btc"):
            return 1

        mine("btc")

        if not await head_sync(bob_ui, "bob"):
            return 1

        if not await action(bob_ui, "sync-funding"):
            return 1

        if not await wait_state(bob_ui, "BTC_FUNDED"):
            return 1

        if not await action(bob_ui, "publish-btc-funded"):
            return 1

        # Alice's BTC cursor has to pass Bob's funding block first.
        if not await head_sync(alice_ui, "alice"):
            return 1

        if not await action(alice_ui, "receive-btc-funded"):
            return 1

        if not await action(alice_ui, "watch-htlc"):
            return 1

        if not await head_sync(alice_ui, "alice"):
            return 1

        if not await action(alice_ui, "claim-btc"):
            return 1

        if not wait_mempool("btc"):
            return 1

        mine("btc")

        if not await head_sync(alice_ui, "alice"):
            return 1

        if not await head_sync(bob_ui, "bob"):
            return 1

        if not await action(alice_ui, "sync-settlement"):
            return 1

        if not await wait_state(alice_ui, "BTC_CLAIMED"):
            return 1

        if not await action(alice_ui, "publish-btc-claimed"):
            return 1

        # Bob reads the secret out of the claim and claims BLAKE.
        if not await action(bob_ui, "receive-btc-claimed"):
            return 1

        if not await action(bob_ui, "extract-secret"):
            return 1

        if not await head_sync(bob_ui, "bob"):
            return 1

        if not await action(bob_ui, "claim-blake"):
            return 1

        if not wait_mempool("blake"):
            return 1

        mine("blake")

        if not await head_sync(bob_ui, "bob"):
            return 1

        if not await action(bob_ui, "sync-settlement"):
            return 1

        if not await wait_state(bob_ui, "BLAKE_CLAIMED"):
            return 1

        if not await action(bob_ui, "publish-blake-claimed"):
            return 1

        # Alice's BLAKE chain has to include Bob's claim before her record can
        # read the transaction out of a verified block.
        if not await head_sync(alice_ui, "alice"):
            return 1

        # Alice completes.
        if not await action(alice_ui, "receive-blake-claimed"):
            return 1

        if not await action(alice_ui, "complete"):
            return 1

        if not await wait_state(alice_ui, "COMPLETE"):
            return 1

        print("PASS: Alice COMPLETE, Bob BLAKE_CLAIMED")

        for name, ui in (("alice", alice_ui), ("bob", bob_ui)):
            await vh.screenshot(ui.ws, ui, work / f"swap-{name}.png")

        return 0
    finally:
        for _, (ws, _) in sessions.items():
            await ws.close()


def main() -> int:
    parser = argparse.ArgumentParser()
    parser.add_argument("--budget", type=float, default=300.0)
    parser.add_argument("--keep", action="store_true")
    args = parser.parse_args()

    binary = vh.browser()
    work = Path(tempfile.mkdtemp(prefix="verify-swap."))
    processes = []

    try:
        ports = {}

        for name, expected in vh.HEADS.items():
            process, port = vh.launch(binary, expected["url"], work, name)
            processes.append(process)
            ports[name] = port

        code = asyncio.run(drive(ports, args.budget, work))

        for name in vh.HEADS:
            shot = work / f"swap-{name}.png"
            kept = ROOT / "rig" / f"swap-{name}.png"

            if shot.is_file():
                kept.parent.mkdir(parents=True, exist_ok=True)
                shutil.copyfile(shot, kept)
                print(f"swap {name}: {kept}")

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
