#!/usr/bin/env python3
"""Back up one chain from the page, restore it, and prove the installed app's OPFS copy.

This is the chain-snapshot feature end to end, from the only place it is used:

  1. the page asks the worker for the BTC chain's snapshot;
  2. the worker answers with the archive and the page downloads it;
  3. the page reads the downloaded file back through a real file input;
  4. the worker replaces the BTC store with it and rebuilds the head;
  5. with `?storage=opfs` the worker also keeps an OPFS copy, which is what an
     installed app restores from when IndexedDB is gone.

Nothing here is a CLI command. The only outside act is reading the browser's
download directory, which is how a person gets the file.

Usage: scripts/verify-chain-snapshot.py [--budget SECONDS] [--keep]
Exit:  0 pass, 1 fail, 77 skipped (no browser or origin).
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

# OPFS is the installed app's backend; forcing it here proves that path in a
# headless window, which is never in standalone display mode.
URL = "http://127.0.0.1:8787/?headauto=0&storage=opfs"


async def eval_async(ui, expression: str, budget: float = 30):
    """Evaluate an expression that returns a promise, and return its value."""
    answer = await vb.cdp(ui.ws, "Runtime.evaluate", {
        "expression": expression,
        "awaitPromise": True,
        "returnByValue": True,
    }, ui.counter)

    if answer.get("error"):
        return None

    result = answer.get("result", {})

    if result.get("exceptionDetails"):
        return None

    return result.get("result", {}).get("value")


async def wait_download(directory: Path, budget: float = 120) -> Path:
    deadline = time.time() + budget

    while time.time() < deadline:
        files = sorted(
            (path for path in directory.glob("*.chain") if path.stat().st_size > 0),
            key=lambda path: path.stat().st_mtime,
        )

        if files:
            # Chrome writes to a .crdownload file first; a finished .chain is the
            # file a person would get.
            return files[-1]

        await asyncio.sleep(0.5)

    return Path()


async def drive(port: int, work: Path, budget: float) -> int:
    ws, ui = await vh.session(port, budget)

    try:
        await vb.cdp(ws, "Browser.setDownloadBehavior", {
            "behavior": "allow", "downloadPath": str(work / "downloads"),
        }, ui.counter)

        if not await vs.bring_up(ui, "alice", vs.ALICE_SECRET):
            return 1

        await ui.view("settings")
        await ui.wait_idle(60)

        # 1. Back up the BTC chain.
        if not await ui.click("chain-backup-btc"):
            print("FAIL: the BTC backup control was not found", file=sys.stderr)

            return 1

        if not await ui.confirm():
            print("FAIL: the backup confirmation did not open", file=sys.stderr)

            return 1

        if not await ui.wait_idle(240):
            print("FAIL: the BTC snapshot never finished", file=sys.stderr)

            return 1

        if error := await ui.last_error():
            print(f"FAIL: the BTC snapshot was refused: {error}", file=sys.stderr)

            return 1

        panel = await ui.panel("chain-backup-out")

        if "BTC snapshot" not in panel:
            print(f"FAIL: no BTC snapshot in the panel:\n{panel}", file=sys.stderr)

            return 1

        downloaded = await wait_download(work / "downloads")

        if not downloaded:
            print(f"FAIL: no download appeared\n  panel: {panel}", file=sys.stderr)

            return 1

        print(f"PASS: BTC snapshot downloaded as {downloaded.name} "
              f"({downloaded.stat().st_size} bytes)")

        # 2. The OPFS copy an installed app keeps.
        size = await eval_async(ui, """
            (async () => {
              const root = await navigator.storage.getDirectory();
              try {
                const handle = await root.getFileHandle("chain-btc.chain");
                const file = await handle.getFile();
                return file.size;
              } catch (error) {
                return 0;
              }
            })()
        """)

        if not isinstance(size, (int, float)) or size <= 0:
            print(f"FAIL: the OPFS mirror is missing (size {size!r})", file=sys.stderr)

            return 1

        print(f"PASS: the installed app's OPFS BTC mirror is {int(size)} bytes")

        # 3. Restore the file through a real file input.
        # The file is chosen on the card, then the action is confirmed: the
        # dialog names what will be replaced and the picked path stays visible.
        if not await vb.set_file_input(ui, "#chain-import-file", downloaded):
            return 1

        # The browser reads the file asynchronously; the page says when the
        # base64 it will send is ready.
        ready = await vb.poll(
            ui.ws,
            "document.body.dataset.chainFileReady === 'true' ? 'true' : ''",
            120,
        )

        if ready != "true":
            print(
                f"FAIL: the snapshot was not read (ready {ready!r}, "
                f"bytes {await ui.attr('chainFileBytes')!r})",
                file=sys.stderr,
            )

            return 1

        print(f"PASS: the page read {await ui.attr('chainFileBytes')} snapshot bytes")

        if not await ui.click("chain-restore"):
            print("FAIL: the restore control was not found", file=sys.stderr)

            return 1

        if not await ui.wait_dialog():
            print("FAIL: the restore dialog did not open", file=sys.stderr)

            return 1

        if not await ui.confirm():
            print("FAIL: the restore confirmation was not accepted", file=sys.stderr)

            return 1

        if not await ui.wait_idle(300):
            print("FAIL: the restore never finished", file=sys.stderr)

            return 1

        if error := await ui.last_error():
            print(f"FAIL: the restore was refused: {error}", file=sys.stderr)

            return 1

        panel = await ui.panel("chain-backup-out")

        if "BTC restored" not in panel:
            print(f"FAIL: the restore was not reported:\n{panel}", file=sys.stderr)

            return 1

        if "head rebuilt" not in panel:
            print(f"FAIL: the head was not rebuilt:\n{panel}", file=sys.stderr)

            return 1

        print("PASS: the snapshot restored and the head rebuilt from it")

        # 4. The install surface: a manifest the browser would accept and a
        #    registered service worker, which is what makes it installable.
        manifest = await eval_async(ui, """
            fetch("manifest.webmanifest")
              .then((response) => response.json())
              .then((manifest) => manifest.display + "|" + manifest.icons.length)
        """)

        if manifest != "standalone|3":
            print(f"FAIL: the manifest is {manifest!r}", file=sys.stderr)

            return 1

        print("PASS: the manifest is standalone with three icons")

        registered = await eval_async(ui, """
            navigator.serviceWorker.ready
              .then((registration) => registration.active ? "active" : "")
              .catch(() => "")
        """, 60)

        if registered != "active":
            print(f"FAIL: no active service worker ({registered!r})", file=sys.stderr)

            return 1

        print("PASS: the service worker is active")

        await vh.screenshot(ws, ui, work / "chain-snapshot-alice.png")

        return 0
    finally:
        await ws.close()


def origin_up() -> bool:
    try:
        urllib.request.urlopen("http://127.0.0.1:8787/", timeout=3)
    except Exception:
        return False

    return bool(vb.rig_config())


def main() -> int:
    parser = argparse.ArgumentParser()
    parser.add_argument("--budget", type=float, default=300.0)
    parser.add_argument("--keep", action="store_true")
    args = parser.parse_args()

    if not origin_up():
        print("SKIP: the two-head rig is not running", file=sys.stderr)

        return 77

    binary = vh.browser()

    if not binary:
        print("SKIP: no browser was found", file=sys.stderr)

        return 77

    work = Path(tempfile.mkdtemp(prefix="verify-chain-snapshot."))
    (work / "downloads").mkdir()
    process = None

    try:
        process, port = vh.launch(binary, URL, work, "alice")
        code = asyncio.run(drive(port, work, args.budget))

        for kept, source in (
            (ROOT / "rig" / "chain-snapshot-alice.png", work / "chain-snapshot-alice.png"),
            (ROOT / "rig" / "chain-snapshot-alice.console.log", work / "alice.chrome.log"),
        ):
            if source.is_file():
                kept.parent.mkdir(parents=True, exist_ok=True)
                shutil.copyfile(source, kept)
                print(f"chain snapshot: {kept}")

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
