#!/usr/bin/env python3
"""Prove both refund branches in the browser.

The swap is funded on both chains and then abandoned: Bob refunds his Bitcoin
with the timelock branch, announces it, Alice reads it, and only then Alice
refunds the BLAKE she funded. Nothing here is a CLI settlement: every refund is
the page's own button, against the head's own wallet and chain client.

Usage: scripts/verify-refund.py [--budget SECONDS] [--keep]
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
from pathlib import Path

ROOT = Path(__file__).resolve().parent.parent

spec = importlib.util.spec_from_file_location(
    "verify_swap", ROOT / "scripts" / "verify-swap.py",
)
vs = importlib.util.module_from_spec(spec)
spec.loader.exec_module(vs)

vh = vs.vh
vb = vs.vb

TERMS_JS = """(() => {
  const dl = document.getElementById('swap-terms');
  const names = [...dl.querySelectorAll('dt')];
  const values = [...dl.querySelectorAll('dd')];
  const facts = {};
  names.forEach((dt, i) => { facts[dt.innerText.trim()] = values[i] ? values[i].innerText.trim() : ''; });
  return JSON.stringify(facts);
})()"""


async def terms(ui) -> dict:
    return json.loads(await ui.js(TERMS_JS))


async def pass_timeouts(ui) -> bool:
    """Mine both chains past the swap's own deadlines."""
    facts = await terms(ui)

    try:
        deadlines = {
            "btc": int(facts["BTC timeout"]),
            "blake": int(facts["BLAKE timeout"]),
        }
    except (KeyError, ValueError):
        print(f"FAIL: no timeout heights in {facts!r}", file=sys.stderr)

        return False

    for chain, deadline in deadlines.items():
        tip = int(vb.node_cli(chain, "getblockcount"))
        blocks = deadline + 2 - tip
        moved = 0

        # In chunks, with a refresh between them. The head's chain client is a
        # sequential protocol over a relay tunnel, and a single 50-block jump is
        # a burst it was not designed to carry; a person on regtest would also
        # refresh between rounds of mining.
        while moved < blocks:
            chunk = min(10, blocks - moved)
            vb.mine(chain, chunk)
            moved += chunk

            if not await vs.head_sync(ui, "timeouts"):
                return False

        print(f"PASS: {chain} tip {tip} -> {deadline + 2} (timeout {deadline})")

    return True


async def offer(ui, name: str, budget: float = 180) -> bool:
    """Click a swap action the reconciliation is expected to recommend."""
    for _ in range(4):
        if not await vs.refresh_swap(ui, budget):
            return False

        present = await vb.poll(
            ui.ws,
            f"document.querySelector(\"[data-uicmd='swap-action:{name}']\") ? 'true' : ''",
            20,
        )

        if present == "true":
            return await ui.swap_action(name)

        # Not recommended yet: one more block sometimes is all the difference
        # between "the tip is at the timeout" and "the tip is past it".
        for chain in ("btc", "blake"):
            vb.mine(chain, 1)

        if not await vs.head_sync(ui, "timeouts"):
            return False

    print(
        f"FAIL: action {name} was never offered; "
        f"next {await vs._attr(ui, 'nextAction')!r}; "
        f"state {await vs._attr(ui, 'swapState')!r}",
        file=sys.stderr,
    )

    return False


async def drive(ports: dict[str, int], budget: float, work: Path) -> int:
    sessions = {}

    try:
        for name, port in ports.items():
            sessions[name] = await vh.session(port, budget)

        alice_ui = sessions["alice"][1]
        bob_ui = sessions["bob"][1]

        alice_pub = await vs.bring_up(alice_ui, "alice", vs.ALICE_SECRET)
        bob_pub = await vs.bring_up(bob_ui, "bob", vs.BOB_SECRET)

        if not alice_pub or not bob_pub or alice_pub == bob_pub:
            return 1

        for expected in vh.HEADS.values():
            vb.node_cli("btc", "sendtoaddress", expected["btc"], "0.01", wallet="alice")
            vb.node_cli("blake", "sendtoaddress", expected["blake"], "1", wallet="alice")

        vb.mine("btc")
        vb.mine("blake")

        for name, ui in (("alice", alice_ui), ("bob", bob_ui)):
            if not await vs.head_sync(ui, name):
                return 1

        print("PASS: the four head wallets are funded")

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
            alice_ui.ws, "(document.body.dataset.selectedSwap || '').trim()", 60,
        ) or "")

        if len(swap_id) != 12:
            print(f"FAIL: swap id {swap_id!r}", file=sys.stderr)

            return 1

        print(f"PASS: Alice created swap {swap_id}")

        if not await vs.action(alice_ui, "publish-offer"):
            return 1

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

        if not await vs.wait_state(bob_ui, "OFFERED"):
            return 1

        if not await vs.action(alice_ui, "receive-accept"):
            return 1

        # Fund both legs, then stop: this swap is going to be abandoned.
        if not await vs.action(alice_ui, "fund-blake"):
            return 1

        if not vs.wait_mempool("blake"):
            return 1

        vb.mine("blake")

        if not await vs.head_sync(alice_ui, "alice"):
            return 1

        if not await vs.action(alice_ui, "sync-funding"):
            return 1

        if not await vs.wait_state(alice_ui, "BLAKE_FUNDED"):
            return 1

        if not await vs.action(alice_ui, "publish-blake-funded"):
            return 1

        if not await vs.head_sync(bob_ui, "bob"):
            return 1

        if not await vs.action(bob_ui, "receive-blake-funded"):
            return 1

        if not await vs.action(bob_ui, "watch-htlc"):
            return 1

        if not await vs.head_sync(bob_ui, "bob"):
            return 1

        if not await vs.action(bob_ui, "fund-btc"):
            return 1

        if not vs.wait_mempool("btc"):
            return 1

        vb.mine("btc")

        if not await vs.head_sync(bob_ui, "bob"):
            return 1

        if not await vs.action(bob_ui, "sync-funding"):
            return 1

        if not await vs.wait_state(bob_ui, "BTC_FUNDED"):
            return 1

        if not await vs.action(bob_ui, "publish-btc-funded"):
            return 1

        if not await vs.head_sync(alice_ui, "alice"):
            return 1

        if not await vs.action(alice_ui, "receive-btc-funded"):
            return 1

        if not await vs.action(alice_ui, "watch-htlc"):
            return 1

        if not await vs.head_sync(alice_ui, "alice"):
            return 1

        print("PASS: both legs funded; the swap is now abandoned")

        if not await pass_timeouts(alice_ui):
            return 1

        for name, ui in (("alice", alice_ui), ("bob", bob_ui)):
            if not await vs.head_sync(ui, name):
                return 1

        # Bob refunds the Bitcoin he funded.
        if not await offer(bob_ui, "refund-btc"):
            print("FAIL: Bob's Bitcoin refund was not clicked", file=sys.stderr)

            return 1

        if not vs.wait_mempool("btc"):
            return 1

        vb.mine("btc")

        if not await vs.head_sync(bob_ui, "bob"):
            return 1

        if not await vs.action(bob_ui, "sync-settlement"):
            return 1

        if not await vs.wait_state(bob_ui, "BTC_REFUNDED"):
            return 1

        if not await vs.action(bob_ui, "publish-btc-refunded"):
            return 1

        print("PASS: Bob's BTC refund is confirmed and announced")

        if not await vs.head_sync(alice_ui, "alice"):
            return 1

        if not await vs.action(alice_ui, "receive-btc-refunded"):
            return 1

        if not await vs.wait_state(alice_ui, "BTC_REFUNDED"):
            return 1

        print("PASS: Alice read the BTC refund")

        # Only now may Alice refund her BLAKE.
        if not await offer(alice_ui, "refund-blake"):
            print("FAIL: Alice's BLAKE refund was not clicked", file=sys.stderr)

            return 1

        if not vs.wait_mempool("blake"):
            return 1

        vb.mine("blake")

        if not await vs.head_sync(alice_ui, "alice"):
            return 1

        if not await vs.action(alice_ui, "sync-settlement"):
            return 1

        if not await vs.wait_state(alice_ui, "BLAKE_REFUNDED"):
            return 1

        print("PASS: Alice's BLAKE refund is confirmed")

        await vh.screenshot(alice_ui.ws, alice_ui, work / "refund-alice.png")
        await vh.screenshot(bob_ui.ws, bob_ui, work / "refund-bob.png")

        print("PASS: Alice BLAKE_REFUNDED, Bob BTC_REFUNDED")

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
    work = Path(tempfile.mkdtemp(prefix="verify-refund."))
    processes = []

    try:
        ports = {}

        for name, expected in vh.HEADS.items():
            process, port = vh.launch(binary, expected["url"], work, name)
            processes.append(process)
            ports[name] = port

        code = asyncio.run(drive(ports, args.budget, work))

        for name in vh.HEADS:
            shot = work / f"refund-{name}.png"
            kept = ROOT / "rig" / f"refund-{name}.png"

            if shot.is_file():
                kept.parent.mkdir(parents=True, exist_ok=True)
                shutil.copyfile(shot, kept)
                print(f"refund {name}: {kept}")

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
