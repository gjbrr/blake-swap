#!/usr/bin/env python3
"""Prove the split feature's page surface on the head.

A split forks a coin that predates the BLAKE/BTC fork, so it only has work to do
on a network with a scheduled fork. The regtest rig diverges at genesis, so this
check drives the control and asserts the honest answer — "no fork is scheduled" —
and that the control and its confirmation are real, not a stub. The fork itself
(spending a shared coin, signed SIGHASH_UNIFIED) is unit-proved in tinywallet's
pkg/domain against a synthetic fork profile, where a real signature can be
checked.

Usage: scripts/verify-fork.py [--budget SECONDS] [--keep]
Exit:  0 pass, 1 fail, 77 skipped (no browser or origin).
"""

from __future__ import annotations

import argparse
import asyncio
import importlib.util
import shutil
import subprocess
import sys
import tempfile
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


async def drive(port: int, budget: float, work: Path) -> int:
    ws, ui = await vh.session(port, budget)

    try:
        if not await vs.bring_up(ui, "alice", vs.ALICE_SECRET):
            return 1

        await ui.view("setup")
        await ui.wait_idle(30)

        if not await ui.click("head-forkable"):
            print("FAIL: the split control was not found", file=sys.stderr)

            return 1

        if not await ui.wait_idle(60):
            print("FAIL: listing the split candidates never finished", file=sys.stderr)

            return 1

        panel = await ui.panel("head-fork-out")

        if "no fork is scheduled" not in panel:
            print(f"FAIL: the split card did not say no fork is scheduled:\n{panel}",
                  file=sys.stderr)

            return 1

        print("PASS: the split card reports there is no shared history on regtest")

        # The split action is gated by a confirmation dialog. Name an outpoint
        # so the dialog opens, then confirm it and assert the command's own
        # refusal: on a forkless network the domain refuses every split.
        await ui.set("head-fork-outpoint", "deadbeef:0")

        if not await ui.click("head-fork"):
            print("FAIL: the Split to BLAKE control was not found", file=sys.stderr)

            return 1

        if not await ui.wait_dialog():
            print("FAIL: splitting did not ask for confirmation", file=sys.stderr)

            return 1

        if not await ui.confirm():
            print("FAIL: the split confirmation was not accepted", file=sys.stderr)

            return 1

        if not await ui.wait_idle(60):
            print("FAIL: the split command never finished", file=sys.stderr)

            return 1

        panel = await ui.panel("head-fork-out")

        if "no fork is scheduled" not in panel:
            print(f"FAIL: the split did not refuse on regtest:\n{panel}", file=sys.stderr)

            return 1

        print("PASS: the split command refuses until a real fork is scheduled")

        await vh.screenshot(ws, ui, work / "fork-alice.png")

        return 0
    finally:
        await ws.close()


def main() -> int:
    parser = argparse.ArgumentParser()
    parser.add_argument("--budget", type=float, default=300.0)
    parser.add_argument("--keep", action="store_true")
    args = parser.parse_args()

    try:
        urllib.request.urlopen("http://127.0.0.1:8787/", timeout=3)
    except Exception:
        print("SKIP: the two-head rig is not running", file=sys.stderr)

        return 77

    binary = vh.browser()

    if not binary:
        print("SKIP: no browser was found", file=sys.stderr)

        return 77

    work = Path(tempfile.mkdtemp(prefix="verify-fork."))
    process = None

    try:
        process, port = vh.launch(binary, "http://127.0.0.1:8787/?headauto=0", work, "alice")
        code = asyncio.run(drive(port, args.budget, work))

        for kept, source in (
            (ROOT / "rig" / "fork-alice.png", work / "fork-alice.png"),
            (ROOT / "rig" / "fork-alice.console.log", work / "alice.chrome.log"),
        ):
            if source.is_file():
                kept.parent.mkdir(parents=True, exist_ok=True)
                shutil.copyfile(source, kept)
                print(f"fork: {kept}")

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
