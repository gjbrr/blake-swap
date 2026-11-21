#!/usr/bin/env python3
"""Kill one rendezvous relay in the middle of a swap and finish the swap anyway.

Both heads dial their gateway through two independent relays. This script funds
a swap, kills the relay both heads connected to first (port 7777), and then
drives the claims and announcements that remain. If the swap completes, the
second relay carried it: the chain tunnel failed over and the coordination
messages still reached the other side.

The relay is restarted at the end. The gateway is not: it keeps listening on the
relay that survived, which is the state a real deployment is in after losing one
of its relays.

Usage: scripts/verify-relay-failure.py [--budget SECONDS] [--relay PORT] [--keep]
Exit:  0 pass, 1 fail, 77 skipped (no browser).
"""

from __future__ import annotations

import argparse
import asyncio
import importlib.util
import os
import re
import shutil
import signal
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

RELAY = vs.RELAY


def relay_pid(port: int) -> int:
    """Find the process listening on one relay port."""
    listing = subprocess.run(
        ["ss", "-ltnp", f"sport = :{port}"], capture_output=True, text=True, timeout=30,
    ).stdout

    match = re.search(r"pid=(\d+)", listing)

    return int(match.group(1)) if match else 0


def port_open(port: int) -> bool:
    listing = subprocess.run(
        ["ss", "-ltn", f"sport = :{port}"], capture_output=True, text=True, timeout=30,
    ).stdout

    return bool(re.search(rf":{port}\b", listing))


def kill_relay(port: int) -> bool:
    pid = relay_pid(port)

    if pid == 0:
        print(f"FAIL: no relay is listening on {port}", file=sys.stderr)

        return False

    os.kill(pid, signal.SIGTERM)

    for _ in range(100):
        if not port_open(port):
            print(f"PASS: relay on {port} killed (pid {pid})")

            return True

        time.sleep(0.1)

    print(f"FAIL: the relay on {port} did not stop", file=sys.stderr)

    return False


def start_relay(port: int) -> bool:
    """Start the missing relay again, reusing the running gateways."""
    completed = subprocess.run(
        [str(ROOT / "scripts" / "nostrino-two-head")],
        capture_output=True, text=True, timeout=300,
    )

    if completed.returncode != 0:
        print(
            f"FAIL: the relay rig did not start\n{completed.stdout}\n{completed.stderr}",
            file=sys.stderr,
        )

        return False

    for _ in range(100):
        if port_open(port):
            print(f"PASS: relay on {port} is listening again")

            return True

        time.sleep(0.1)

    print(f"FAIL: relay {port} did not come back", file=sys.stderr)

    return False


async def drive(ports: dict[str, int], budget: float, work: Path, relay_port: int) -> int:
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

        # Both legs funded, before the failure. Everything after this point has
        # to cross the relay that is about to disappear.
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

        print("PASS: both legs funded; the swap is live")

        if not kill_relay(relay_port):
            return 1

        # The claim and everything after it now has one relay left.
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

        print("PASS: the swap completed with one relay down")

        if not start_relay(relay_port):
            return 1

        await vh.screenshot(alice_ui.ws, alice_ui, work / "relay-alice.png")
        await vh.screenshot(bob_ui.ws, bob_ui, work / "relay-bob.png")

        return 0
    finally:
        for _, (ws, _) in sessions.items():
            await ws.close()


def main() -> int:
    parser = argparse.ArgumentParser()
    parser.add_argument("--budget", type=float, default=300.0)
    parser.add_argument("--relay", type=int, default=7777)
    parser.add_argument("--keep", action="store_true")
    args = parser.parse_args()

    binary = vh.browser()
    work = Path(tempfile.mkdtemp(prefix="verify-relay."))
    processes = []

    try:
        ports = {}

        for name, expected in vh.HEADS.items():
            process, port = vh.launch(binary, expected["url"], work, name)
            processes.append(process)
            ports[name] = port

        code = asyncio.run(drive(ports, args.budget, work, args.relay))

        for name in vh.HEADS:
            shot = work / f"relay-{name}.png"
            kept = ROOT / "rig" / f"relay-{name}.png"

            if shot.is_file():
                kept.parent.mkdir(parents=True, exist_ok=True)
                shutil.copyfile(shot, kept)
                print(f"relay {name}: {kept}")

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
