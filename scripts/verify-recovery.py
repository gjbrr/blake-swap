#!/usr/bin/env python3
"""Recover a funded swap from a vault backup in a brand-new browser.

Alice and Bob fund both legs, then Alice's browser is replaced by a fresh
profile. The only thing carried across is the vault backup: the seeds, the
identity, the relays and — because the swap record is a sealed vault entry — the
swap itself, including its secret. The new browser imports the file, connects
its head from the sealed seeds, asks for a recovery plan, and finishes the same
swap against the Bob who never moved.

The reload half (the wallet's coin table and scan position surviving a reload)
is scripts/verify-durable.py.

Usage: scripts/verify-recovery.py [--budget SECONDS] [--keep]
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
import time
from pathlib import Path

ROOT = Path(__file__).resolve().parent.parent

spec = importlib.util.spec_from_file_location(
    "verify_swap", ROOT / "scripts" / "verify-swap.py",
)
vs = importlib.util.module_from_spec(spec)
spec.loader.exec_module(vs)

vh = vs.vh
vb = vs.vb

PASSPHRASE = "browser-check-passphrase"


async def export_vault(ui, work: Path) -> Path | None:
    """Export the vault and return the downloaded file."""
    downloads = work / "downloads"
    downloads.mkdir(exist_ok=True)

    behavior = await vb.cdp(
        ui.ws, "Browser.setDownloadBehavior",
        {"behavior": "allow", "downloadPath": str(downloads), "eventsEnabled": True},
        ui.counter,
    )

    if behavior.get("error"):
        print(f"FAIL: the download directory was refused: {behavior['error']}", file=sys.stderr)

        return None

    await ui.view("settings")

    if not await ui.wait_idle(120):
        print("FAIL: the settings view never settled", file=sys.stderr)

        return None

    if not await ui.click_in("settings", "vault-export"):
        print("FAIL: the export control was not found", file=sys.stderr)

        return None

    if not await ui.confirm():
        print("FAIL: the export was not confirmed", file=sys.stderr)

        return None

    if not await ui.wait_command("vault.export"):
        print("FAIL: the export was never sent", file=sys.stderr)

        return None

    if not await ui.wait_idle(120):
        print("FAIL: the export never finished", file=sys.stderr)

        return None

    for _ in range(60):
        found = sorted(downloads.glob("blake-swap-vault-*.json"))

        if found:
            print(f"PASS: Alice's vault exported ({found[0].stat().st_size} bytes)")

            return found[0]

        await asyncio.sleep(0.2)

    print("FAIL: no backup file was downloaded", file=sys.stderr)

    return None


async def import_vault(ui, backup: Path) -> bool:
    """Replace this browser's vault with the backup, through the page's dialog."""
    await ui.view("settings")

    if not await ui.wait_idle(120):
        print("FAIL: the settings view never settled before import", file=sys.stderr)

        return False

    if not await ui.click_in("settings", "vault-import"):
        print("FAIL: the restore control was not found", file=sys.stderr)

        return False

    if not await ui.wait_dialog():
        print("FAIL: the restore dialog did not open", file=sys.stderr)

        return False

    if not await vb.set_file_input(ui, "#import-vault-file", backup):
        return False

    await ui.set("confirm-passphrase", PASSPHRASE)

    if not await ui.click("confirm-ok"):
        print("FAIL: the restore was not confirmed", file=sys.stderr)

        return False

    if not await ui.wait_command("vault.import"):
        print("FAIL: the restore was never sent", file=sys.stderr)

        return False

    if not await ui.wait_idle(180):
        print("FAIL: the restore never finished", file=sys.stderr)

        return False

    if error := await ui.last_error():
        print(f"FAIL: the restore was refused: {error}", file=sys.stderr)

        return False

    if await ui.attr("vaultOpen") == "true":
        print("FAIL: the vault stayed open across a restore", file=sys.stderr)

        return False

    # Unlock the imported vault.
    await ui.set("passphrase", PASSPHRASE)

    if not await vh.click_until(
        ui, "vault-unlock", lambda: ui.wait_attr("vaultOpen", budget=2), 60,
    ):
        print(
            "FAIL: the imported vault did not unlock\n"
            f"  alert: {await ui.panel('alert-text')}",
            file=sys.stderr,
        )

        return False

    if not await ui.wait_idle(180):
        print("FAIL: the imported vault's bootstrap never finished", file=sys.stderr)

        return False

    print("PASS: the new browser restored and unlocked the backup")

    return True


async def connect_from_vault(ui) -> bool:
    """Connect the head with empty fields, so only the vault can supply the seeds."""
    for field in ("head-btc-phrase", "head-blake-phrase", "head-btc-peer", "head-blake-peer"):
        await ui.set(field, "")

    if not await vh.click_until(
        ui, "head-configure",
        lambda: ui.wait_attr("headConfigured", budget=2), 120,
    ):
        print(
            "FAIL: the restored head did not connect\n"
            f"  out: {await ui.panel('head-out')}",
            file=sys.stderr,
        )

        return False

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

    if reached != "true":
        print("FAIL: the restored head cards never filled", file=sys.stderr)

        return False

    print("PASS: the restored head connected from the sealed seeds")

    return True


async def open_swap(ui, swap_id: str) -> bool:
    """Wait for the page to reopen the selected swap, or open it from the list."""
    selected = await vb.poll(
        ui.ws,
        f"document.body.dataset.selectedSwap === {swap_id!r} ? 'true' : ''",
        60,
    )

    if selected == "true":
        return True

    await ui.view("swaps")
    await ui.wait_idle(60)

    listed = await vb.poll(
        ui.ws,
        "(() => {"
        f"  const el = document.querySelector(\"[data-uicmd='open-swap:{swap_id}']\");"
        "  return el ? 'true' : '';"
        "})()",
        30,
    )

    if listed != "true":
        print(
            f"FAIL: the swap {swap_id} is not in the restored list\n"
            f"  swaps: {await ui.panel('swaps')}",
            file=sys.stderr,
        )

        return False

    return await ui.click(f"open-swap:{swap_id}") and await ui.wait_idle(120)


async def drive(ports: dict[str, int], budget: float, work: Path, alice2_port: int) -> int:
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

        # Alice creates the swap and Bob accepts it directly.
        await alice_ui.view("swap")
        await alice_ui.wait_idle(60)
        await alice_ui.set("new-blake", "0.1")
        await alice_ui.set("new-sats", "25000")

        if not await alice_ui.act("engine-new", confirm=False):
            return 1

        if not await alice_ui.wait_idle(240):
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
            return 1

        if not await bob_ui.wait_idle(240):
            return 1

        if not await vs.wait_state(bob_ui, "OFFERED"):
            return 1

        if not await vs.action(alice_ui, "receive-accept"):
            return 1

        # Fund both legs and watch both contracts: the swap is now live and in
        # nobody's favour yet, which is exactly when a lost browser matters.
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

        print("PASS: both legs are funded and watched")

        backup = await export_vault(alice_ui, work)

        if backup is None:
            return 1

        # The replacement browser: a new profile, the same origin, nothing shared
        # with the first one except this file.
        alice2 = await vh.session(alice2_port, budget)
        alice2_ui = alice2[1]

        try:
            if not await alice2_ui.wait_boot(120):
                print("FAIL: the replacement browser never booted", file=sys.stderr)

                return 1

            if not await vb.open_vault(alice2_ui, "head"):
                print("FAIL: the replacement browser could not make a scratch vault", file=sys.stderr)

                return 1

            if not await alice2_ui.wait_idle(120):
                return 1

            if not await import_vault(alice2_ui, backup):
                return 1

            if not await connect_from_vault(alice2_ui):
                return 1

            if not await open_swap(alice2_ui, swap_id):
                print("FAIL: the restored page did not reopen the swap", file=sys.stderr)

                return 1

            if not await vs.wait_state(alice2_ui, "BTC_FUNDED"):
                return 1

            print("PASS: the restored page reopened the swap at BTC_FUNDED")

            # The recovery report must see the contracts in this wallet, not just
            # in the record.
            if not await vs.action(alice2_ui, "watch-htlc"):
                return 1

            # The watch import rewinds the scan to the HTLC's birthday; the sync
            # is what actually reads the block that funded it.
            if not await vs.head_sync(alice2_ui, "alice"):
                return 1

            # The recovery plan is its own control beside the detail view,
            # not one of the swap actions.
            if not await alice2_ui.act("swap-recovery-plan", confirm=False):
                print("FAIL: the Recovery plan control was not found", file=sys.stderr)

                return 1

            if not await alice2_ui.wait_idle(120):
                print("FAIL: the recovery plan never finished", file=sys.stderr)

                return 1

            if error := await vs._attr(alice2_ui, "lastError"):
                print(f"FAIL: the recovery plan was refused: {error}", file=sys.stderr)

                return 1

            plan = await vs._panel(alice2_ui, "swap-recovery-out")

            # The plan must name the restored swap and both HTLC addresses. The
            # "(solvable)" marker is a node-wallet question: the head's wallet
            # has no node wallet names to ask, so the plan leaves it unstated.
            if "btc: bcrt1" not in plan or "blake: bcrt1" not in plan:
                print(
                    "FAIL: the recovery plan does not describe both legs\n"
                    f"{plan}",
                    file=sys.stderr,
                )

                return 1

            if "BTC_FUNDED" not in plan:
                print(f"FAIL: the recovery plan state is not BTC_FUNDED\n{plan}", file=sys.stderr)

                return 1

            # Alice's own refund branch on BLAKE. A head wallet has no node wallet
            # names, so the plan proves this by building and signing the refund and
            # dropping it; "(solvable)" is that proof, not a descriptor guess.
            if "(solvable)" not in plan:
                print(
                    "FAIL: the recovery plan did not prove the refund branch\n"
                    f"{plan}",
                    file=sys.stderr,
                )

                return 1

            print("PASS: the recovery plan describes both HTLCs and proves the refund\n" + plan)

            # Finish the same swap from the replacement browser.
            if not await vs.action(alice2_ui, "claim-btc"):
                return 1

            if not vs.wait_mempool("btc"):
                return 1

            vb.mine("btc")

            if not await vs.head_sync(alice2_ui, "alice"):
                return 1

            if not await vs.head_sync(bob_ui, "bob"):
                return 1

            if not await vs.action(alice2_ui, "sync-settlement"):
                return 1

            if not await vs.wait_state(alice2_ui, "BTC_CLAIMED"):
                return 1

            if not await vs.action(alice2_ui, "publish-btc-claimed"):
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

            if not await vs.head_sync(alice2_ui, "alice"):
                return 1

            if not await vs.action(alice2_ui, "receive-blake-claimed"):
                return 1

            if not await vs.action(alice2_ui, "complete"):
                return 1

            if not await vs.wait_state(alice2_ui, "COMPLETE"):
                return 1

            print("PASS: the swap completed from the restored browser")

            await vh.screenshot(alice2_ui.ws, alice2_ui, work / "recovery-alice.png")

            return 0
        finally:
            await alice2[0].close()
    finally:
        for _, (ws, _) in sessions.items():
            await ws.close()


def main() -> int:
    parser = argparse.ArgumentParser()
    parser.add_argument("--budget", type=float, default=300.0)
    parser.add_argument("--keep", action="store_true")
    args = parser.parse_args()

    binary = vh.browser()
    work = Path(tempfile.mkdtemp(prefix="verify-recovery."))
    processes = []

    try:
        ports = {}

        for name, expected in vh.HEADS.items():
            process, port = vh.launch(binary, expected["url"], work, name)
            processes.append(process)
            ports[name] = port

        # A third browser, a third profile: the replacement Alice.
        replacement, replacement_port = vh.launch(
            binary, vh.HEADS["alice"]["url"], work, "alice-replacement",
        )
        processes.append(replacement)

        code = asyncio.run(drive(ports, args.budget, work, replacement_port))

        shot = work / "recovery-alice.png"
        kept = ROOT / "rig" / "recovery-alice.png"

        if shot.is_file():
            kept.parent.mkdir(parents=True, exist_ok=True)
            shutil.copyfile(shot, kept)
            print(f"recovery: {kept}")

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
