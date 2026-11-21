#!/usr/bin/env python3
"""Prove the head keeps its coins, not just its seed, across a reload.

The wallet's own state — the derived addresses, the scan position and the coin
table — is written to IndexedDB behind the wallet. A reload must find it: the
same balance, without rescanning from a new birthday and without the funding
being invisible.

Usage: scripts/verify-durable.py [--budget SECONDS] [--keep]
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
from decimal import Decimal
from pathlib import Path

ROOT = Path(__file__).resolve().parent.parent

spec = importlib.util.spec_from_file_location(
    "verify_heads", ROOT / "scripts" / "verify-heads.py",
)
vh = importlib.util.module_from_spec(spec)
spec.loader.exec_module(vh)

vb = vh.vb

PASSPHRASE = "browser-check-passphrase"
NAME = "alice"


async def wait_cards(ui) -> bool:
    """Wait for the two head cards, and only those."""
    reached = await vb.poll(
        ui.ws,
        "(() => {"
        "  const cards = [...document.querySelectorAll('#wallet-cards .wallet-card')];"
        "  if (cards.length !== 2) return '';"
        "  const labels = cards.map(c => ((c.querySelector('h3') || {}).innerText || '').trim()).sort().join('|');"
        "  return labels === 'BLAKE|BTC' ? 'true' : '';"
        "})()",
        ui.budget,
    )

    return reached == "true"


async def balances(ui) -> dict[str, Decimal]:
    got = await vh.cards(ui)

    return {
        card["label"].strip().upper(): Decimal(card["facts"].get("balance", "0") or "0")
        for card in got
    }


async def drive(port: int, budget: float, work: Path) -> int:
    ws, ui = await vh.session(port, budget)

    try:
        first = await vh.bring_up(ui, NAME, vh.HEADS[NAME], work / "durable-before.png")

        if not first:
            return 1

        # Fund the head from its own side of each node, then make both heads'
        # history real with a block.
        vb.node_cli("btc", "sendtoaddress", vh.HEADS[NAME]["btc"], "0.01", wallet="alice")
        vb.node_cli("blake", "sendtoaddress", vh.HEADS[NAME]["blake"], "1", wallet="alice")

        vb.mine("btc")
        vb.mine("blake")

        if not await vh.refresh(ui, NAME, first):
            return 1

        funded = await balances(ui)

        print(f"PASS: funded and synced ({funded})")

        # The flusher batches, so give the wallet a moment to write its last
        # window before the tab goes away. A swap command does not rely on
        # this: its record is written synchronously by the engine's store.
        await asyncio.sleep(3)

        origin = await ui.js("performance.timeOrigin")

        await ui.js("location.reload(); 'reloading'")

        if await vb.poll(ui.ws, f"performance.timeOrigin !== {origin!r} ? 'true' : ''", 60) != "true":
            print("FAIL: the page did not reload", file=sys.stderr)

            return 1

        if not await ui.wait_boot(120):
            print("FAIL: the page did not boot after reload", file=sys.stderr)

            return 1

        await ui.set("passphrase", PASSPHRASE)

        if not await vh.click_until(
            ui, "vault-unlock", lambda: ui.wait_attr("vaultOpen", budget=2), 60,
        ):
            print("FAIL: the vault never opened after reload", file=sys.stderr)

            return 1

        if not await ui.wait_idle(120):
            print("FAIL: the post-unlock queue never drained", file=sys.stderr)

            return 1

        if not await vh.click_until(
            ui, "head-configure",
            lambda: ui.wait_attr("headConfigured", budget=2), 60,
        ):
            print(
                "FAIL: the head did not come back\n"
                f"  out: {await ui.panel('head-out')}",
                file=sys.stderr,
            )

            return 1

        if not await wait_cards(ui):
            print("FAIL: the head cards never filled after reload", file=sys.stderr)

            return 1

        after = await balances(ui)

        print(f"PASS: balances after reload {after}")

        for label in ("BTC", "BLAKE"):
            if after.get(label) != funded.get(label):
                print(
                    f"FAIL: {label} balance {after.get(label)} != {funded.get(label)} "
                    "— the wallet's coin table did not survive",
                    file=sys.stderr,
                )

                return 1

        print("PASS: the coins came back from IndexedDB")

        return 0
    finally:
        await ws.close()


def main() -> int:
    parser = argparse.ArgumentParser()
    parser.add_argument("--budget", type=float, default=300.0)
    parser.add_argument("--keep", action="store_true")
    args = parser.parse_args()

    binary = vh.browser()
    work = Path(tempfile.mkdtemp(prefix="verify-durable."))
    process = None

    try:
        process, port = vh.launch(binary, vh.HEADS[NAME]["url"], work, NAME)

        return asyncio.run(drive(port, args.budget, work))
    finally:
        if process is not None:
            process.terminate()

            try:
                process.wait(timeout=10)
            except subprocess.TimeoutExpired:
                process.kill()

        if not args.keep:
            shutil.rmtree(work, ignore_errors=True)


if __name__ == "__main__":
    raise SystemExit(main())
