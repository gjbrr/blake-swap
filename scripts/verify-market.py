#!/usr/bin/env python3
"""Make and take a swap through the market, entirely from the two pages.

Alice publishes an offer, Bob takes it, Alice accepts the take (which creates
the swap and publishes the ordinary offer plus the market match), and Bob
imports the match as the taker. From there it is the same swap the direct
handshake proves: both legs funded, the BTC claim revealed, and the BLAKE claim
completing it.

The two heads already hold their coins; the only outside help is mining and the
initial funding of the four head addresses.

Usage: scripts/verify-market.py [--budget SECONDS] [--keep]
Exit:  0 pass, 1 fail, 77 skipped (no browser).
"""

from __future__ import annotations

import argparse
import asyncio
import importlib.util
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


async def first_button(ui, prefix: str, budget: float = 60) -> str:
    """Wait for one data-driven control and return its full uicmd."""
    reached = await vb.poll(
        ui.ws,
        "(() => {"
        f"  const el = document.querySelector(\"[data-uicmd^='{prefix}']\");"
        "  return el ? el.getAttribute('data-uicmd') : '';"
        "})()",
        budget,
    )

    return str(reached or "")


async def market_refresh(ui, name: str, control: str = "market-list") -> bool:
    if not await ui.click(control):
        print(f"FAIL: {name}: {control} was not found", file=sys.stderr)

        return False

    if not await ui.wait_idle(120):
        print(f"FAIL: {name}: {control} never finished", file=sys.stderr)

        return False

    if error := await vs._attr(ui, "lastError"):
        print(f"FAIL: {name}: {control} was refused: {error}", file=sys.stderr)

        return False

    return True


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

        # Alice makes the offer.
        await alice_ui.view("market")
        await alice_ui.wait_idle(60)
        await alice_ui.set("market-blake", "0.1")
        await alice_ui.set("market-sats", "25000")
        await alice_ui.set("market-minutes", "120")
        await alice_ui.set("market-direction", "blake-for-btc")

        if not await alice_ui.act("market-publish"):
            print("FAIL: the offer was not published", file=sys.stderr)

            return 1

        if not await alice_ui.wait_idle(180):
            print("FAIL: publishing the offer never finished", file=sys.stderr)

            return 1

        offer_cmd = await first_button(alice_ui, "market-take:")

        if not offer_cmd:
            print(
                "FAIL: the offer never appeared in the book\n"
                f"  market: {await vs._panel(alice_ui, 'market')}",
                file=sys.stderr,
            )

            return 1

        offer_id = offer_cmd.split(":", 1)[1]

        print(f"PASS: Alice published offer {offer_id[:12]}…")

        # Bob takes it.
        await bob_ui.view("market")
        await bob_ui.wait_idle(60)

        if not await market_refresh(bob_ui, "bob"):
            return 1

        take_cmd = await first_button(bob_ui, "market-take:" + offer_id)

        if not take_cmd:
            print("FAIL: Bob's book does not show Alice's offer", file=sys.stderr)

            return 1

        if not await bob_ui.act(take_cmd):
            print("FAIL: Bob's take was not confirmed", file=sys.stderr)

            return 1

        if not await bob_ui.wait_idle(180):
            print("FAIL: Bob's take never finished", file=sys.stderr)

            return 1

        print("PASS: Bob took the offer")

        # Alice reads the takes on her offer and accepts Bob's.
        if not await market_refresh(alice_ui, "alice"):
            return 1

        takes_cmd = await first_button(alice_ui, "market-takes:" + offer_id)

        if not takes_cmd:
            print("FAIL: Alice has no Takes button for her offer", file=sys.stderr)

            return 1

        # Reading the takes is a plain command: it has no dialog to confirm.
        if not await alice_ui.click(takes_cmd):
            print("FAIL: the Takes control was not found", file=sys.stderr)

            return 1

        if not await alice_ui.wait_idle(180):
            print("FAIL: reading the takes never finished", file=sys.stderr)

            return 1

        accept_cmd = await first_button(alice_ui, "market-accept-take:")

        if not accept_cmd:
            print(
                "FAIL: Bob's take is not in Alice's take list\n"
                f"  rows: {await vs._panel(alice_ui, 'market-takes-rows')}",
                file=sys.stderr,
            )

            return 1

        if not await alice_ui.act(accept_cmd):
            print("FAIL: accepting the take was not confirmed", file=sys.stderr)

            return 1

        if not await alice_ui.wait_idle(240):
            print("FAIL: accepting the take never finished", file=sys.stderr)

            return 1

        alice_swap = str(await vb.poll(
            alice_ui.ws, "(document.body.dataset.selectedSwap || '').trim()", 60,
        ) or "")

        if len(alice_swap) != 12:
            print(
                f"FAIL: accepting the take selected {alice_swap!r}, not a swap\n"
                f"  out: {await vs._panel(alice_ui, 'swap-action-out')}",
                file=sys.stderr,
            )

            return 1

        print(f"PASS: Alice accepted the take as swap {alice_swap}")

        # Bob imports the match, which accepts the published offer as the taker.
        if not await market_refresh(bob_ui, "bob", "market-matches"):
            return 1

        match_cmd = await first_button(bob_ui, "market-accept-match:")

        if not match_cmd:
            print(
                "FAIL: Bob has no match to import\n"
                f"  rows: {await vs._panel(bob_ui, 'market-matches-rows')}",
                file=sys.stderr,
            )

            return 1

        if not await bob_ui.act(match_cmd):
            print("FAIL: importing the match was not confirmed", file=sys.stderr)

            return 1

        if not await bob_ui.wait_idle(240):
            print("FAIL: importing the match never finished", file=sys.stderr)

            return 1

        bob_swap = str(await vb.poll(
            bob_ui.ws, "(document.body.dataset.selectedSwap || '').trim()", 60,
        ) or "")

        if bob_swap != alice_swap:
            print(f"FAIL: Bob imported {bob_swap!r}, Alice created {alice_swap!r}", file=sys.stderr)

            return 1

        print(f"PASS: Bob imported the same swap {bob_swap}")

        await alice_ui.view("swap")
        await bob_ui.view("swap")
        await alice_ui.wait_idle(60)
        await bob_ui.wait_idle(60)

        # From here the swap is the direct-handshake swap: Alice reads Bob's
        # acceptance and funds BLAKE.
        if not await vs.action(alice_ui, "receive-accept"):
            return 1

        if not await vs.action(alice_ui, "fund-blake"):
            return 1

        if not vs.wait_mempool("blake"):
            return 1

        vs.mine("blake")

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

        vs.mine("btc")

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

        if not await vs.action(alice_ui, "claim-btc"):
            return 1

        if not vs.wait_mempool("btc"):
            return 1

        vs.mine("btc")

        if not await vs.head_sync(alice_ui, "alice"):
            return 1

        if not await vs.head_sync(bob_ui, "bob"):
            return 1

        if not await vs.action(alice_ui, "sync-settlement"):
            return 1

        if not await vs.wait_state(alice_ui, "BTC_CLAIMED"):
            return 1

        if not await vs.action(alice_ui, "publish-btc-claimed"):
            return 1

        if not await vs.action(bob_ui, "receive-btc-claimed"):
            return 1

        if not await vs.action(bob_ui, "extract-secret"):
            return 1

        if not await vs.head_sync(bob_ui, "bob"):
            return 1

        if not await vs.action(bob_ui, "claim-blake"):
            return 1

        if not vs.wait_mempool("blake"):
            return 1

        vs.mine("blake")

        if not await vs.head_sync(bob_ui, "bob"):
            return 1

        if not await vs.action(bob_ui, "sync-settlement"):
            return 1

        if not await vs.wait_state(bob_ui, "BLAKE_CLAIMED"):
            return 1

        if not await vs.action(bob_ui, "publish-blake-claimed"):
            return 1

        if not await vs.head_sync(alice_ui, "alice"):
            return 1

        if not await vs.action(alice_ui, "receive-blake-claimed"):
            return 1

        if not await vs.action(alice_ui, "complete"):
            return 1

        if not await vs.wait_state(alice_ui, "COMPLETE"):
            return 1

        print("PASS: the market-made swap completed")

        await vh.screenshot(alice_ui.ws, alice_ui, work / "market-alice.png")
        await vh.screenshot(bob_ui.ws, bob_ui, work / "market-bob.png")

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
    work = Path(tempfile.mkdtemp(prefix="verify-market."))
    processes = []

    try:
        ports = {}

        for name, expected in vh.HEADS.items():
            process, port = vh.launch(binary, expected["url"], work, name)
            processes.append(process)
            ports[name] = port

        code = asyncio.run(drive(ports, args.budget, work))

        for name in vh.HEADS:
            shot = work / f"market-{name}.png"
            kept = ROOT / "rig" / f"market-{name}.png"

            if shot.is_file():
                kept.parent.mkdir(parents=True, exist_ok=True)
                shutil.copyfile(shot, kept)
                print(f"market {name}: {kept}")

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
