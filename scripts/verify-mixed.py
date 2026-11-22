#!/usr/bin/env python3
"""One swap with the CLI on one side and the browser UI on the other.

Every other end-to-end proof keeps both participants on the same kind of client:
`verify-market.py` drives two pages, `cli-flow market` drives two CLI
participants. Neither can see an interoperability bug in the other's half — a
message the browser signs differently, a match id the CLI parses differently, an
announcement one side refuses.

So this check mixes them:

  CLI Alice (maker)  -> publishes `blake-for-btc`
  Browser Bob (taker) -> takes it on the page, imports the match on the page
  CLI Alice -> accept, fund BLAKE, claim BTC
  Browser Bob -> fund BTC, claim BLAKE, complete... from Alice's side.

The CLI has node wallets; the browser has a locally derived head. They meet only
at the relay (the two rendezvous relays the two-head rig runs) and at the regtest
chains, which is exactly the seam a product has to cross.

Only mining is done from outside: neither participant mines its own chain.

Usage: scripts/verify-mixed.py [--budget SECONDS] [--keep]
Exit:  0 pass, 1 fail, 77 skipped (no browser or origins).
"""

from __future__ import annotations

import argparse
import asyncio
import importlib.util
import json
import os
import re
import shutil
import subprocess
import sys
import tempfile
import time
import urllib.request
from pathlib import Path

ROOT = Path(__file__).resolve().parent.parent

spec = importlib.util.spec_from_file_location(
    "verify_heads", ROOT / "scripts" / "verify-heads.py",
)
vh = importlib.util.module_from_spec(spec)
spec.loader.exec_module(vh)

spec = importlib.util.spec_from_file_location(
    "verify_swap", ROOT / "scripts" / "verify-swap.py",
)
vs = importlib.util.module_from_spec(spec)
spec.loader.exec_module(vs)

vb = vh.vb

RELAY = vh.RELAY
BOB_URL = vh.HEADS["bob"]["url"]

# The CLI Alice's node wallets. The taker is the browser's head, so only Alice's
# side has named node wallets.
SIDE = "alice"


# ---------------------------------------------------------------------------------
# the CLI counterparty
# ---------------------------------------------------------------------------------


def cli_env(work: Path, relay: str) -> dict[str, str]:
    """The environment the CLI maker needs to reach the rig and the relays."""
    rig = vb.rig_config()

    if not rig:
        raise RuntimeError("the rig is not running")

    environment = dict(os.environ)
    environment.update(
        {
            "BLAKE_SWAP_STATE_DIR": str(work / "cli-state"),
            "BLAKE_SWAP_MESSAGE_DIR": str(work / "messages"),
            "BLAKE_SWAP_ROLE": SIDE,
            "BLAKE_SWAP_TRANSPORT": "nostr",
            "BLAKE_SWAP_PARTICIPANT_KEY_FILE": str(work / "cli.key"),
            "BLAKE_SWAP_NOSTR_RELAYS": ",".join(relay.split()),
            "BLAKE_SWAP_BTC_DATADIR": rig["btc_datadir"],
            "BLAKE_SWAP_BLAKE_DATADIR": rig["blake_datadir"],
            "BLAKE_SWAP_BTC_CLI": rig["btc_cli"],
            "BLAKE_SWAP_BLAKE_CLI": rig["blake_cli"],
            "BLAKE_SWAP_BTC_WALLET": SIDE,
            "BLAKE_SWAP_BLAKE_WALLET": SIDE,
            # The script mines, so a command that broadcasts cannot also mine a
            # block behind the other participant's back.
            "BLAKE_SWAP_AUTO_MINE": "0",
            "BLAKE_SWAP_TEST_MODE": "1",
            # A watch-only descriptor import rescans the whole regtest chain on
            # every funding. It is not what this check is about.
            "BLAKE_SWAP_SKIP_WATCH_ONLY": "1",
        }
    )

    return environment


def cli(work: Path, relay: str, *args: str, timeout: float = 240):
    """Run one CLI command and return (exit code, output)."""
    completed = subprocess.run(
        [str(vb.cli_binary())] + list(args),
        cwd=ROOT,
        env=cli_env(work, relay),
        capture_output=True,
        text=True,
        timeout=timeout,
    )

    return completed.returncode, (completed.stdout or "") + (completed.stderr or "")


def cli_ok(work: Path, relay: str, *args: str, timeout: float = 240) -> str:
    code, output = cli(work, relay, *args, timeout=timeout)

    if code != 0:
        raise RuntimeError(f"CLI {' '.join(args[:2])} failed:\n{output[-3000:]}")

    return output


def cli_retry(work: Path, relay: str, *args: str, budget: float = 90,
              timeout: float = 240) -> str:
    """Run a command that reads the relay until it succeeds or the budget ends.

    A relay read is eventually consistent: the browser's take is published before
    the CLI is asked for it, but not necessarily indexed by both relays yet. The
    command itself is read-only, so repeating it is safe; a failure that persists
    is printed with the last output.
    """
    deadline = time.time() + budget
    last = ""

    while time.time() < deadline:
        code, output = cli(work, relay, *args, timeout=timeout)

        if code == 0:
            return output

        last = output
        time.sleep(3)

    raise RuntimeError(f"CLI {' '.join(args[:2])} never succeeded:\n{last[-3000:]}")


def cli_state(work: Path, relay: str, swap_id: str) -> str:
    """The CLI's own record state, as `show` prints it."""
    code, output = cli(work, relay, "show", swap_id)

    if code != 0:
        return ""

    return field(output, "state")


def cli_wait_state(work: Path, relay: str, swap_id: str, want: str,
                   sync: str, budget: float = 120) -> None:
    """Mine-confirmation poll: sync the CLI's chain view until its state moves.

    A broadcast is not a confirmation. With auto-mining off the CLI leaves the
    swap in its pending state until a sync reads the confirmed transaction, and
    the announce command refuses anything else — which is the right refusal.
    """
    deadline = time.time() + budget
    last = ""

    while time.time() < deadline:
        code, output = cli(work, relay, sync, swap_id)

        if code != 0:
            last = output
        else:
            got = cli_state(work, relay, swap_id)

            if got == want:
                return

            last = f"state {got!r}"

        time.sleep(2)

    raise RuntimeError(f"CLI state never became {want}: {last[-2000:]}")


def take_ids(output: str) -> list[str]:
    """The take ids from `market-takes --json`, whose read report precedes the JSON."""
    start = output.find("{")

    if start < 0:
        return []

    try:
        parsed = json.loads(output[start:])
    except ValueError:
        return []

    return [
        entry["event_id"]
        for entry in parsed.get("takes", [])
        if entry.get("event_id")
    ]


def field(text: str, label: str) -> str:
    """Read one `label: value` line from a CLI block."""
    match = re.search(rf"(?m)^\s*{re.escape(label)}:\s*(\S+)\s*$", text)

    return match.group(1) if match else ""


def ensure_funds(work: Path) -> None:
    """The CLI maker's node wallets, and the browser taker's head addresses."""
    for chain in ("btc", "blake"):
        vb.ensure_wallet(chain, "alice", False)

    # Alice's node wallets are the rig's long-lived ones. Refill only when they
    # are empty so a shared rig does not grow a new chain of 101 blocks per run.
    for chain in ("btc", "blake"):
        balance = float(vb.node_cli(chain, "getbalance", wallet="alice") or 0)

        if balance >= 1:
            continue

        if chain == "btc":
            address = vb.node_cli("btc", "getnewaddress", wallet="alice")
            vb.node_cli("btc", "generatetoaddress", "101", address)
        else:
            vb.ensure_wallet("blake", "rig", False)
            address = vb.node_cli("blake", "getnewaddress", wallet="alice")
            vb.node_cli("blake", "sendtoaddress", address, "50", wallet="rig")
            vb.mine("blake")

    # The browser taker's coins: each head address is funded from the node
    # wallet, exactly as the two-head demo's operator funds them.
    for chain in ("btc", "blake"):
        vb.node_cli(
            chain, "sendtoaddress", vh.HEADS["bob"][chain],
            "0.01" if chain == "btc" else "1", wallet="alice",
        )

    vb.mine("btc")
    vb.mine("blake")


# ---------------------------------------------------------------------------------
# the page side
# ---------------------------------------------------------------------------------


async def market_refresh(ui, name: str, control: str = "market-list") -> bool:
    if not await ui.click(control):
        print(f"FAIL: {name}: {control} was not found", file=sys.stderr)

        return False

    if not await ui.wait_idle(180):
        print(f"FAIL: {name}: {control} never finished", file=sys.stderr)

        return False

    if error := await vs._attr(ui, "lastError"):
        print(f"FAIL: {name}: {control} was refused: {error}", file=sys.stderr)

        return False

    return True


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


async def bob_swap_state(ui, want: str, budget: float = 120) -> bool:
    return await vs.wait_state(ui, want, budget)


async def drive(port: int, budget: float, work: Path) -> int:
    ws, bob = await vh.session(port, budget)

    try:
        bob_pub = await vs.bring_up(bob, "bob", vs.BOB_SECRET)

        if not bob_pub:
            return 1

        await bob.view("setup")
        await bob.wait_idle(30)

        ensure_funds(work)

        if not await vs.head_sync(bob, "bob"):
            return 1

        print("PASS: the browser taker holds coins on both chains")

        # ------------------------------------------------------------ offer ---
        published = cli_ok(
            work, RELAY, "publish-market-offer",
            "--blake", "0.1", "--sats", "25000", "--minutes", "120",
        )
        offer_id = field(published, "offer id")

        if len(offer_id) != 64:
            print(f"FAIL: the CLI published no offer id:\n{published}", file=sys.stderr)

            return 1

        print(f"PASS: CLI Alice published offer {offer_id[:12]}…")

        # ------------------------------------------------------------- take ---
        await bob.view("market")
        await bob.wait_idle(60)

        take_cmd = ""

        for _ in range(10):
            if not await market_refresh(bob, "bob"):
                return 1

            take_cmd = await first_button(bob, "market-take:" + offer_id, 20)

            if take_cmd:
                break

        if not take_cmd:
            print(
                "FAIL: the browser book does not show the CLI's offer\n"
                f"  market: {await vs._panel(bob, 'market')}",
                file=sys.stderr,
            )

            return 1

        if not await bob.act(take_cmd):
            print("FAIL: the take was not confirmed", file=sys.stderr)

            return 1

        if not await bob.wait_idle(240):
            print("FAIL: the take never finished", file=sys.stderr)

            return 1

        print("PASS: the browser took the CLI's offer")

        # ------------------------------------------------------------ match ---
        takes = cli_retry(work, RELAY, "market-takes", offer_id, "--json")
        listed = take_ids(takes)

        # A read that succeeded can still be empty: the take is published but not
        # indexed by both relays yet. Poll until it appears, then accept it.
        deadline = time.time() + 90

        while not listed and time.time() < deadline:
            time.sleep(3)
            listed = take_ids(cli_ok(work, RELAY, "market-takes", offer_id, "--json"))

        if not listed:
            print(f"FAIL: the CLI lists no take:\n{takes[-3000:]}", file=sys.stderr)

            return 1

        take_id = listed[0]

        print(f"PASS: CLI Alice sees the take {take_id[:12]}…")

        accepted = cli_ok(work, RELAY, "accept-market-take", take_id)
        swap_id = field(accepted, "swap id")

        if len(swap_id) != 12:
            print(f"FAIL: no swap id from accept-market-take:\n{accepted}", file=sys.stderr)

            return 1

        print(f"PASS: CLI Alice accepted the take as swap {swap_id}")

        # ---------------------------------------------------------- import ---
        imported = False

        for _ in range(10):
            if not await market_refresh(bob, "bob", "market-matches"):
                return 1

            match_cmd = await first_button(bob, "market-accept-match:", 20)

            if match_cmd:
                imported = await bob.act(match_cmd)

                break

        if not imported or not await bob.wait_idle(240):
            print(
                "FAIL: the browser did not import the CLI's match\n"
                f"  rows: {await vs._panel(bob, 'market-matches-rows')}",
                file=sys.stderr,
            )

            return 1

        bob_swap = str(await vb.poll(
            bob.ws, "(document.body.dataset.selectedSwap || '').trim()", 60,
        ) or "")

        if bob_swap != swap_id:
            print(f"FAIL: the browser imported {bob_swap!r}, the CLI made {swap_id!r}",
                  file=sys.stderr)

            return 1

        print(f"PASS: the browser imported the same swap {bob_swap}")

        # --------------------------------------------------------- handshake ---
        cli_retry(work, RELAY, "receive-accept", swap_id)

        # ------------------------------------------------------------- fund ---
        cli_ok(work, RELAY, "fund-blake", swap_id)
        vs.mine("blake")
        cli_wait_state(work, RELAY, swap_id, "BLAKE_FUNDED", "sync-funding")
        cli_ok(work, RELAY, "publish-blake-funded", swap_id)

        print("PASS: CLI Alice funded BLAKE")

        if not await vs.head_sync(bob, "bob"):
            return 1

        if not await vs.action(bob, "receive-blake-funded"):
            return 1

        if not await vs.action(bob, "watch-htlc"):
            return 1

        if not await vs.head_sync(bob, "bob"):
            return 1

        if not await vs.action(bob, "fund-btc"):
            return 1

        if not vs.wait_mempool("btc"):
            return 1

        vs.mine("btc")

        if not await vs.head_sync(bob, "bob"):
            return 1

        if not await vs.action(bob, "sync-funding"):
            return 1

        if not await bob_swap_state(bob, "BTC_FUNDED"):
            return 1

        if not await vs.action(bob, "publish-btc-funded"):
            return 1

        print("PASS: the browser funded BTC")

        # ---------------------------------------------------------- settle ---
        cli_retry(work, RELAY, "receive-btc-funded", swap_id)
        cli_ok(work, RELAY, "claim-btc", swap_id)
        vs.mine("btc")
        cli_wait_state(work, RELAY, swap_id, "BTC_CLAIMED", "sync-settlement")
        cli_ok(work, RELAY, "publish-btc-claimed", swap_id)

        print("PASS: CLI Alice claimed BTC")

        # The claim is a new block Bob's head has not scanned yet. This is the
        # refresh a person presses; without it the announcement names a
        # transaction the head's own chain view cannot find.
        if not await vs.head_sync(bob, "bob"):
            return 1

        if not await vs.action(bob, "receive-btc-claimed"):
            return 1

        if not await vs.action(bob, "extract-secret"):
            return 1

        if not await vs.head_sync(bob, "bob"):
            return 1

        if not await vs.action(bob, "claim-blake"):
            return 1

        if not vs.wait_mempool("blake"):
            return 1

        vs.mine("blake")

        if not await vs.head_sync(bob, "bob"):
            return 1

        if not await vs.action(bob, "sync-settlement"):
            return 1

        if not await bob_swap_state(bob, "BLAKE_CLAIMED"):
            return 1

        if not await vs.action(bob, "publish-blake-claimed"):
            return 1

        print("PASS: the browser claimed BLAKE with the secret from the chain")

        cli_retry(work, RELAY, "receive-blake-claimed", swap_id)
        cli_ok(work, RELAY, "complete", swap_id)

        shown = cli_ok(work, RELAY, "show", swap_id)

        if field(shown, "state") != "COMPLETE":
            print(f"FAIL: CLI Alice's swap is {field(shown, 'state')!r}:\n{shown}",
                  file=sys.stderr)

            return 1

        print("PASS: both sides reached COMPLETE with one swap made across the two clients")

        await vh.screenshot(ws, bob, work / "mixed-bob.png")

        return 0
    finally:
        await ws.close()


def origins_up() -> bool:
    for port in (8787, 8788):
        try:
            urllib.request.urlopen(f"http://127.0.0.1:{port}/", timeout=3)
        except Exception:
            return False

    return bool(vb.rig_config())


def main() -> int:
    parser = argparse.ArgumentParser()
    parser.add_argument("--budget", type=float, default=600.0)
    parser.add_argument("--keep", action="store_true")
    args = parser.parse_args()

    if not origins_up():
        print("SKIP: the two-head rig is not running", file=sys.stderr)

        return 77

    binary = vh.browser()

    if not binary:
        print("SKIP: no browser was found", file=sys.stderr)

        return 77

    work = Path(tempfile.mkdtemp(prefix="verify-mixed."))
    process = None

    try:
        # The CLI's identity: a fresh key per run, so a stale relay cache or a
        # previous run's take cannot be mistaken for this one.
        (work / "cli.key").write_text(os.urandom(32).hex() + "\n")

        process, port = vh.launch(binary, BOB_URL, work, "bob")

        code = asyncio.run(drive(port, args.budget, work))

        for kept, source in (
            (ROOT / "rig" / "mixed-bob.png", work / "mixed-bob.png"),
            (ROOT / "rig" / "mixed-bob.console.log", work / "bob.chrome.log"),
        ):
            if source.is_file():
                kept.parent.mkdir(parents=True, exist_ok=True)
                shutil.copyfile(source, kept)
                print(f"mixed bob: {kept}")

        return code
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
