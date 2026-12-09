#!/usr/bin/env python3
"""
Mainnet blake-for-btc settlement gate, with no chain nodes.

Proves the opt-in, the reverse refusal, and that regtest does not grow
a new refusal. Chain CLIs are /bin/false so a command that reaches RPC
fails closed instead of talking to a node.
"""

from __future__ import annotations

import json
import os
import subprocess
import sys
import tempfile
from pathlib import Path

ROOT = Path(__file__).resolve().parents[1]
ENGINE = ROOT / "src" / "swap_v2.py"
PYTHON = sys.executable
SWAP_ID = "abc123def456"
MATCH_ID = "ab" * 32

PASS = 0
FAIL = 0


def ok(name):
    global PASS
    PASS += 1
    print(f"PASS  {name}")


def fail(name, detail):
    global FAIL
    FAIL += 1
    print(f"FAIL  {name}")
    print(detail)


def check(name, condition, detail=""):
    if condition:
        ok(name)
    else:
        fail(name, detail)


def run_engine(network, args, state, extra=None):
    env = os.environ.copy()

    for name in list(env):
        if name.startswith("BLAKE_SWAP_"):
            env.pop(name)

    env["BLAKE_SWAP_BLAKE_NETWORK"] = network
    env["BLAKE_SWAP_STATE_DIR"] = str(state)
    env["BLAKE_SWAP_BLAKE_CLI"] = "/bin/false"
    env["BLAKE_SWAP_BTC_CLI"] = "/bin/false"

    if extra:
        env.update(extra)

    return subprocess.run(
        [PYTHON, str(ENGINE), *args],
        cwd=ROOT,
        env=env,
        capture_output=True,
        text=True,
    )


def combined(result):
    return result.stdout + "\n" + result.stderr


def run_probe(network, source, extra=None):
    env = os.environ.copy()

    for name in list(env):
        if name.startswith("BLAKE_SWAP_"):
            env.pop(name)

    env["BLAKE_SWAP_BLAKE_NETWORK"] = network
    env["BLAKE_SWAP_BLAKE_CLI"] = "/bin/false"
    env["BLAKE_SWAP_BTC_CLI"] = "/bin/false"
    env["PYTHONPATH"] = str(ROOT / "src")

    if extra:
        env.update(extra)

    return subprocess.run(
        [PYTHON, "-c", source],
        cwd=ROOT,
        env=env,
        capture_output=True,
        text=True,
    )


SPEND_COMMANDS = (
    ["fund"],
    ["fund-blake", SWAP_ID],
    ["fund-btc", SWAP_ID],
    ["claim-btc", SWAP_ID],
    ["claim-blake", SWAP_ID],
    ["refund-btc", SWAP_ID],
    ["refund-blake", SWAP_ID],
    ["resume"],
    ["run", SWAP_ID],
)

OPT_IN = "BLAKE_SWAP_MAINNET_BLAKE_FOR_BTC"


def test_opt_in_required(state):
    for args in SPEND_COMMANDS:
        refused = run_engine("main", args, state)
        text = combined(refused)
        check(
            f"mainnet {' '.join(args)} refused without opt-in",
            refused.returncode == 2
            and "Mainnet blake-for-btc settlement is disabled" in text
            and OPT_IN in text,
            text,
        )


def test_opt_in_reaches_the_command(state):
    """
    Past the gate, a missing swap is the ordinary error. That is the
    signal the allowlist accepted the command. No node is contacted.
    """
    allowed_args = (
        ["fund-blake", SWAP_ID],
        ["fund-btc", SWAP_ID],
        ["claim-btc", SWAP_ID],
        ["claim-blake", SWAP_ID],
        ["refund-btc", SWAP_ID],
        ["refund-blake", SWAP_ID],
        ["run", SWAP_ID],
    )

    for args in allowed_args:
        result = run_engine(
            "main",
            args,
            state,
            {OPT_IN: "1"},
        )
        text = combined(result)
        check(
            f"mainnet {' '.join(args)} passes the gate with opt-in",
            result.returncode != 0
            and "No swap found" in text
            and "settlement is disabled" not in text
            and "not authorized" not in text,
            text,
        )


def test_regtest_unchanged(state):
    for args in (
        ["fund-blake", SWAP_ID],
        ["claim-btc", SWAP_ID],
        ["refund-btc", SWAP_ID],
        ["claim-blake", SWAP_ID],
        ["refund-blake", SWAP_ID],
    ):
        result = run_engine("regtest", args, state)
        text = combined(result)
        check(
            f"regtest {' '.join(args)} is not mainnet-gated",
            "settlement is disabled" not in text
            and "not authorized" not in text
            and "No swap found" in text
            and "Reverse mainnet" not in text,
            text,
        )


def test_reverse_commands_stay_refused(state):
    extra = {
        OPT_IN: "1",
        "BLAKE_SWAP_MAINNET_NEGOTIATION": "1",
        "BLAKE_SWAP_MAINNET_PUBLICATION": "1",
    }

    for args in (
        ["accept-reverse-market-match", MATCH_ID],
        ["accept-reverse-swap-offer", MATCH_ID],
    ):
        result = run_engine("main", args, state, extra)
        text = combined(result)
        check(
            f"mainnet {' '.join(args[:1])} stays refused",
            result.returncode == 2
            and "Reverse mainnet acceptance is not enabled yet" in text,
            text,
        )

    published = run_engine(
        "main",
        [
            "publish-market-offer",
            "--blake", "1",
            "--sats", "100000",
            "--minutes", "30",
            "--direction", "btc-for-blake",
        ],
        state,
        extra,
    )
    text = combined(published)
    check(
        "mainnet reverse publication stays refused",
        published.returncode == 2
        and "Reverse mainnet publication is not enabled yet" in text,
        text,
    )

    forward = run_engine(
        "main",
        [
            "publish-market-offer",
            "--blake", "1",
            "--sats", "100000",
            "--minutes", "30",
            "--direction", "blake-for-btc",
        ],
        state,
        extra,
    )
    text = combined(forward)
    check(
        "blake-for-btc publication still requires the journal",
        forward.returncode == 2
        and "Mainnet publication requires a durable request journal" in text
        and "Reverse mainnet" not in text,
        text,
    )


def test_reverse_binding_blocks_spend(state):
    directory = Path(state) / "market-match-bindings"
    directory.mkdir(parents=True, exist_ok=True)
    path = directory / f"{SWAP_ID}.json"
    path.write_text(json.dumps({
        "version": 2,
        "direction": "btc-for-blake",
        "swap_id": SWAP_ID,
        "maker_role": "bob",
    }))

    blocked = run_engine(
        "main",
        ["fund-blake", SWAP_ID],
        state,
        {OPT_IN: "1"},
    )
    text = combined(blocked)
    check(
        "mainnet refuses a recorded btc-for-blake swap",
        blocked.returncode == 2
        and "Reverse mainnet settlement is not enabled" in text
        and "No swap found" not in text,
        text,
    )

    regtest = run_engine(
        "regtest",
        ["fund-blake", SWAP_ID],
        state,
    )
    text = combined(regtest)
    check(
        "regtest does not apply the reverse settlement gate",
        "Reverse mainnet settlement is not enabled" not in text
        and "No swap found" in text,
        text,
    )

    path.write_text(json.dumps({
        "version": 1,
        "swap_id": SWAP_ID,
        "first_match_id": MATCH_ID,
    }))

    forward = run_engine(
        "main",
        ["claim-btc", SWAP_ID],
        state,
        {OPT_IN: "1"},
    )
    text = combined(forward)
    check(
        "a forward binding is not treated as reverse",
        "Reverse mainnet settlement is not enabled" not in text
        and "No swap found" in text,
        text,
    )


def test_other_commands_stay_closed(state):
    result = run_engine(
        "main",
        ["status"],
        state,
        {OPT_IN: "1"},
    )
    text = combined(result)
    check(
        "unlisted mainnet commands stay unauthorized",
        result.returncode == 2
        and "Mainnet command is not authorized" in text,
        text,
    )


def test_auto_mine_and_reverse_helper(state):
    probe = r"""
import swap_v2
try:
    print("AUTO", swap_v2.auto_mine_enabled())
except swap_v2.ChainConfigurationError as exc:
    print("AUTO-REFUSED", exc)
try:
    swap_v2.refuse_mainnet_reverse()
    print("REVERSE-OPEN")
except swap_v2.ChainConfigurationError as exc:
    print("REVERSE-REFUSED", exc)
"""
    regtest = run_probe("regtest", probe, {
        "BLAKE_SWAP_STATE_DIR": str(state),
    })
    text = combined(regtest)
    check(
        "regtest auto-mine still defaults on",
        regtest.returncode == 0 and "AUTO True" in text,
        text,
    )
    check(
        "regtest reverse helper does not refuse",
        "REVERSE-OPEN" in text,
        text,
    )

    main_default = run_probe("main", probe, {
        "BLAKE_SWAP_STATE_DIR": str(state),
    })
    text = combined(main_default)
    check(
        "mainnet auto-mine defaults off",
        main_default.returncode == 0 and "AUTO False" in text,
        text,
    )
    check(
        "mainnet reverse helper refuses",
        "REVERSE-REFUSED" in text
        and "Reverse mainnet acceptance is not enabled yet" in text,
        text,
    )

    explicit = run_probe("main", probe, {
        "BLAKE_SWAP_STATE_DIR": str(state),
        "BLAKE_SWAP_AUTO_MINE": "1",
    })
    text = combined(explicit)
    check(
        "explicit mainnet auto-mine is refused",
        "AUTO-REFUSED" in text
        and "BLAKE_SWAP_AUTO_MINE must be 0 on mainnet" in text,
        text,
    )

    early = run_engine(
        "main",
        ["claim-btc", SWAP_ID],
        state,
        {OPT_IN: "1", "BLAKE_SWAP_AUTO_MINE": "1"},
    )
    text = combined(early)
    check(
        "explicit auto-mine stops before the swap is loaded",
        early.returncode == 2
        and "BLAKE_SWAP_AUTO_MINE must be 0 on mainnet" in text
        and "No swap found" not in text,
        text,
    )


def test_settlement_firewall(state):
    probe = r"""
import swap_v2
calls = []

def capture(label, cmd, stdin_text=None, method=None):
    calls.append(method)
    return "ok"

swap_v2.run_chain_cli = capture
swap_v2._MAINNET_SETTLEMENT_ACTIVE = False
print(swap_v2._call_chain_cli(
    "Bitcoin", ["bitcoin-cli"], None, ["generatetoaddress", 1, "addr"]
))
print("UNGUARDED", calls)

swap_v2._MAINNET_SETTLEMENT_ACTIVE = True
try:
    swap_v2._call_chain_cli(
        "Bitcoin", ["bitcoin-cli"], None, ["generatetoaddress", 1, "addr"]
    )
    print("MINE-ALLOWED")
except swap_v2.ChainConfigurationError as exc:
    print("MINE-BLOCKED", exc)

try:
    swap_v2._call_chain_cli(
        "Bitcoin", ["bitcoin-cli"], "other-wallet",
        ["sendtoaddress", "addr", 1],
    )
    print("FOREIGN-SEND-ALLOWED")
except swap_v2.ChainConfigurationError as exc:
    print("FOREIGN-SEND-BLOCKED", exc)

print(swap_v2._call_chain_cli(
    "Bitcoin", ["bitcoin-cli"], swap_v2.BTC_WALLET,
    ["sendtoaddress", "addr", 1],
))
print("OWN-SEND", calls)
print(swap_v2._call_chain_cli(
    "BLAKE", ["bitcoin-cli"], None, ["getblockcount"]
))
print("READ", calls)
"""
    result = run_probe("regtest", probe, {
        "BLAKE_SWAP_STATE_DIR": str(state),
    })
    text = combined(result)
    check(
        "settlement firewall blocks mining and a foreign send",
        result.returncode == 0
        and "UNGUARDED ['generatetoaddress']" in text
        and "MINE-BLOCKED" in text
        and "generatetoaddress" in text
        and "FOREIGN-SEND-BLOCKED" in text
        and "OWN-SEND" in text
        and "sendtoaddress" in text
        and "READ" in text
        and "getblockcount" in text,
        text,
    )


def test_preflight_paths_are_configurable():
    script = ROOT / "scripts" / "mainnet-preflight"
    text = script.read_text()
    check(
        "preflight checkpoint values are unchanged",
        "961640" in text
        and "00000000000000000001d82da6ecccf08e07afa383f9212b0e1b95cc72430c00" in text
        and "0000000000000050c1e5f69672f459293be14f46e5a494e7a8c8541396f18eeb" in text
        and "Downloads/bitcoin-31.1/bin/bitcoin-cli" in text
        and "bitcoin-blake-rc2/build-rc2/bin/bitcoin-cli" in text
        and "blake-mainnet/data" in text,
        "checkpoint or default path literals missing",
    )

    overridden = subprocess.run(
        [PYTHON, str(script)],
        cwd=ROOT,
        env={
            "HOME": os.environ.get("HOME", "/tmp"),
            "PATH": os.environ.get("PATH", "/usr/bin"),
            "BLAKE_SWAP_PREFLIGHT_BTC_CLI": "/bin/false",
            "BLAKE_SWAP_PREFLIGHT_BTC_DATADIR": "/tmp",
            "BLAKE_SWAP_PREFLIGHT_BTC_RPC_ARGS": "",
            "BLAKE_SWAP_PREFLIGHT_BLAKE_CLI": "/bin/false",
            "BLAKE_SWAP_PREFLIGHT_BLAKE_DATADIR": "/tmp",
            "BLAKE_SWAP_PREFLIGHT_BLAKE_RPC_ARGS": "",
        },
        capture_output=True,
        text=True,
    )
    text = combined(overridden)
    check(
        "preflight uses the configured CLIs",
        overridden.returncode != 0
        and "/bin/false" in text
        and "Downloads/bitcoin-31.1" not in text,
        text,
    )

    defaulted = subprocess.run(
        [PYTHON, str(script)],
        cwd=ROOT,
        env={
            "HOME": os.environ.get("HOME", "/tmp"),
            "PATH": os.environ.get("PATH", "/usr/bin"),
        },
        capture_output=True,
        text=True,
    )
    text = combined(defaulted)
    check(
        "preflight keeps the historical Bitcoin CLI default",
        defaulted.returncode != 0
        and "Downloads/bitcoin-31.1/bin/bitcoin-cli" in text,
        text,
    )


def test_publication_journal_and_recovery_signer(state):
    """
    Cover the publication journal and the explicit recovery signer.

    Both are on the mainnet fund/refund path and otherwise stay almost
    unexecuted under the regtest suite.
    """
    sys.path.insert(0, str(ROOT / "src"))
    import publication_journal
    import swap_v2

    journal = Path(state) / "journal"
    request_id = "ab" * 16
    terms = {"operation": "publish", "direction": "blake-for-btc"}
    event = {
        "id": "cd" * 32,
        "pubkey": "11" * 32,
        "content": "{}",
    }

    def write_json(path, data, mode=0o600, fsync_directory=False):
        path.write_text(json.dumps(data))
        path.chmod(mode)

    def verify_event(item):
        if item.get("id") != event["id"]:
            raise RuntimeError("bad event")

    created = publication_journal.prepare_publication(
        journal,
        request_id,
        terms,
        build_event=lambda: event,
        verify_event=verify_event,
        write_json=write_json,
    )
    again = publication_journal.prepare_publication(
        journal,
        request_id,
        terms,
        build_event=lambda: (_ for _ in ()).throw(
            AssertionError("rebuilt")
        ),
        verify_event=verify_event,
        write_json=write_json,
    )
    check(
        "journal reuses the same request",
        again["event"] == created["event"] == event,
    )

    try:
        publication_journal.prepare_publication(
            journal,
            request_id,
            {"operation": "other"},
            build_event=lambda: event,
            verify_event=verify_event,
            write_json=write_json,
        )
    except RuntimeError as exc:
        check(
            "journal refuses a reused request id",
            "different terms" in str(exc),
            str(exc),
        )
    else:
        fail("journal refuses a reused request id", "no error")

    marked = publication_journal.mark_publication(
        journal,
        request_id,
        event["id"],
        "uncertain",
        write_json=write_json,
    )
    acked = publication_journal.mark_publication(
        journal,
        request_id,
        event["id"],
        "acknowledged",
        write_json=write_json,
    )
    sticky = publication_journal.mark_publication(
        journal,
        request_id,
        event["id"],
        "uncertain",
        write_json=write_json,
    )
    check(
        "journal acknowledgement is sticky",
        marked["status"] == "uncertain"
        and acked["status"] == "acknowledged"
        and sticky["status"] == "acknowledged",
    )

    try:
        publication_journal.prepare_publication(
            journal,
            "zz",
            terms,
            build_event=lambda: event,
            verify_event=verify_event,
            write_json=write_json,
        )
    except ValueError:
        ok("journal rejects a bad request id")
    else:
        fail("journal rejects a bad request id", "no error")

    link = journal / f"{'ee' * 16}.json"
    link.symlink_to(journal / f"{request_id}.json")
    try:
        publication_journal.prepare_publication(
            journal,
            "ee" * 16,
            terms,
            build_event=lambda: event,
            verify_event=verify_event,
            write_json=write_json,
        )
    except RuntimeError as exc:
        check(
            "journal refuses a symlinked record",
            "Invalid journal record" in str(exc),
            str(exc),
        )
    else:
        fail("journal refuses a symlinked record", "no error")

    try:
        publication_journal.mark_publication(
            journal, request_id, event["id"], "nope",
            write_json=write_json,
        )
    except ValueError:
        ok("journal rejects a bad status")
    else:
        fail("journal rejects a bad status", "no error")

    try:
        publication_journal.mark_publication(
            journal, "ff" * 16, event["id"], "uncertain",
            write_json=write_json,
        )
    except RuntimeError as exc:
        check(
            "journal refuses a missing record",
            "missing" in str(exc),
            str(exc),
        )
    else:
        fail("journal refuses a missing record", "no error")

    try:
        publication_journal.mark_publication(
            journal, request_id, "00" * 32, "uncertain",
            write_json=write_json,
        )
    except RuntimeError as exc:
        check(
            "journal refuses an event id mismatch",
            "mismatch" in str(exc),
            str(exc),
        )
    else:
        fail("journal refuses an event id mismatch", "no error")

    pubkey = "02" + "ab" * 32
    unsigned = "psbt-unsigned"
    signed = "psbt-signed"
    tx = {"vout": [{"n": 0}]}
    before = {
        "tx": tx,
        "inputs": [{
            "witness_utxo": {"amount": 1},
            "witness_script": "script",
        }],
    }
    after = {
        "tx": tx,
        "inputs": [{
            "witness_utxo": {"amount": 1},
            "witness_script": "script",
            "partial_signatures": {pubkey: "sig"},
        }],
    }

    def signer_cli(method, *args, wallet=None):
        if method == "getwalletinfo":
            return {"private_keys_enabled": True}
        if method == "getdescriptorinfo":
            return {"descriptor": "wpkh(key)"}
        if method == "deriveaddresses":
            return ["bcrt1qrecovery"]
        if method == "getaddressinfo":
            return {
                "ismine": True,
                "iswatchonly": False,
                "pubkey": pubkey,
            }
        if method == "decodepsbt":
            return before if args[0] == unsigned else after
        raise AssertionError(method)

    saved = (
        swap_v2.btc_cli,
        swap_v2.blake_cli,
        swap_v2.sign_wallet_psbt,
        os.environ.get("BLAKE_SWAP_RECOVERY_SWAP_ID"),
        os.environ.get("BLAKE_SWAP_RECOVERY_SIGNER_CHAIN"),
        os.environ.get("BLAKE_SWAP_RECOVERY_SIGNER_WALLET"),
    )
    swap = swap_v2.Swap(
        swap_id="abc123def456",
        state="BTC_FUNDED",
        created_at=1,
        btc_sats=25000,
        secret_hex=None,
        secret_hash="11" * 32,
        blake_timeout=200,
        btc_timeout=100,
        blake_amount_base_units=100000,
        btc_bob_pub=pubkey,
    )

    try:
        swap_v2.btc_cli = signer_cli
        swap_v2.blake_cli = signer_cli
        swap_v2.sign_wallet_psbt = (
            lambda cli, psbt, wallet: {"psbt": signed}
        )
        os.environ["BLAKE_SWAP_RECOVERY_SWAP_ID"] = swap.swap_id
        os.environ["BLAKE_SWAP_RECOVERY_SIGNER_CHAIN"] = "btc"
        os.environ["BLAKE_SWAP_RECOVERY_SIGNER_WALLET"] = "recover"
        result = swap_v2.sign_refund_psbt(swap, "btc", unsigned)
        check(
            "recovery signer signs one refund",
            result["psbt"] == signed,
        )

        os.environ["BLAKE_SWAP_RECOVERY_SIGNER_CHAIN"] = ""
        try:
            swap_v2.sign_refund_psbt(swap, "btc", unsigned)
        except RuntimeError as exc:
            check(
                "incomplete recovery signer is refused",
                "Incomplete" in str(exc),
                str(exc),
            )
        else:
            fail("incomplete recovery signer is refused", "no error")
    finally:
        swap_v2.btc_cli, swap_v2.blake_cli, swap_v2.sign_wallet_psbt = (
            saved[0],
            saved[1],
            saved[2],
        )
        for name, value in (
            ("BLAKE_SWAP_RECOVERY_SWAP_ID", saved[3]),
            ("BLAKE_SWAP_RECOVERY_SIGNER_CHAIN", saved[4]),
            ("BLAKE_SWAP_RECOVERY_SIGNER_WALLET", saved[5]),
        ):
            if value is None:
                os.environ.pop(name, None)
            else:
                os.environ[name] = value


def test_mainnet_rpc_firewalls():
    sys.path.insert(0, str(ROOT / "src"))
    import swap_v2

    swap_v2.guard_mainnet_negotiation_rpc(
        "Bitcoin", None, ["getblockcount"],
    )
    swap_v2.guard_mainnet_negotiation_rpc(
        "Bitcoin", None, ["estimatesmartfee"],
    )
    swap_v2.guard_mainnet_negotiation_rpc(
        "BLAKE", None, ["getblockhash"],
    )
    swap_v2.guard_mainnet_negotiation_rpc(
        "Bitcoin",
        swap_v2.BTC_WALLET,
        ["getnewaddress"],
    )
    swap_v2.guard_mainnet_negotiation_rpc(
        "BLAKE",
        swap_v2.BLAKE_WALLET,
        ["getaddressinfo"],
    )

    blocked = 0
    for label, wallet, args in (
        ("other", None, ["getblockcount"]),
        ("BLAKE", None, ["estimatesmartfee"]),
        ("Bitcoin", "other-wallet", ["getnewaddress"]),
        ("Bitcoin", swap_v2.BTC_WALLET, ["sendtoaddress"]),
    ):
        try:
            swap_v2.guard_mainnet_negotiation_rpc(label, wallet, args)
        except swap_v2.ChainConfigurationError:
            blocked += 1
    check(
        "negotiation RPC firewall allows reads and blocks the rest",
        blocked == 4,
        str(blocked),
    )

    swap_v2.guard_discovery_filter_scan(
        None,
        [
            "scanblocks",
            "start",
            '["addr(bcrt1qexample)"]',
            1,
            2,
            "basic",
        ],
    )
    refused = 0
    for wallet, args in (
        (None, ["getblockcount"]),
        ("wallet", [
            "scanblocks", "start", "[]", 1, 2, "basic",
        ]),
        (None, [
            "scanblocks", "start", "not-json", 1, 2, "basic",
        ]),
        (None, [
            "scanblocks", "start", '["notaddr"]', 1, 2, "basic",
        ]),
    ):
        try:
            swap_v2.guard_discovery_filter_scan(wallet, args)
        except swap_v2.ChainConfigurationError:
            refused += 1
        else:
            if args and args[0] == "scanblocks":
                refused -= 1
    check(
        "discovery scan firewall accepts one address and refuses the rest",
        refused == 3,
        str(refused),
    )


def test_mainnet_preflight_command():
    sys.path.insert(0, str(ROOT / "src"))
    import swap_v2

    btc_hash = (
        "00000000000000000001d82da6ecccf08e07afa383f9212b0e1b95cc72430c00"
    )
    blake_hash = (
        "0000000000000050c1e5f69672f459293be14f46e5a494e7a8c8541396f18eeb"
    )

    def fake(expected_hash, info):
        def cli(method, *args, wallet=None):
            if method == "getblockchaininfo":
                return info
            if method == "getblockhash":
                return expected_hash
            raise AssertionError(method)
        return cli

    ready = {
        "chain": "main",
        "initialblockdownload": False,
        "blocks": 1_000_000,
    }
    saved = (
        swap_v2.BLAKE_NETWORK,
        swap_v2.btc_cli,
        swap_v2.blake_cli,
    )

    def expect_error(fragment):
        try:
            swap_v2.command_mainnet_preflight(None)
        except swap_v2.ChainConfigurationError as exc:
            return fragment in str(exc)
        return False

    try:
        swap_v2.BLAKE_NETWORK = "regtest"
        check(
            "mainnet-preflight requires the main network",
            expect_error("requires BLAKE_SWAP_BLAKE_NETWORK=main"),
        )

        swap_v2.BLAKE_NETWORK = "main"
        swap_v2.btc_cli = fake(btc_hash, ready)
        swap_v2.blake_cli = fake(blake_hash, ready)
        swap_v2.command_mainnet_preflight(None)
        ok("mainnet-preflight accepts both checkpoints")

        swap_v2.btc_cli = fake(
            btc_hash,
            {**ready, "chain": "test"},
        )
        check(
            "mainnet-preflight rejects a non-main chain",
            expect_error("not mainnet"),
        )

        swap_v2.btc_cli = fake(
            btc_hash,
            {**ready, "initialblockdownload": True},
        )
        check(
            "mainnet-preflight rejects IBD",
            expect_error("not completed IBD"),
        )

        swap_v2.btc_cli = fake(
            btc_hash,
            {**ready, "blocks": 10},
        )
        check(
            "mainnet-preflight rejects a short chain",
            expect_error("below checkpoint height"),
        )

        swap_v2.btc_cli = fake("00" * 32, ready)
        check(
            "mainnet-preflight rejects a checkpoint mismatch",
            expect_error("checkpoint mismatch"),
        )
    finally:
        (
            swap_v2.BLAKE_NETWORK,
            swap_v2.btc_cli,
            swap_v2.blake_cli,
        ) = saved


def test_reverse_calls_are_wired():
    text = ENGINE.read_text()
    problems = []

    for name in (
        "def accept_reverse_market_take(",
        "def command_accept_reverse_market_match(",
        "def command_accept_reverse_swap_offer(",
    ):
        body = text.split(name, 1)[1].split("\ndef ", 1)[0]
        if "refuse_mainnet_reverse()" not in body:
            problems.append(name)

    publish = text.split(
        "def command_publish_market_offer(", 1
    )[1].split("\ndef ", 1)[0]

    if "Reverse mainnet publication is not enabled yet" not in publish:
        problems.append("publish-market-offer")

    for name in (
        "def command_fund_blake(",
        "def command_fund_btc(",
        "def command_claim_btc(",
        "def command_claim_blake(",
        "def command_refund_btc(",
        "def command_refund_blake(",
    ):
        body = text.split(name, 1)[1].split("\ndef ", 1)[0]
        if "guard_mainnet_spend(" not in body:
            problems.append(name)

    check(
        "reverse and spend commands call the mainnet guards",
        not problems,
        "\n".join(problems),
    )


def main():
    print()
    print("=" * 72)
    print("MAINNET BLAKE-FOR-BTC GATE")
    print("=" * 72)
    print()

    with tempfile.TemporaryDirectory(prefix="blake-mainnet-gate-") as state:
        state_path = Path(state)
        test_opt_in_required(state_path)
        test_opt_in_reaches_the_command(state_path)
        test_regtest_unchanged(state_path)
        test_reverse_commands_stay_refused(state_path)
        test_reverse_binding_blocks_spend(state_path)
        test_other_commands_stay_closed(state_path)
        test_auto_mine_and_reverse_helper(state_path)
        test_settlement_firewall(state_path)
        test_publication_journal_and_recovery_signer(state_path)
        test_mainnet_rpc_firewalls()
        test_mainnet_preflight_command()

    test_preflight_paths_are_configurable()
    test_reverse_calls_are_wired()

    print()
    print("=" * 72)
    print("MAINNET BLAKE-FOR-BTC GATE SUMMARY")
    print("=" * 72)
    print(f"passes:  {PASS}")
    print(f"failures:{FAIL}")
    print()
    print("No mainnet or regtest nodes were contacted.")

    return 1 if FAIL else 0


if __name__ == "__main__":
    raise SystemExit(main())
