#!/usr/bin/env python3
"""Prove the head's seeds survive a page reload in the sealed vault.

The head config the dev server injects is cleared from the fields after a load;
the test then reloads, unlocks the vault, leaves the seed and gateway fields
empty, and presses Connect head. The worker reads the sealed copy and derives
the same wallet address.

The wallet's coin table is still in memory, so this checks the seed, not the
coins: the address must come back, the balance is allowed to be zero.

Usage: scripts/verify-persist.py [--budget SECONDS] [--keep]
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
    "verify_heads", ROOT / "scripts" / "verify-heads.py",
)
vh = importlib.util.module_from_spec(spec)
spec.loader.exec_module(vh)

vb = vh.vb

PASSPHRASE = "browser-check-passphrase"


async def configure_head(ui, name: str) -> bool:
    await ui.view("setup")
    await ui.set("relays", vh.RELAY)

    if not await vh.click_until(
        ui, "market-set-relays",
        lambda: ui.wait_panel("market-relays-out", "relays set", 2), 60,
    ):
        print(f"FAIL: {name}: the relay was not set", file=sys.stderr)

        return False

    if not await vh.click_until(
        ui, "head-configure",
        lambda: ui.wait_attr("headConfigured", budget=2), 60,
    ):
        print(
            f"FAIL: {name}: the head was not configured\n"
            f"  out: {await ui.js('document.getElementById(\"head-out\").innerText')}",
            file=sys.stderr,
        )

        return False

    return True


async def wait_cards(ui) -> bool:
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


async def address_of(ui, label: str) -> str:
    for card in await vh.cards(ui):
        if card["label"].strip().upper() == label:
            return card["facts"].get("address", "")

    return ""


async def drive(port: int, budget: float) -> int:
    ws, ui = await vh.session(port, budget)

    try:
        if not await ui.wait_boot(120):
            return 1

        if not await vb.open_vault(ui, "head"):
            print("FAIL: the vault was not created", file=sys.stderr)

            return 1

        if not await configure_head(ui, "first"):
            return 1

        if not await wait_cards(ui):
            print("FAIL: the head cards never filled", file=sys.stderr)

            return 1

        before = await address_of(ui, "BTC")

        if len(before) < 10:
            print(f"FAIL: no BTC address before reload ({before!r})", file=sys.stderr)

            return 1

        print(f"PASS: head connected at {before}")

        origin = await ui.js("performance.timeOrigin")

        await ui.js("location.reload(); 'reloading'")

        # helloVerified is still true in the old execution context for a moment,
        # so the reload is confirmed by the document's time origin changing
        # before the boot flags are trusted again.
        reloaded = await vb.poll(
            ui.ws,
            f"performance.timeOrigin !== {origin!r} ? 'true' : ''",
            60,
        )

        if reloaded != "true":
            print("FAIL: the page did not reload", file=sys.stderr)

            return 1

        if not await ui.wait_boot(120):
            print("FAIL: the page did not boot after reload", file=sys.stderr)

            return 1

        await ui.set("passphrase", PASSPHRASE)

        if not await vh.click_until(
            ui, "vault-unlock",
            lambda: ui.wait_attr("vaultOpen", budget=2), 60,
        ):
            print(
                "FAIL: the vault never opened after reload\n"
                f"  error: {await ui.attr('lastError')!r}\n"
                f"  alert: {await ui.js('document.getElementById(\'alert-text\').innerText')!r}\n"
                f"  log:   {await ui.attr('commandLog')!r}\n"
                f"  state: {await ui.attr('view')!r}",
                file=sys.stderr,
            )

            return 1

        if not await ui.wait_idle(120):
            print("FAIL: the post-unlock queue never drained", file=sys.stderr)

            return 1

        # Empty every head field: the loaded fixture is not allowed to be the
        # reason the head comes back.
        for field in ("head-btc-phrase", "head-blake-phrase", "head-btc-peer", "head-blake-peer"):
            await ui.set(field, "")

        if not await vh.click_until(
            ui, "head-configure",
            lambda: ui.wait_attr("headConfigured", budget=2), 60,
        ):
            print(
                f"FAIL: the head did not come back from the vault\n"
                f"  out: {await ui.js('document.getElementById(\"head-out\").innerText')}\n"
                f"  alert: {await ui.js('document.getElementById(\"alert-text\").innerText')}",
                file=sys.stderr,
            )

            return 1

        if not await wait_cards(ui):
            print("FAIL: the head cards never filled after reload", file=sys.stderr)

            return 1

        after = await address_of(ui, "BTC")

        if after != before:
            print(f"FAIL: address changed across reload: {before} -> {after}", file=sys.stderr)

            return 1

        print(f"PASS: the same seed came back from the vault ({after})")

        return 0
    finally:
        await ws.close()


def main() -> int:
    parser = argparse.ArgumentParser()
    parser.add_argument("--budget", type=float, default=300.0)
    parser.add_argument("--keep", action="store_true")
    args = parser.parse_args()

    binary = vh.browser()
    work = Path(tempfile.mkdtemp(prefix="verify-persist."))
    process = None

    try:
        process, port = vh.launch(binary, vh.HEADS["alice"]["url"], work, "alice")

        return asyncio.run(drive(port, args.budget))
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
