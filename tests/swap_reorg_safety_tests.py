#!/usr/bin/env python3

import json
import sys
import time
from pathlib import Path

SRC_DIR = Path(__file__).resolve().parents[1] / "src"
sys.path.insert(0, str(SRC_DIR))

import swap_protocol_tests as h


PASS = 0
FAIL = 0


def banner(title):
    print()
    print("=" * 72)
    print(title)
    print("=" * 72)


def ok(message):
    global PASS
    PASS += 1
    print("PASS ", message)


FAILED = []


def fail(name, exc):
    global FAIL
    FAIL += 1
    FAILED.append((name, str(exc)))
    print("FAIL ", name)
    print("     ", exc)


def wait_for_mempool(cli, txid, seconds=15):
    """
    invalidateblock puts the disconnected transaction back in the
    mempool asynchronously. A claim that runs first treats the tx as
    absent and then fails to replace it.
    """
    deadline = time.time() + seconds
    last = "not seen"

    while time.time() < deadline:
        try:
            entry = cli("getmempoolentry", txid)
        except Exception as exc:
            last = str(exc)
            entry = None

        if entry:
            return entry

        time.sleep(0.25)

    raise h.TestFailure(
        f"{txid} did not return to the mempool within {seconds}s: {last}"
    )


def output_of(proc):
    return (
        (proc.stdout or "")
        + "\n"
        + (proc.stderr or "")
    )



def blake_datadir():
    return Path(h.BLAKE_DATADIR).resolve()


def blake_debug_tail():
    log = blake_datadir() / "regtest" / "debug.log"

    if not log.exists():
        return "(no BLAKE debug.log)"

    lines = log.read_text(errors="replace").splitlines()
    return "\n".join(lines[-40:])


def blake_rpc_up():
    try:
        h.blake_cli("getblockcount")
    except Exception:
        return False

    return True


def blake_daemon_running():
    datadir_text = str(blake_datadir())
    configured = str(h.BLAKE_DATADIR)

    for proc in Path("/proc").iterdir():
        if not proc.name.isdigit():
            continue

        try:
            cmdline = (
                proc / "cmdline"
            ).read_bytes().replace(
                b"\x00",
                b" ",
            ).decode(
                "utf-8",
                errors="replace",
            )
        except (OSError, PermissionError):
            continue

        if "bitcoind" in cmdline and (
            datadir_text in cmdline
            or configured in cmdline
        ):
            return True

    return False


def start_blake_daemon(*, drop_mempool):
    bitcoind = Path(h.BLAKE_CLI).parent / "bitcoind"

    if not bitcoind.exists():
        h.skip(
            "BLAKE bitcoind executable not found next to bitcoin-cli",
            details=[f"expected: {bitcoind}"],
        )

    cmd = [
        str(bitcoind),
        "-regtest",
        f"-datadir={blake_datadir()}",
        "-daemon",
    ]

    # Do not pass -blake2b_headline here. The CI BLAKE node is Bitcoin
    # Knots, which rejects that parameter. A real BLAKE node already
    # has it in the datadir's bitcoin.conf, written by test-nodes.
    if drop_mempool:
        cmd.extend([
            "-persistmempool=0",
            "-txindex=0",
        ])

    proc = h.run(cmd, expect_ok=False)

    if proc.returncode != 0:
        raise h.TestFailure(
            "BLAKE daemon did not start\n"
            + (proc.stdout or "")
            + (proc.stderr or "")
            + "\n"
            + blake_debug_tail()
        )


def wait_for_blake_rpc(seconds):
    deadline = time.time() + seconds

    while time.time() < deadline:
        if blake_rpc_up():
            return True

        time.sleep(0.25)

    return False


def restore_blake_node_if_down():
    """
    Bring a crashed local BLAKE daemon back for the rest of the run.

    One reorg leaves the node unreachable and every later suite skips,
    which also drops coverage below the gate.
    """
    if h.BLAKE_DATADIR is None or h.BLAKE_RPC_ARGS:
        return

    if blake_rpc_up():
        return

    if blake_daemon_running():
        if wait_for_blake_rpc(30):
            return

        raise h.TestFailure(
            "BLAKE daemon is running but RPC is down\n"
            + blake_debug_tail()
        )

    start_blake_daemon(drop_mempool=False)

    if not wait_for_blake_rpc(90):
        raise h.TestFailure(
            "BLAKE daemon did not recover\n"
            + blake_debug_tail()
        )


def restart_local_blake_without_mempool():
    """
    Restart the local BLAKE regtest daemon with mempool persistence
    disabled, leaving wallets unloaded.
    """

    if h.BLAKE_DATADIR is None:
        h.skip(
            "BLAKE reorg durable-rebroadcast test needs a local BLAKE datadir"
        )

    if h.BLAKE_RPC_ARGS:
        h.skip(
            "BLAKE reorg durable-rebroadcast test does not restart remote/custom-RPC nodes"
        )

    if blake_rpc_up():
        h.blake_cli("stop")

    deadline = time.time() + 60

    while time.time() < deadline:
        if not blake_daemon_running():
            break

        time.sleep(0.2)
    else:
        raise h.TestFailure(
            "BLAKE daemon still holds the test datadir after stop\n"
            + blake_debug_tail()
        )

    start_blake_daemon(drop_mempool=True)

    if not wait_for_blake_rpc(90):
        raise h.TestFailure(
            "BLAKE daemon did not restart\n"
            + blake_debug_tail()
        )


def test_blake_funding_reorg():
    banner(
        "REORG: BLAKE FUNDING ROLLBACK "
        "BLOCKS BTC FUNDING"
    )

    swap_id = h.make_fresh_swap()
    print("swap:", swap_id)

    h.handshake(swap_id)
    h.fund_blake_and_sync(swap_id)

    alice = h.load_state(
        swap_id,
        "alice",
    )

    blockhash = alice[
        "blake_funding_blockhash"
    ]

    h.blake_cli(
        "invalidateblock",
        blockhash,
    )

    try:
        bob = h.load_state(
            swap_id,
            "bob",
        )

        h.require(
            bob["state"] == "BLAKE_FUNDED",
            "Bob durable state did not remain "
            "BLAKE_FUNDED for stale-state probe",
        )

        proc = h.swap_cmd(
            "fund-btc",
            swap_id,
            role="bob",
            expect_ok=False,
        )

        text = output_of(proc)

        h.require(
            proc.returncode != 0,
            "Bob funded BTC after BLAKE "
            "confirmation rollback",
        )

        h.require(
            (
                "not confirmed" in text
                or "unavailable" in text
                or "already spent" in text
            ),
            (
                "fund-btc failed for unexpected reason:\n"
                + text[-1600:]
            ),
        )

        ok(
            "Bob refuses BTC funding after "
            "BLAKE funding reorg"
        )

    finally:
        h.blake_cli(
            "reconsiderblock",
            blockhash,
        )


def test_btc_funding_reorg():
    banner(
        "REORG: BTC FUNDING ROLLBACK "
        "BLOCKS BTC CLAIM"
    )

    swap_id = h.make_fresh_swap()
    print("swap:", swap_id)

    h.handshake(swap_id)
    h.fund_blake_and_sync(swap_id)
    h.fund_btc_and_sync(swap_id)

    bob = h.load_state(
        swap_id,
        "bob",
    )

    blockhash = bob[
        "btc_funding_blockhash"
    ]

    h.btc_cli(
        "invalidateblock",
        blockhash,
    )

    try:
        alice = h.load_state(
            swap_id,
            "alice",
        )

        h.require(
            alice["state"] == "BTC_FUNDED",
            "Alice durable state did not remain "
            "BTC_FUNDED for stale-state probe",
        )

        proc = h.swap_cmd(
            "claim-btc",
            swap_id,
            role="alice",
            expect_ok=False,
        )

        text = output_of(proc)

        h.require(
            proc.returncode != 0,
            "Alice claimed BTC after BTC "
            "funding confirmation rollback",
        )

        h.require(
            "not confirmed" in text,
            (
                "claim-btc failed for unexpected reason:\n"
                + text[-1600:]
            ),
        )

        ok(
            "Alice refuses BTC claim after "
            "BTC funding reorg"
        )

    finally:
        h.btc_cli(
            "reconsiderblock",
            blockhash,
        )


def test_receive_btc_refund_rejects_claim_branch():
    banner(
        "SETTLEMENT: BTC REFUND ANNOUNCEMENT "
        "REJECTS CLAIM BRANCH"
    )

    swap_id = h.make_fresh_swap()
    print("swap:", swap_id)

    h.handshake(swap_id)
    h.fund_blake_and_sync(swap_id)
    h.fund_btc_and_sync(swap_id)

    h.swap_cmd(
        "claim-btc",
        swap_id,
        role="alice",
    )

    h.swap_cmd(
        "publish-btc-claimed",
        swap_id,
        role="alice",
    )

    alice = h.load_state(
        swap_id,
        "alice",
    )

    claim_txid = alice[
        "btc_claim_txid"
    ]
    claim_blockhash = alice[
        "btc_claim_blockhash"
    ]

    source = h.message_file(
        swap_id,
        "btc-claimed",
    )
    target = h.message_file(
        swap_id,
        "btc-refunded",
    )

    target.write_text(
        source.read_text()
    )

    def turn_claim_into_fake_refund(payload):
        payload["type"] = "btc-refunded"
        payload["btc_refund_txid"] = claim_txid
        payload["btc_refund_blockhash"] = claim_blockhash
        payload.pop("btc_claim_txid", None)
        payload.pop("btc_claim_blockhash", None)

    h.mutate_message(
        target,
        turn_claim_into_fake_refund,
    )

    before = h.load_state(
        swap_id,
        "alice",
    )

    proc = h.swap_cmd(
        "receive-btc-refunded",
        swap_id,
        role="alice",
        expect_ok=False,
    )

    output = output_of(proc)

    h.require(
        proc.returncode != 0,
        "Alice accepted a BTC claim transaction "
        "as a refund announcement",
    )

    h.require(
        (
            "settlement branch mismatch" in output
            and "expected refund" in output
            and "observed claim" in output
        ),
        (
            "receive-btc-refunded failed for "
            "unexpected reason:\n"
            + output[-1600:]
        ),
    )

    after = h.load_state(
        swap_id,
        "alice",
    )

    h.require(
        after["state"] == before["state"],
        "wrong-branch announcement changed durable state",
    )

    h.require(
        after.get("btc_refund_txid") is None,
        "wrong-branch announcement persisted refund txid",
    )

    h.require(
        after.get("btc_refund_blockhash") is None,
        "wrong-branch announcement persisted refund blockhash",
    )

    ok(
        "BTC refund announcement rejects an "
        "actual claim spend before durable state changes"
    )


def test_receive_btc_claim_rejects_reorged_announcement():
    banner(
        "REORG: STALE BTC CLAIM ANNOUNCEMENT "
        "IS REJECTED"
    )

    swap_id = h.make_fresh_swap()
    print("swap:", swap_id)

    h.handshake(swap_id)
    h.fund_blake_and_sync(swap_id)
    h.fund_btc_and_sync(swap_id)

    h.swap_cmd(
        "claim-btc",
        swap_id,
        role="alice",
    )

    alice = h.load_state(
        swap_id,
        "alice",
    )

    blockhash = alice[
        "btc_claim_blockhash"
    ]

    h.swap_cmd(
        "publish-btc-claimed",
        swap_id,
        role="alice",
    )

    h.btc_cli(
        "invalidateblock",
        blockhash,
    )

    try:
        proc = h.swap_cmd(
            "receive-btc-claimed",
            swap_id,
            role="bob",
            expect_ok=False,
        )

        text = output_of(proc)

        h.require(
            proc.returncode != 0,
            "Bob accepted a BTC claim announcement "
            "from a reorg-disconnected block",
        )

        h.require(
            (
                "not on the active chain" in text
                or "not confirmed on the active chain" in text
            ),
            (
                "receive-btc-claimed failed for "
                "unexpected reason:\n"
                + text[-1600:]
            ),
        )

        bob = h.load_state(
            swap_id,
            "bob",
        )

        h.require(
            bob["state"] == "BTC_FUNDED",
            "Bob advanced durable state after rejecting "
            "a stale BTC claim announcement",
        )

        h.require(
            bob.get("btc_claim_txid") is None,
            "Bob persisted stale BTC claim txid",
        )

        h.require(
            bob.get("btc_claim_blockhash") is None,
            "Bob persisted stale BTC claim blockhash",
        )

        ok(
            "Bob rejects reorged BTC claim announcement "
            "before durable state advances"
        )

    finally:
        h.btc_cli(
            "reconsiderblock",
            blockhash,
        )


def test_btc_claim_reorg():
    banner(
        "REORG: BTC CLAIM ROLLBACK "
        "BLOCKS BLAKE CLAIM"
    )

    swap_id = h.make_fresh_swap()
    print("swap:", swap_id)

    h.handshake(swap_id)
    h.fund_blake_and_sync(swap_id)
    h.fund_btc_and_sync(swap_id)

    h.swap_cmd(
        "claim-btc",
        swap_id,
        role="alice",
    )

    alice = h.load_state(
        swap_id,
        "alice",
    )

    blockhash = alice[
        "btc_claim_blockhash"
    ]

    h.swap_cmd(
        "publish-btc-claimed",
        swap_id,
        role="alice",
    )

    h.swap_cmd(
        "receive-btc-claimed",
        swap_id,
        role="bob",
    )

    h.swap_cmd(
        "extract-secret",
        swap_id,
        role="bob",
    )

    h.btc_cli(
        "invalidateblock",
        blockhash,
    )

    try:
        bob = h.load_state(
            swap_id,
            "bob",
        )

        h.require(
            bob["state"] == "BTC_CLAIMED",
            "Bob durable state did not remain "
            "BTC_CLAIMED for stale-state probe",
        )

        h.require(
            bool(
                bob.get(
                    "revealed_secret_hex"
                )
            ),
            "Bob lost S before reorg safety probe",
        )

        proc = h.swap_cmd(
            "claim-blake",
            swap_id,
            role="bob",
            expect_ok=False,
        )

        text = output_of(proc)

        h.require(
            proc.returncode != 0,
            "Bob claimed BLAKE after BTC "
            "claim confirmation rollback",
        )

        h.require(
            (
                "Bitcoin claim is no longer "
                "on the active chain"
                in text
                or
                "Bitcoin claim is not confirmed"
                in text
            ),
            (
                "claim-blake failed for "
                "unexpected reason:\n"
                + text[-1600:]
            ),
        )

        ok(
            "Bob refuses BLAKE claim after "
            "BTC claim reorg"
        )

    finally:
        h.btc_cli(
            "reconsiderblock",
            blockhash,
        )



def test_receive_btc_refund_rejects_reorged_announcement():
    banner(
        "REORG: STALE BTC REFUND ANNOUNCEMENT "
        "IS REJECTED"
    )

    swap_id = h.make_fresh_swap()
    print("swap:", swap_id)

    h.handshake(swap_id)
    h.fund_blake_and_sync(swap_id)
    h.fund_btc_and_sync(swap_id)

    bob = h.load_state(
        swap_id,
        "bob",
    )

    blocks = (
        int(bob["btc_timeout"])
        - int(
            h.btc_cli(
                "getblockcount"
            )
        )
    )

    if blocks > 0:
        h.mine_btc(blocks)

    h.swap_cmd(
        "refund-btc",
        swap_id,
        role="bob",
    )

    bob = h.load_state(
        swap_id,
        "bob",
    )

    blockhash = bob[
        "btc_refund_blockhash"
    ]

    h.swap_cmd(
        "publish-btc-refunded",
        swap_id,
        role="bob",
    )

    h.btc_cli(
        "invalidateblock",
        blockhash,
    )

    try:
        proc = h.swap_cmd(
            "receive-btc-refunded",
            swap_id,
            role="alice",
            expect_ok=False,
        )

        output = output_of(proc)

        h.require(
            proc.returncode != 0,
            "Alice accepted a BTC refund announcement "
            "from a reorg-disconnected block",
        )

        h.require(
            (
                "not on the active chain" in output
                or "not confirmed on the active chain" in output
            ),
            (
                "receive-btc-refunded failed for "
                "unexpected reason:\n"
                + output[-1600:]
            ),
        )

        alice = h.load_state(
            swap_id,
            "alice",
        )

        h.require(
            alice["state"] == "BTC_FUNDED",
            "Alice advanced durable state after rejecting "
            "a stale BTC refund announcement",
        )

        h.require(
            alice.get("btc_refund_txid") is None,
            "Alice persisted stale BTC refund txid",
        )

        h.require(
            alice.get("btc_refund_blockhash") is None,
            "Alice persisted stale BTC refund blockhash",
        )

        ok(
            "Alice rejects reorged BTC refund announcement "
            "before durable state advances"
        )

    finally:
        h.btc_cli(
            "reconsiderblock",
            blockhash,
        )



def test_btc_refund_reorg():
    banner(
        "REORG: BTC REFUND ROLLBACK "
        "BLOCKS BLAKE REFUND"
    )

    swap_id = h.make_fresh_swap()
    print("swap:", swap_id)

    h.handshake(swap_id)
    h.fund_blake_and_sync(swap_id)
    h.fund_btc_and_sync(swap_id)

    bob = h.load_state(
        swap_id,
        "bob",
    )

    blocks = (
        int(bob["btc_timeout"])
        - int(
            h.btc_cli(
                "getblockcount"
            )
        )
    )

    if blocks > 0:
        h.mine_btc(blocks)

    h.swap_cmd(
        "refund-btc",
        swap_id,
        role="bob",
    )

    bob = h.load_state(
        swap_id,
        "bob",
    )

    blockhash = bob[
        "btc_refund_blockhash"
    ]

    h.swap_cmd(
        "publish-btc-refunded",
        swap_id,
        role="bob",
    )

    h.swap_cmd(
        "receive-btc-refunded",
        swap_id,
        role="alice",
    )

    h.btc_cli(
        "invalidateblock",
        blockhash,
    )

    try:
        alice = h.load_state(
            swap_id,
            "alice",
        )

        h.require(
            alice["state"] == "BTC_REFUNDED",
            "Alice durable state did not remain "
            "BTC_REFUNDED for stale-state probe",
        )

        blocks = (
            int(alice["blake_timeout"])
            - int(
                h.blake_cli(
                    "getblockcount"
                )
            )
        )

        if blocks > 0:
            h.mine_blake(blocks)

        proc = h.swap_cmd(
            "refund-blake",
            swap_id,
            role="alice",
            expect_ok=False,
        )

        text = output_of(proc)

        h.require(
            proc.returncode != 0,
            "Alice refunded BLAKE after BTC "
            "refund confirmation rollback",
        )

        h.require(
            (
                "Bitcoin refund is no longer "
                "on the active chain"
                in text
                or
                "Bitcoin refund is not confirmed"
                in text
            ),
            (
                "refund-blake failed for "
                "unexpected reason:\n"
                + text[-1600:]
            ),
        )

        ok(
            "Alice refuses BLAKE refund after "
            "BTC refund reorg"
        )

    finally:
        h.btc_cli(
            "reconsiderblock",
            blockhash,
        )


def settle_happy_through_blake_claim():
    swap_id = h.make_fresh_swap()

    h.handshake(swap_id)
    h.fund_blake_and_sync(swap_id)
    h.fund_btc_and_sync(swap_id)

    h.swap_cmd(
        "claim-btc",
        swap_id,
        role="alice",
    )

    h.swap_cmd(
        "publish-btc-claimed",
        swap_id,
        role="alice",
    )

    h.swap_cmd(
        "receive-btc-claimed",
        swap_id,
        role="bob",
    )

    h.swap_cmd(
        "extract-secret",
        swap_id,
        role="bob",
    )

    h.swap_cmd(
        "claim-blake",
        swap_id,
        role="bob",
    )

    h.swap_cmd(
        "publish-blake-claimed",
        swap_id,
        role="bob",
    )

    h.swap_cmd(
        "receive-blake-claimed",
        swap_id,
        role="alice",
    )

    h.swap_cmd(
        "complete",
        swap_id,
        "--role",
        "alice",
        role="alice",
    )

    h.swap_cmd(
        "complete",
        swap_id,
        "--role",
        "bob",
        role="bob",
    )

    return swap_id


def test_receive_blake_claim_rejects_reorged_announcement():
    banner(
        "REORG: STALE BLAKE CLAIM ANNOUNCEMENT "
        "IS REJECTED"
    )

    swap_id = h.make_fresh_swap()
    print("swap:", swap_id)

    h.handshake(swap_id)
    h.fund_blake_and_sync(swap_id)
    h.fund_btc_and_sync(swap_id)

    h.swap_cmd(
        "claim-btc",
        swap_id,
        role="alice",
    )

    h.swap_cmd(
        "publish-btc-claimed",
        swap_id,
        role="alice",
    )

    h.swap_cmd(
        "receive-btc-claimed",
        swap_id,
        role="bob",
    )

    h.swap_cmd(
        "extract-secret",
        swap_id,
        role="bob",
    )

    h.swap_cmd(
        "claim-blake",
        swap_id,
        role="bob",
    )

    bob = h.load_state(
        swap_id,
        "bob",
    )

    blockhash = bob[
        "blake_claim_blockhash"
    ]

    h.swap_cmd(
        "publish-blake-claimed",
        swap_id,
        role="bob",
    )

    h.blake_cli(
        "invalidateblock",
        blockhash,
    )

    try:
        proc = h.swap_cmd(
            "receive-blake-claimed",
            swap_id,
            role="alice",
            expect_ok=False,
        )

        output = output_of(proc)

        h.require(
            proc.returncode != 0,
            "Alice accepted a BLAKE claim announcement "
            "from a reorg-disconnected block",
        )

        h.require(
            (
                "not on the active chain" in output
                or "not confirmed on the active chain" in output
            ),
            (
                "receive-blake-claimed failed for "
                "unexpected reason:\n"
                + output[-1600:]
            ),
        )

        alice = h.load_state(
            swap_id,
            "alice",
        )

        h.require(
            alice["state"] == "BTC_CLAIMED",
            "Alice advanced durable state after rejecting "
            "a stale BLAKE claim announcement",
        )

        h.require(
            alice.get("blake_claim_txid") is None,
            "Alice persisted stale BLAKE claim txid",
        )

        h.require(
            alice.get("blake_claim_blockhash") is None,
            "Alice persisted stale BLAKE claim blockhash",
        )

        ok(
            "Alice rejects reorged BLAKE claim announcement "
            "before durable state advances"
        )

    finally:
        h.blake_cli(
            "reconsiderblock",
            blockhash,
        )


def test_final_blake_claim_pending_reorg():
    banner(
        "REORG: FINAL BLAKE CLAIM "
        "PENDING AFTER ROLLBACK"
    )

    swap_id = (
        settle_happy_through_blake_claim()
    )

    print("swap:", swap_id)

    bob = h.load_state(
        swap_id,
        "bob",
    )

    txid = bob[
        "blake_claim_txid"
    ]

    blockhash = bob[
        "blake_claim_blockhash"
    ]

    h.blake_cli(
        "invalidateblock",
        blockhash,
    )

    try:
        #
        # Disconnected claim should normally be
        # returned to the mempool.
        #
        wait_for_mempool(h.blake_cli, txid)

        h.require(
            True,
            "reorged final BLAKE claim "
            "did not return to mempool",
        )

        for role in (
            "alice",
            "bob",
        ):
            proc = h.swap_cmd(
                "sync-settlement",
                swap_id,
                "--role",
                role,
                role=role,
            )

            h.require(
                (
                    "FINAL BLAKE CLAIM "
                    "PENDING AFTER REORG"
                    in proc.stdout
                ),
                (
                    f"{role} did not report "
                    "pending final claim:\n"
                    + proc.stdout[-1600:]
                ),
            )

            state = h.load_state(
                swap_id,
                role,
            )

            h.require(
                state["state"] == "COMPLETE",
                f"{role} incorrectly rolled "
                "COMPLETE backward while exact "
                "claim remained pending",
            )

        ok(
            "final BLAKE claim is treated as "
            "pending rather than silently final "
            "or prematurely rolled back"
        )

    finally:
        h.blake_cli(
            "reconsiderblock",
            blockhash,
        )



def test_final_blake_claim_reappears_after_rollback():
    banner(
        "REORG: FINAL BLAKE CLAIM "
        "REAPPEARS AFTER DURABLE ROLLBACK"
    )

    swap_id = settle_happy_through_blake_claim()
    print("swap:", swap_id)

    bob = h.load_state(
        swap_id,
        "bob",
    )

    txid = bob["blake_claim_txid"]
    blockhash = bob["blake_claim_blockhash"]

    h.blake_cli(
        "invalidateblock",
        blockhash,
    )

    wait_for_mempool(h.blake_cli, txid)

    try:
        #
        # The disconnected transaction normally returns to mempool.
        # Remove it temporarily by restarting semantics in the harness
        # are awkward, so model the exact durable state produced by the
        # recovery path after the claim has vanished.
        #
        state = h.load_state(
            swap_id,
            "bob",
        )

        state["blake_reorg_claim_txid"] = txid
        state["blake_claim_txid"] = None
        state["blake_claim_blockhash"] = None
        state["state"] = "BTC_CLAIMED"

        state_path = (
            h.BOB_DIR
            / f"{swap_id}.json"
        )

        state_path.write_text(
            json.dumps(
                state,
                indent=2,
            )
            + "\n"
        )

        #
        # The old exact claim is already present in mempool after the
        # invalidateblock above. claim-blake must recognize it rather
        # than attempting a competing spend.
        #
        proc = h.swap_cmd(
            "claim-blake",
            swap_id,
            role="bob",
        )

        text = output_of(proc)

        h.require(
            "BLAKE CLAIM PENDING AFTER REORG"
            in text,
            (
                "reappeared claim was not recognized:\n"
                + text[-1600:]
            ),
        )

        h.require(
            "exact reorged BLAKE claim"
            in text,
            (
                "reappeared claim did not report "
                "exact-transaction recovery:\n"
                + text[-1600:]
            ),
        )

        after = h.load_state(
            swap_id,
            "bob",
        )

        h.require(
            after["state"] == "BTC_CLAIMED",
            "pending reorged claim advanced durable state",
        )

        h.require(
            after["blake_claim_txid"] == txid,
            "pending reorged claim txid was not restored",
        )

        h.require(
            after["blake_claim_blockhash"] is None,
            "pending reorged claim incorrectly has a blockhash",
        )

        h.require(
            after.get("blake_reorg_claim_txid") is None,
            "temporary reorg claim hint was not consumed",
        )

        ok(
            "wallet-rebroadcast final BLAKE claim "
            "is recognized without competing spend"
        )

    finally:
        h.blake_cli(
            "reconsiderblock",
            blockhash,
        )



def test_final_blake_claim_durable_rebroadcast_after_reorg_mempool_loss():
    banner(
        "REORG: FINAL BLAKE CLAIM DURABLE REBROADCAST "
        "AFTER MEMPOOL LOSS"
    )

    swap_id = settle_happy_through_blake_claim()
    print("swap:", swap_id)

    bob = h.load_state(
        swap_id,
        "bob",
    )

    txid = bob["blake_claim_txid"]
    blockhash = bob["blake_claim_blockhash"]
    signed_hex = bob.get("blake_claim_hex")

    h.require(
        signed_hex,
        "final BLAKE claim has no durable signed transaction hex",
    )

    h.blake_cli(
        "invalidateblock",
        blockhash,
    )

    try:
        #
        # Model the durable rollback produced by reconciliation:
        # Bitcoin claim remains authoritative, while the final
        # BLAKE claim becomes only a recovery hint.
        #
        state = h.load_state(
            swap_id,
            "bob",
        )

        state["blake_reorg_claim_txid"] = txid
        state["blake_claim_txid"] = None
        state["blake_claim_blockhash"] = None
        state["state"] = "BTC_CLAIMED"

        state_path = (
            h.BOB_DIR
            / f"{swap_id}.json"
        )

        state_path.write_text(
            json.dumps(
                state,
                indent=2,
            )
            + "\n"
        )

        #
        # Destroy the mempool copy created by invalidateblock and leave
        # Bob's signing wallet unloaded.
        #
        restart_local_blake_without_mempool()

        try:
            h.blake_cli(
                "getmempoolentry",
                txid,
            )
        except Exception:
            pass
        else:
            raise h.TestFailure(
                "reorged BLAKE claim unexpectedly survived mempool-loss restart"
            )

        loaded = h.blake_cli(
            "listwallets"
        )

        h.require(
            h.BOB_WALLET not in loaded,
            "Bob BLAKE wallet unexpectedly loaded after restart",
        )

        proc = h.swap_cmd(
            "claim-blake",
            swap_id,
            role="bob",
        )

        output = output_of(proc)

        h.require(
            "BLAKE CLAIM REBROADCAST FROM DURABLE STATE"
            in output,
            (
                "reorged claim did not use durable exact-tx recovery:\n"
                + output[-1600:]
            ),
        )

        h.require(
            "exact reorged BLAKE claim "
            "was rebroadcast from durable state"
            in output,
            (
                "reorged claim did not report durable reorg recovery:\n"
                + output[-1600:]
            ),
        )

        after = h.load_state(
            swap_id,
            "bob",
        )

        h.require(
            after["state"] == "BTC_CLAIMED",
            "durable reorg claim advanced final state before confirmation",
        )

        h.require(
            after["blake_claim_txid"] == txid,
            "durable reorg claim did not restore exact txid",
        )

        h.require(
            after["blake_claim_blockhash"] is None,
            "durable reorg claim incorrectly has a blockhash",
        )

        h.require(
            after.get("blake_claim_hex") == signed_hex,
            "durable reorg claim changed signed transaction hex",
        )

        h.require(
            after.get("blake_reorg_claim_txid") is None,
            "durable reorg claim hint was not consumed",
        )

        h.require(
            bool(
                h.blake_cli(
                    "getmempoolentry",
                    txid,
                )
            ),
            "exact reorged BLAKE claim was not restored to mempool",
        )

        ok(
            "final BLAKE claim survives reorg plus mempool loss "
            "without signing wallet"
        )

    finally:
        h.blake_cli(
            "reconsiderblock",
            blockhash,
        )

        h.ensure_test_wallets()



def settle_happy_through_blake_refund():
    swap_id = h.make_fresh_swap()

    h.handshake(swap_id)
    h.fund_blake_and_sync(swap_id)
    h.fund_btc_and_sync(swap_id)

    bob = h.load_state(
        swap_id,
        "bob",
    )

    blocks = (
        int(bob["btc_timeout"])
        - int(
            h.btc_cli(
                "getblockcount"
            )
        )
    )

    if blocks > 0:
        h.mine_btc(blocks)

    h.swap_cmd(
        "refund-btc",
        swap_id,
        role="bob",
    )

    h.swap_cmd(
        "publish-btc-refunded",
        swap_id,
        role="bob",
    )

    h.swap_cmd(
        "receive-btc-refunded",
        swap_id,
        role="alice",
    )

    alice = h.load_state(
        swap_id,
        "alice",
    )

    blocks = (
        int(alice["blake_timeout"])
        - int(
            h.blake_cli(
                "getblockcount"
            )
        )
    )

    if blocks > 0:
        h.mine_blake(blocks)

    h.swap_cmd(
        "refund-blake",
        swap_id,
        role="alice",
    )

    return swap_id


def test_final_blake_refund_pending_reorg():
    banner(
        "REORG: FINAL BLAKE REFUND "
        "PENDING AFTER ROLLBACK"
    )

    swap_id = h.make_fresh_swap()
    print("swap:", swap_id)

    h.handshake(swap_id)
    h.fund_blake_and_sync(swap_id)
    h.fund_btc_and_sync(swap_id)

    bob = h.load_state(
        swap_id,
        "bob",
    )

    blocks = (
        int(bob["btc_timeout"])
        - int(
            h.btc_cli(
                "getblockcount"
            )
        )
    )

    if blocks > 0:
        h.mine_btc(blocks)

    h.swap_cmd(
        "refund-btc",
        swap_id,
        role="bob",
    )

    h.swap_cmd(
        "publish-btc-refunded",
        swap_id,
        role="bob",
    )

    h.swap_cmd(
        "receive-btc-refunded",
        swap_id,
        role="alice",
    )

    alice = h.load_state(
        swap_id,
        "alice",
    )

    blocks = (
        int(alice["blake_timeout"])
        - int(
            h.blake_cli(
                "getblockcount"
            )
        )
    )

    if blocks > 0:
        h.mine_blake(blocks)

    h.swap_cmd(
        "refund-blake",
        swap_id,
        role="alice",
    )

    alice = h.load_state(
        swap_id,
        "alice",
    )

    txid = alice[
        "blake_refund_txid"
    ]

    blockhash = alice[
        "blake_refund_blockhash"
    ]

    h.blake_cli(
        "invalidateblock",
        blockhash,
    )

    try:
        wait_for_mempool(h.blake_cli, txid)

        proc = h.swap_cmd(
            "sync-settlement",
            swap_id,
            "--role",
            "alice",
            role="alice",
        )

        h.require(
            (
                "FINAL BLAKE REFUND "
                "PENDING AFTER REORG"
                in proc.stdout
            ),
            (
                "Alice did not report pending "
                "final refund:\n"
                + proc.stdout[-1600:]
            ),
        )

        state = h.load_state(
            swap_id,
            "alice",
        )

        h.require(
            state["state"]
            == "BLAKE_REFUNDED",
            "Alice incorrectly rolled "
            "BLAKE_REFUNDED backward while "
            "exact refund remained pending",
        )

        ok(
            "final BLAKE refund is treated as "
            "pending rather than silently final "
            "or prematurely rolled back"
        )

    finally:
        h.blake_cli(
            "reconsiderblock",
            blockhash,
        )



def test_final_blake_refund_reappears_after_rollback():
    banner(
        "REORG: FINAL BLAKE REFUND "
        "REAPPEARS AFTER DURABLE ROLLBACK"
    )

    swap_id = h.make_fresh_swap()
    print("swap:", swap_id)

    h.handshake(swap_id)
    h.fund_blake_and_sync(swap_id)
    h.fund_btc_and_sync(swap_id)

    bob = h.load_state(
        swap_id,
        "bob",
    )

    blocks = (
        int(bob["btc_timeout"])
        - int(h.btc_cli("getblockcount"))
    )

    if blocks > 0:
        h.mine_btc(blocks)

    h.swap_cmd(
        "refund-btc",
        swap_id,
        role="bob",
    )

    h.swap_cmd(
        "publish-btc-refunded",
        swap_id,
        role="bob",
    )

    h.swap_cmd(
        "receive-btc-refunded",
        swap_id,
        role="alice",
    )

    alice = h.load_state(
        swap_id,
        "alice",
    )

    blocks = (
        int(alice["blake_timeout"])
        - int(h.blake_cli("getblockcount"))
    )

    if blocks > 0:
        h.mine_blake(blocks)

    h.swap_cmd(
        "refund-blake",
        swap_id,
        role="alice",
    )

    alice = h.load_state(
        swap_id,
        "alice",
    )

    txid = alice["blake_refund_txid"]
    blockhash = alice["blake_refund_blockhash"]

    h.blake_cli(
        "invalidateblock",
        blockhash,
    )

    wait_for_mempool(h.blake_cli, txid)

    try:
        #
        # invalidateblock returns the exact old refund to mempool.
        #

        #
        # Model the authoritative durable rollback:
        # Bitcoin refund remains confirmed, while the final
        # BLAKE refund is no longer confirmed.
        #
        state = h.load_state(
            swap_id,
            "alice",
        )

        state["blake_reorg_refund_txid"] = txid
        state["blake_refund_txid"] = None
        state["blake_refund_blockhash"] = None
        state["state"] = "BTC_REFUNDED"

        state_path = (
            h.ALICE_DIR
            / f"{swap_id}.json"
        )

        state_path.write_text(
            json.dumps(
                state,
                indent=2,
            )
            + "\n"
        )

        proc = h.swap_cmd(
            "refund-blake",
            swap_id,
            role="alice",
            expect_ok=False,
        )

        text = output_of(proc)

        h.require(
            "BLAKE REFUND PENDING AFTER REORG"
            in text,
            (
                "reappeared refund was not recognized:\n"
                + text[-1600:]
            ),
        )

        after = h.load_state(
            swap_id,
            "alice",
        )

        h.require(
            after["state"] == "BTC_REFUNDED",
            "pending reorged refund advanced durable state",
        )

        h.require(
            after["blake_refund_txid"] == txid,
            "pending reorged refund txid was not restored",
        )

        h.require(
            after["blake_refund_blockhash"] is None,
            "pending reorged refund incorrectly has a blockhash",
        )

        ok(
            "wallet-rebroadcast final BLAKE refund "
            "is recognized without competing spend"
        )

    finally:
        h.blake_cli(
            "reconsiderblock",
            blockhash,
        )



def test_final_blake_refund_durable_rebroadcast_after_reorg_mempool_loss():
    banner(
        "REORG: FINAL BLAKE REFUND DURABLE REBROADCAST "
        "AFTER MEMPOOL LOSS"
    )

    swap_id = settle_happy_through_blake_refund()
    print("swap:", swap_id)

    alice = h.load_state(
        swap_id,
        "alice",
    )

    txid = alice["blake_refund_txid"]
    blockhash = alice["blake_refund_blockhash"]
    signed_hex = alice.get("blake_refund_hex")

    h.require(
        signed_hex,
        "final BLAKE refund has no durable signed transaction hex",
    )

    h.blake_cli(
        "invalidateblock",
        blockhash,
    )

    try:
        #
        # Model the durable rollback produced by reconciliation:
        # Bitcoin refund remains authoritative, while the final
        # BLAKE refund becomes only a recovery hint.
        #
        state = h.load_state(
            swap_id,
            "alice",
        )

        state["blake_reorg_refund_txid"] = txid
        state["blake_refund_txid"] = None
        state["blake_refund_blockhash"] = None
        state["state"] = "BTC_REFUNDED"

        state_path = (
            h.ALICE_DIR
            / f"{swap_id}.json"
        )

        state_path.write_text(
            json.dumps(
                state,
                indent=2,
            )
            + "\n"
        )

        #
        # Destroy the mempool copy created by invalidateblock and leave
        # Alice's signing wallet unloaded.
        #
        restart_local_blake_without_mempool()

        try:
            h.blake_cli(
                "getmempoolentry",
                txid,
            )
        except Exception:
            pass
        else:
            raise h.TestFailure(
                "reorged BLAKE refund unexpectedly survived mempool-loss restart"
            )

        loaded = h.blake_cli(
            "listwallets"
        )

        h.require(
            h.ALICE_WALLET not in loaded,
            "Alice BLAKE wallet unexpectedly loaded after restart",
        )

        proc = h.swap_cmd(
            "refund-blake",
            swap_id,
            role="alice",
        )

        output = output_of(proc)

        h.require(
            "BLAKE REFUND REBROADCAST FROM DURABLE STATE"
            in output,
            (
                "reorged refund did not use durable exact-tx recovery:\n"
                + output[-1600:]
            ),
        )

        h.require(
            "exact reorged BLAKE refund "
            "was rebroadcast from durable state"
            in output,
            (
                "reorged refund did not report durable reorg recovery:\n"
                + output[-1600:]
            ),
        )

        after = h.load_state(
            swap_id,
            "alice",
        )

        h.require(
            after["state"] == "BTC_REFUNDED",
            "durable reorg refund advanced final state before confirmation",
        )

        h.require(
            after["blake_refund_txid"] == txid,
            "durable reorg refund did not restore exact txid",
        )

        h.require(
            after["blake_refund_blockhash"] is None,
            "durable reorg refund incorrectly has a blockhash",
        )

        h.require(
            after.get("blake_refund_hex") == signed_hex,
            "durable reorg refund changed signed transaction hex",
        )

        h.require(
            after.get("blake_reorg_refund_txid") is None,
            "durable reorg refund hint was not consumed",
        )

        h.require(
            bool(
                h.blake_cli(
                    "getmempoolentry",
                    txid,
                )
            ),
            "exact reorged BLAKE refund was not restored to mempool",
        )

        ok(
            "final BLAKE refund survives reorg plus mempool loss "
            "without signing wallet"
        )

    finally:
        h.blake_cli(
            "reconsiderblock",
            blockhash,
        )

        h.ensure_test_wallets()



def test_funding_anchor_rejects_disconnected_block():
    banner(
        "REORG: FUNDING ANCHOR REJECTS "
        "DISCONNECTED BLOCK"
    )

    import swap_v2

    original_dispatch = swap_v2.chain_dispatch

    def fake_cli(*args):
        h.require(
            args[0] == "getrawtransaction",
            "funding anchor verifier made unexpected RPC call",
        )

        return {
            "txid": "11" * 32,
            "in_active_chain": False,
            "confirmations": 1,
        }

    def fake_dispatch(chain):
        h.require(
            chain == "blake",
            "funding anchor test used unexpected chain",
        )

        return {
            "cli": fake_cli,
        }

    swap_v2.chain_dispatch = fake_dispatch

    try:
        try:
            swap_v2.verify_confirmed_funding_anchor(
                object(),
                "blake",
                "11" * 32,
                0,
                "22" * 32,
            )
        except RuntimeError as e:
            h.require(
                "not on the active chain" in str(e),
                "disconnected funding anchor failed "
                "for unexpected reason",
            )
        else:
            raise h.TestFailure(
                "disconnected funding block was accepted"
            )

        ok(
            "funding anchor rejects disconnected "
            "block before state advancement"
        )

    finally:
        swap_v2.chain_dispatch = original_dispatch


def main():
    global FAIL

    started = time.time()

    h.preflight()
    ok("preflight")

    tests = [
        (
            "DISCONNECTED FUNDING ANCHOR",
            test_funding_anchor_rejects_disconnected_block,
        ),
        (
            "BLAKE FUNDING REORG",
            test_blake_funding_reorg,
        ),
        (
            "BTC FUNDING REORG",
            test_btc_funding_reorg,
        ),
        (
            "WRONG-BRANCH BTC REFUND ANNOUNCEMENT",
            test_receive_btc_refund_rejects_claim_branch,
        ),
        (
            "STALE BTC CLAIM ANNOUNCEMENT",
            test_receive_btc_claim_rejects_reorged_announcement,
        ),
        (
            "STALE BTC REFUND ANNOUNCEMENT",
            test_receive_btc_refund_rejects_reorged_announcement,
        ),
        (
            "BTC CLAIM REORG",
            test_btc_claim_reorg,
        ),
        (
            "BTC REFUND REORG",
            test_btc_refund_reorg,
        ),
        (
            "STALE BLAKE CLAIM ANNOUNCEMENT",
            test_receive_blake_claim_rejects_reorged_announcement,
        ),
        (
            "FINAL BLAKE CLAIM REORG",
            test_final_blake_claim_pending_reorg,
        ),
        (
            "FINAL BLAKE CLAIM REAPPEARS",
            test_final_blake_claim_reappears_after_rollback,
        ),
        (
            "FINAL BLAKE CLAIM DURABLE REBROADCAST",
            test_final_blake_claim_durable_rebroadcast_after_reorg_mempool_loss,
        ),
        (
            "FINAL BLAKE REFUND REORG",
            test_final_blake_refund_pending_reorg,
        ),
        (
            "FINAL BLAKE REFUND REAPPEARS",
            test_final_blake_refund_reappears_after_rollback,
        ),
        (
            "FINAL BLAKE REFUND DURABLE REBROADCAST",
            test_final_blake_refund_durable_rebroadcast_after_reorg_mempool_loss,
        ),
    ]

    try:
        for name, fn in tests:
            restore_blake_node_if_down()
            h.ensure_test_wallets()

            try:
                fn()
            except Exception as e:
                text = str(e)

                if (
                    "Could not connect" in text
                    or "BLAKE daemon did not" in text
                ):
                    try:
                        restore_blake_node_if_down()
                        fn()
                        continue
                    except Exception as retry_error:
                        e = retry_error

                fail(
                    name,
                    str(e),
                )
    finally:
        try:
            restore_blake_node_if_down()
        except Exception as e:
            print(
                "BLAKE node was not restored after reorg tests:",
                e,
            )

    elapsed = time.time() - started

    banner("REORG SAFETY SUMMARY")
    print("passes:  ", PASS)
    print("failures:", FAIL)
    print(f"elapsed:  {elapsed:.1f}s")

    for name, detail in FAILED:
        print("FAILED TEST:", name)
        lines = detail.splitlines()
        print("\n".join(lines[-12:]))
    print()
    print(
        "Local regtest only. "
        "File transport only."
    )

    return 1 if FAIL else 0


if __name__ == "__main__":
    raise SystemExit(
        main()
    )
