#!/usr/bin/env python3
"""The reverse market direction, end to end, between the two heads.

The maker publishes `btc-for-blake`: the maker is protocol Bob and pays the
Bitcoin leg, so the taker is protocol Alice and is the one who creates the
secret. That reverses who reserves the swap id when the take is accepted, and
it needs a second step on both sides:

  Bob makes   -> Alice takes   -> Bob accepts the take (reserve + match)
  Alice imports the reverse match (creates the secret and her swap)
  Alice publishes the protocol offer -> Bob imports it (accept)
  Alice funds BLAKE, Bob funds BTC, Alice claims BTC, Bob claims BLAKE.

No step is a CLI command: every one is a page control.

Usage: scripts/verify-reverse-market.py [--budget SECONDS] [--keep]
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

        # Bob makes a btc-for-blake offer: he is the maker and protocol Bob.
        await bob_ui.view("market")
        await bob_ui.wait_idle(60)
        await bob_ui.set("market-blake", "0.1")
        await bob_ui.set("market-sats", "25000")
        await bob_ui.set("market-minutes", "120")
        await bob_ui.set("market-direction", "btc-for-blake")

        if not await bob_ui.act("market-publish"):
            print("FAIL: Bob's offer was not published", file=sys.stderr)

            return 1

        if not await bob_ui.wait_idle(180):
            print("FAIL: publishing Bob's offer never finished", file=sys.stderr)

            return 1

        offer_cmd = await first_button(bob_ui, "market-take:")

        if not offer_cmd:
            print("FAIL: Bob's offer never appeared in the book", file=sys.stderr)

            return 1

        offer_id = offer_cmd.split(":", 1)[1]

        print(f"PASS: Bob published the reverse offer {offer_id[:12]}…")

        # Alice takes it.
        await alice_ui.view("market")
        await alice_ui.wait_idle(60)

        if not await market_refresh(alice_ui, "alice"):
            return 1

        take_cmd = await first_button(alice_ui, "market-take:" + offer_id)

        if not take_cmd:
            print("FAIL: Alice's book does not show Bob's offer", file=sys.stderr)

            return 1

        if not await alice_ui.act(take_cmd):
            print("FAIL: Alice's take was not confirmed", file=sys.stderr)

            return 1

        if not await alice_ui.wait_idle(180):
            return 1

        print("PASS: Alice took the reverse offer")

        # Bob accepts the take: in this direction that reserves the swap id and
        # publishes the match, and creates no record on his side.
        if not await market_refresh(bob_ui, "bob"):
            return 1

        takes_cmd = await first_button(bob_ui, "market-takes:" + offer_id)

        if not takes_cmd:
            print("FAIL: Bob has no Takes button for his offer", file=sys.stderr)

            return 1

        if not await bob_ui.click(takes_cmd):
            return 1

        if not await bob_ui.wait_idle(180):
            return 1

        accept_cmd = await first_button(bob_ui, "market-accept-take:")

        if not accept_cmd:
            print(
                "FAIL: Alice's take is not in Bob's take list\n"
                f"  rows: {await vs._panel(bob_ui, 'market-takes-rows')}",
                file=sys.stderr,
            )

            return 1

        if not await bob_ui.act(accept_cmd):
            print("FAIL: accepting the reverse take was not confirmed", file=sys.stderr)

            return 1

        if not await bob_ui.wait_idle(240):
            return 1

        print("PASS: Bob accepted the take and published the match")

        # Alice imports the reverse match: this is where the secret is created.
        if not await market_refresh(alice_ui, "alice", "market-matches"):
            return 1

        match_cmd = await first_button(alice_ui, "market-accept-match:")

        if not match_cmd:
            print(
                "FAIL: Alice has no reverse match to import\n"
                f"  rows: {await vs._panel(alice_ui, 'market-matches-rows')}",
                file=sys.stderr,
            )

            return 1

        if not await alice_ui.act(match_cmd):
            print("FAIL: importing the reverse match was not confirmed", file=sys.stderr)

            return 1

        if not await alice_ui.wait_idle(240):
            return 1

        alice_swap = str(await vb.poll(
            alice_ui.ws, "(document.body.dataset.selectedSwap || '').trim()", 60,
        ) or "")

        if len(alice_swap) != 12:
            print(f"FAIL: Alice imported {alice_swap!r}, not a swap", file=sys.stderr)

            return 1

        print(f"PASS: Alice created the secret for swap {alice_swap}")

        # The taker publishes the protocol offer the maker imports.
        if not await vs.action(alice_ui, "publish-offer"):
            return 1

        # Bob imports the taker's offer and sends his accept.
        if not await market_refresh(bob_ui, "bob", "market-matches"):
            return 1

        offer_cmd = await first_button(bob_ui, "market-accept-reverse-offer:")

        if not offer_cmd:
            print(
                "FAIL: Bob has no offer to import\n"
                f"  rows: {await vs._panel(bob_ui, 'market-matches-rows')}",
                file=sys.stderr,
            )

            return 1

        if not await bob_ui.act(offer_cmd):
            print("FAIL: importing the reverse offer was not confirmed", file=sys.stderr)

            return 1

        if not await bob_ui.wait_idle(240):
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

        if not await vs.wait_state(bob_ui, "OFFERED"):
            return 1

        # From here the roles are the ones the protocol always has: Alice funds
        # BLAKE and claims BTC, Bob funds BTC and claims BLAKE.
        if not await vs.action(alice_ui, "receive-accept"):
            return 1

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

        if not await vs.action(alice_ui, "claim-btc"):
            return 1

        if not vs.wait_mempool("btc"):
            return 1

        vb.mine("btc")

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

        vb.mine("blake")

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

        print("PASS: the reverse market swap completed")

        await vh.screenshot(alice_ui.ws, alice_ui, work / "reverse-alice.png")
        await vh.screenshot(bob_ui.ws, bob_ui, work / "reverse-bob.png")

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
    work = Path(tempfile.mkdtemp(prefix="verify-reverse."))
    processes = []

    try:
        ports = {}

        for name, expected in vh.HEADS.items():
            process, port = vh.launch(binary, expected["url"], work, name)
            processes.append(process)
            ports[name] = port

        code = asyncio.run(drive(ports, args.budget, work))

        for name in vh.HEADS:
            shot = work / f"reverse-{name}.png"
            kept = ROOT / "rig" / f"reverse-{name}.png"

            if shot.is_file():
                kept.parent.mkdir(parents=True, exist_ok=True)
                shutil.copyfile(shot, kept)
                print(f"reverse {name}: {kept}")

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
