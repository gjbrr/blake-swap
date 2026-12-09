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


def test_journaled_publication_and_reverse_records(state):
    """
    The journaled publish path and the unreadable-record refusals.

    These decide whether a mainnet offer is republished and whether a
    spend proceeds when the local direction cannot be read.
    """
    sys.path.insert(0, str(ROOT / "src"))
    import fee_policy
    import swap_timeout_policy
    import swap_v2
    import swap_wire
    from coincurve import PrivateKey

    key = PrivateKey()
    key_path = Path(state) / "participant.key"
    key_path.write_text(key.secret.hex() + "\n")
    saved_env = os.environ.get("BLAKE_SWAP_PARTICIPANT_KEY_FILE")
    os.environ["BLAKE_SWAP_PARTICIPANT_KEY_FILE"] = str(key_path)

    published = []

    async def publish_same(event):
        published.append(event["id"])
        return event["id"]

    async def publish_other(event):
        return "00" * 32

    saved = (
        swap_v2.nostr_publish_event,
        swap_v2._MAINNET_PUBLICATION_COMMAND,
        swap_v2.BASE_SWAP_DIR,
    )

    def publication_args(**kwargs):
        return type("Args", (), kwargs)()

    try:
        swap_v2.nostr_publish_event = publish_same

        try:
            swap_v2.publish_market_event_with_journal(
                publication_args(request_id="ab" * 16, journal_dir=None),
                {},
                lambda: None,
            )
        except ValueError as exc:
            check(
                "a request id requires a journal directory",
                "supplied together" in str(exc),
                str(exc),
            )
        else:
            fail("a request id requires a journal directory", "no error")

        swap_v2._MAINNET_PUBLICATION_COMMAND = "publish-market-offer"
        try:
            swap_v2.publish_market_event_with_journal(
                publication_args(request_id=None, journal_dir=None),
                {},
                lambda: None,
            )
        except swap_v2.ChainConfigurationError as exc:
            check(
                "mainnet publication without a journal is refused",
                "durable request journal" in str(exc),
                str(exc),
            )
        else:
            fail(
                "mainnet publication without a journal is refused",
                "no error",
            )
        swap_v2._MAINNET_PUBLICATION_COMMAND = None

        offer, message = swap_v2.build_market_offer_v2_event(
            1,
            100_000,
            60,
            "blake-for-btc",
        )
        direct_id, direct_event = (
            swap_v2.publish_market_event_with_journal(
                publication_args(request_id=None, journal_dir=None),
                {},
                lambda: offer,
            )
        )
        check(
            "an unjournaled offer publishes once",
            direct_id == offer["id"] and direct_event is offer,
        )

        journal = str(Path(state) / "offer-journal")
        terms = {
            "operation": "publish",
            "direction": message["direction"],
            "blake_amount": message["blake_amount"],
            "btc_sats": message["btc_sats"],
            "minutes": 60,
        }
        published.clear()
        event_id, stored = swap_v2.publish_market_event_with_journal(
            publication_args(
                request_id="11" * 16,
                journal_dir=journal,
            ),
            terms,
            lambda: offer,
        )
        check(
            "a journaled offer is published and acknowledged",
            event_id == offer["id"]
            and stored["id"] == offer["id"]
            and published == [offer["id"]],
        )

        published.clear()
        again_id, _again = swap_v2.publish_market_event_with_journal(
            publication_args(
                request_id="11" * 16,
                journal_dir=journal,
            ),
            terms,
            lambda: (_ for _ in ()).throw(AssertionError("rebuilt")),
        )
        check(
            "an acknowledged offer is not republished",
            again_id == offer["id"] and published == [],
        )

        try:
            swap_v2.publish_market_event_with_journal(
                publication_args(
                    request_id="22" * 16,
                    journal_dir=journal,
                ),
                {**terms, "btc_sats": 1},
                lambda: offer,
            )
        except RuntimeError as exc:
            check(
                "journaled offer terms must match the event",
                "terms mismatch" in str(exc),
                str(exc),
            )
        else:
            fail("journaled offer terms must match the event", "no error")

        other = PrivateKey()

        def signed(private_key, payload, created_at):
            pubkey = private_key.public_key.format(
                compressed=True
            )[1:].hex()
            event = {
                "pubkey": pubkey,
                "created_at": int(created_at),
                "kind": 1,
                "tags": [["t", "blake-swap-market"]],
                "content": json.dumps(
                    payload,
                    separators=(",", ":"),
                    sort_keys=True,
                ),
            }
            event_id_bytes = swap_v2.nostr_event_id(event)
            event["id"] = event_id_bytes.hex()
            event["sig"] = private_key.sign_schnorr(
                event_id_bytes
            ).hex()
            return event

        foreign = signed(other, message, message["created_at"])
        try:
            swap_v2.publish_market_event_with_journal(
                publication_args(
                    request_id="33" * 16,
                    journal_dir=journal,
                ),
                terms,
                lambda: foreign,
            )
        except RuntimeError as exc:
            check(
                "a journal event from another key is refused",
                "another participant" in str(exc),
                str(exc),
            )
        else:
            fail("a journal event from another key is refused", "no error")

        expired_message = dict(message)
        expired_message["created_at"] = int(message["created_at"]) - 120
        expired_message["expires_at"] = int(message["created_at"]) - 60
        expired = signed(key, expired_message, message["created_at"])
        expired_terms = {**terms, "minutes": 1}
        try:
            swap_v2.publish_market_event_with_journal(
                publication_args(
                    request_id="44" * 16,
                    journal_dir=journal,
                ),
                expired_terms,
                lambda: expired,
            )
        except RuntimeError as exc:
            check(
                "an expired journaled offer is not republished",
                "expired" in str(exc),
                str(exc),
            )
        else:
            fail("an expired journaled offer is not republished", "no error")

        cancel = swap_v2.build_market_cancel_event(offer["id"])
        cancel_terms = {
            "operation": "cancel",
            "offer_id": offer["id"],
        }
        cancel_id, _cancel_event = (
            swap_v2.publish_market_event_with_journal(
                publication_args(
                    request_id="55" * 16,
                    journal_dir=journal,
                ),
                cancel_terms,
                lambda: cancel,
            )
        )
        check(
            "a journaled cancellation is published",
            cancel_id == cancel["id"],
        )

        try:
            swap_v2.publish_market_event_with_journal(
                publication_args(
                    request_id="66" * 16,
                    journal_dir=journal,
                ),
                {**cancel_terms, "offer_id": "00" * 32},
                lambda: cancel,
            )
        except RuntimeError as exc:
            check(
                "a journaled cancellation must match its offer",
                "cancellation mismatch" in str(exc),
                str(exc),
            )
        else:
            fail(
                "a journaled cancellation must match its offer",
                "no error",
            )

        try:
            swap_v2.publish_market_event_with_journal(
                publication_args(
                    request_id="77" * 16,
                    journal_dir=journal,
                ),
                {"operation": "nope"},
                lambda: offer,
            )
        except RuntimeError as exc:
            check(
                "an unknown publication operation is refused",
                "Unknown publication operation" in str(exc),
                str(exc),
            )
        else:
            fail("an unknown publication operation is refused", "no error")

        swap_v2.nostr_publish_event = publish_other
        try:
            swap_v2.publish_market_event_with_journal(
                publication_args(
                    request_id="88" * 16,
                    journal_dir=journal,
                ),
                terms,
                lambda: offer,
            )
        except RuntimeError as exc:
            check(
                "a relay event id must match the journal",
                "event ID mismatch" in str(exc),
                str(exc),
            )
        else:
            fail("a relay event id must match the journal", "no error")

        base = Path(state) / "reverse-records"
        swap_v2.BASE_SWAP_DIR = base
        swap_id = SWAP_ID
        check(
            "a blank swap id is not a reverse record",
            swap_v2.reverse_swap_recorded("") is False
            and swap_v2.reverse_swap_recorded(None) is False,
        )
        check(
            "no local record is not reverse",
            swap_v2.reverse_swap_recorded(swap_id) is False,
        )

        binding = (
            base / "market-match-bindings" / f"{swap_id}.json"
        )
        binding.parent.mkdir(parents=True)
        binding.write_text("{")
        try:
            swap_v2.reverse_swap_recorded(swap_id)
        except swap_v2.ChainConfigurationError as exc:
            check(
                "an unreadable binding fails closed",
                "refusing to guess" in str(exc),
                str(exc),
            )
        else:
            fail("an unreadable binding fails closed", "no error")

        binding.write_text("[]")
        check(
            "a non-object binding is not reverse",
            swap_v2.reverse_swap_recorded(swap_id) is False,
        )
        binding.write_text(json.dumps({
            "version": 2,
            "maker_role": "bob",
        }))
        check(
            "a version-2 Bob binding is reverse",
            swap_v2.reverse_swap_recorded(swap_id) is True,
        )

        binding.unlink()
        selections = base / "market-selections"
        selections.mkdir()
        (selections / "broken.json").write_text("{")
        (selections / "list.json").write_text("[]")
        (selections / "other.json").write_text(json.dumps({
            "swap_id": "someoneelse00",
            "direction": "btc-for-blake",
        }))
        (selections / "this.json").write_text(json.dumps({
            "swap_id": swap_id,
            "direction": "btc-for-blake",
        }))
        check(
            "a selection record can mark the swap reverse",
            swap_v2.reverse_swap_recorded(swap_id) is True,
        )

        for call in (
            lambda: fee_policy.minimum_input_for_rate(1, 0),
            lambda: fee_policy.minimum_input_for_rate(0, 140),
            lambda: fee_policy.minimum_input_for_rate(
                1, 140, max_percent=100
            ),
        ):
            try:
                call()
            except ValueError:
                continue
            fail("fee policy rejects an impossible input", "no error")
            break
        else:
            ok("fee policy rejects an impossible input")

        for kwargs in (
            {"negotiation_buffer_seconds": -1},
            {"recovery_buffer_seconds": -1},
        ):
            try:
                swap_timeout_policy.build_timeout_plan(
                    btc_height=1,
                    blake_height=1,
                    **kwargs,
                )
            except ValueError:
                continue
            fail("a negative timeout buffer is refused", "no error")
            break
        else:
            ok("a negative timeout buffer is refused")

        for value in (True, -1):
            try:
                swap_wire._require_nonnegative_int({"n": value}, "n")
            except swap_wire.WireError:
                continue
            fail("a bad wire integer is refused", "no error")
            break
        else:
            ok("a bad wire integer is refused")
    finally:
        (
            swap_v2.nostr_publish_event,
            swap_v2._MAINNET_PUBLICATION_COMMAND,
            swap_v2.BASE_SWAP_DIR,
        ) = saved
        if saved_env is None:
            os.environ.pop("BLAKE_SWAP_PARTICIPANT_KEY_FILE", None)
        else:
            os.environ["BLAKE_SWAP_PARTICIPANT_KEY_FILE"] = saved_env

    negotiated = run_engine(
        "main",
        ["accept-market-take", MATCH_ID],
        state,
    )
    check(
        "mainnet negotiation stays disabled without its opt-in",
        negotiated.returncode == 2
        and "Mainnet negotiation is disabled" in combined(negotiated),
        combined(negotiated),
    )

    published_offer = run_engine(
        "main",
        [
            "publish-market-offer",
            "--blake",
            "1",
            "--sats",
            "100000",
        ],
        state,
    )
    check(
        "mainnet publication stays disabled without its opt-in",
        published_offer.returncode == 2
        and "marketplace publication is disabled"
        in combined(published_offer),
        combined(published_offer),
    )

    listed = run_engine(
        "main",
        ["list"],
        state,
        extra={"BLAKE_SWAP_MAINNET_DISCOVERY": "1"},
    )
    check(
        "mainnet discovery list is allowed with its opt-in",
        listed.returncode == 0 and "No swaps." in combined(listed),
        combined(listed),
    )


def test_claim_margin_binds_direct_claims(state):
    """
    claim-btc and claim-blake refuse inside the margin themselves.

    The height comes from the chain, on mainnet and on regtest. A claim
    the record already names is recovery and is not stopped.
    """
    sys.path.insert(0, str(ROOT / "src"))
    import hashlib
    import swap_v2
    from coincurve import PrivateKey

    key = PrivateKey()
    pubkey = key.public_key.format(compressed=True)[1:].hex()
    other = "ab" * 32
    key_path = Path(state) / "claim-margin.key"
    key_path.write_text(key.secret.hex() + "\n")

    saved_env = {
        name: os.environ.get(name)
        for name in (
            "BLAKE_SWAP_PARTICIPANT_KEY_FILE",
            "BLAKE_SWAP_AUTO_MINE",
            "BLAKE_SWAP_RUN_MIN_BTC_CLAIM_BLOCKS",
            "BLAKE_SWAP_MAINNET_BLAKE_FOR_BTC",
        )
    }
    saved = (
        swap_v2.BLAKE_NETWORK,
        swap_v2.btc_cli,
        swap_v2.blake_cli,
        swap_v2.load_swap,
        swap_v2.BASE_SWAP_DIR,
    )
    swap_v2.BASE_SWAP_DIR = Path(state) / "claim-margin"
    os.environ["BLAKE_SWAP_PARTICIPANT_KEY_FILE"] = str(key_path)
    os.environ.pop("BLAKE_SWAP_AUTO_MINE", None)
    os.environ.pop("BLAKE_SWAP_RUN_MIN_BTC_CLAIM_BLOCKS", None)

    secret = "11" * 32
    secret_hash = hashlib.sha256(bytes.fromhex(secret)).hexdigest()
    timeout = 400

    def make_swap(chain, **extra):
        fields = dict(
            swap_id=SWAP_ID,
            state=(
                swap_v2.State.BTC_FUNDED.value
                if chain == "btc"
                else swap_v2.State.BTC_CLAIMED.value
            ),
            created_at=1,
            btc_sats=100_000,
            secret_hex=secret,
            secret_hash=secret_hash,
            blake_timeout=timeout,
            btc_timeout=timeout,
            blake_amount_base_units=100_000_000,
            nostr_alice_pub=pubkey if chain == "btc" else other,
            nostr_bob_pub=other if chain == "btc" else pubkey,
            revealed_secret_hex=secret if chain == "blake" else None,
        )
        fields.update(extra)
        return swap_v2.Swap(**fields)

    def run_claim(chain, swap, height):
        calls = []

        def cli(method, *args, wallet=None):
            calls.append(method)
            if method == "getblockcount":
                return height
            raise RuntimeError(f"past the claim margin via {method}")

        swap_v2.btc_cli = cli
        swap_v2.blake_cli = cli
        swap_v2.load_swap = lambda *args, **kwargs: swap
        command = (
            swap_v2.command_claim_btc
            if chain == "btc"
            else swap_v2.command_claim_blake
        )
        try:
            command(type("Args", (), {"swap_id": SWAP_ID})())
        except Exception:
            run_claim.calls = calls
            raise
        run_claim.calls = calls
        return calls

    def expect_margin(chain, network, height):
        swap = make_swap(chain)
        try:
            run_claim(chain, swap, height)
        except RuntimeError as exc:
            return "would race a refund" in str(exc)
        return False

    def expect_past(chain, network, height):
        swap = make_swap(chain)
        try:
            run_claim(chain, swap, height)
        except RuntimeError as exc:
            text = str(exc)
            return (
                "past the claim margin" in text
                or "no Bitcoin claim txid" in text
                or "no Bitcoin funding txid" in text
            )
        except ValueError as exc:
            return "funding txid" in str(exc)
        return False

    try:
        for network in ("main", "regtest"):
            swap_v2.BLAKE_NETWORK = network
            if network == "main":
                os.environ["BLAKE_SWAP_MAINNET_BLAKE_FOR_BTC"] = "1"
            else:
                os.environ.pop("BLAKE_SWAP_MAINNET_BLAKE_FOR_BTC", None)

            for chain in ("btc", "blake"):
                check(
                    f"{network} claim-{chain} refuses inside the margin",
                    expect_margin(chain, network, timeout - 2),
                )
                check(
                    f"{network} claim-{chain} proceeds outside the margin",
                    expect_past(chain, network, timeout - 3),
                )

            recorded = make_swap(
                "btc",
                btc_claim_txid="cc" * 32,
                btc_funding_txid="dd" * 32,
                btc_funding_vout=0,
            )
            calls = []

            def recovering(method, *args, wallet=None):
                calls.append(method)
                if method == "getblockcount":
                    raise AssertionError(
                        "a recorded claim consulted the margin"
                    )
                if method == "getmempoolentry":
                    return {"vsize": 100}
                if method == "getrawtransaction":
                    return {
                        "vin": [{
                            "txid": recorded.btc_funding_txid,
                            "vout": 0,
                            "txinwitness": [
                                recorded.secret_hex,
                                "aa",
                                "01",
                                "bb",
                            ],
                        }],
                    }
                raise AssertionError(method)

            swap_v2.btc_cli = recovering
            swap_v2.blake_cli = recovering
            swap_v2.load_swap = lambda *args, **kwargs: recorded
            swap_v2.command_claim_btc(
                type("Args", (), {"swap_id": SWAP_ID})()
            )
            check(
                f"{network} claim-btc recovers a recorded claim "
                "inside the margin",
                "getblockcount" not in calls,
            )

        os.environ["BLAKE_SWAP_RUN_MIN_BTC_CLAIM_BLOCKS"] = "5"
        swap_v2.BLAKE_NETWORK = "regtest"
        check(
            "a wider margin refuses one block further out",
            expect_margin("btc", "regtest", timeout - 5),
        )
        check(
            "a wider margin still allows a claim beyond it",
            expect_past("btc", "regtest", timeout - 6),
        )

        os.environ["BLAKE_SWAP_RUN_MIN_BTC_CLAIM_BLOCKS"] = "nope"
        try:
            run_claim("btc", make_swap("btc"), timeout - 3)
        except ValueError as exc:
            check(
                "a non-integer claim margin is refused",
                "must be an integer" in str(exc),
                str(exc),
            )
        else:
            fail("a non-integer claim margin is refused", "no error")

        os.environ["BLAKE_SWAP_RUN_MIN_BTC_CLAIM_BLOCKS"] = "0"
        try:
            run_claim("blake", make_swap("blake"), 1)
        except ValueError as exc:
            check(
                "a zero claim margin is refused",
                "must be >= 1" in str(exc),
                str(exc),
            )
        else:
            fail("a zero claim margin is refused", "no error")

        os.environ.pop("BLAKE_SWAP_RUN_MIN_BTC_CLAIM_BLOCKS", None)
        untimed = make_swap("btc")
        untimed.btc_timeout = 0
        try:
            run_claim("btc", untimed, 999)
        except ValueError as exc:
            check(
                "a claim with no timelock does not read the margin",
                "funding txid" in str(exc) and run_claim.calls == [],
                f"{exc}; calls={run_claim.calls}",
            )
        else:
            fail("a claim with no timelock does not read the margin", "no error")
    finally:
        (
            swap_v2.BLAKE_NETWORK,
            swap_v2.btc_cli,
            swap_v2.blake_cli,
            swap_v2.load_swap,
            swap_v2.BASE_SWAP_DIR,
        ) = saved
        for name, value in saved_env.items():
            if value is None:
                os.environ.pop(name, None)
            else:
                os.environ[name] = value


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
        test_journaled_publication_and_reverse_records(state_path)
        test_claim_margin_binds_direct_claims(state_path)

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
