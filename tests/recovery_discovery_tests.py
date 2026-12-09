#!/usr/bin/env python3
"""Node-free regression tests for indexed recovery and signing."""

import ast
import json
import unittest
from pathlib import Path
from types import SimpleNamespace

ROOT = Path(__file__).resolve().parent.parent
TREE = ast.parse((ROOT / "src/swap_v2.py").read_text())


def extract(name, namespace=None):
    node = next(
        n for n in TREE.body
        if isinstance(n, ast.FunctionDef)
        and n.name == name
    )

    scope = dict(namespace or {})

    exec(
        compile(
            ast.Module(body=[node], type_ignores=[]),
            "<recovery-regression>",
            "exec",
        ),
        scope,
    )

    return scope[name]


class FilterDiscoveryTests(unittest.TestCase):

    def scan(self, indexed=True, completed=True, candidates=None):
        calls = []
        hashes = {h: f"{h:064x}" for h in range(100, 103)}

        def cli(method, *args):
            calls.append(method)

            if method == "getindexinfo":
                if not indexed:
                    return {}

                return {
                    "basic block filter index": {
                        "synced": True,
                        "best_block_height": 102,
                    }
                }

            if method == "scanblocks":
                return {
                    "completed": completed,
                    "from_height": 100,
                    "to_height": 102,
                    "relevant_blocks": candidates or [],
                }

            if method == "getblockhash":
                return hashes[args[0]]

            if method == "getblock":
                height = next(
                    h for h, bh in hashes.items()
                    if bh == args[0]
                )

                return {
                    "hash": args[0],
                    "height": height,
                    "tx": [],
                }

            raise AssertionError(method)

        select = extract(
            "funding_candidate_blocks",
            {"json": json},
        )

        result = list(select(cli, "test-address", 100, 102))

        return result, calls

    def test_empty_indexed_result(self):
        result, calls = self.scan()
        self.assertEqual(result, [])
        self.assertNotIn("getblock", calls)

    def test_single_candidate(self):
        result, calls = self.scan(
            candidates=[f"{101:064x}"]
        )
        self.assertEqual(len(result), 1)
        self.assertEqual(calls.count("getblock"), 1)

    def test_bounded_fallback(self):
        result, calls = self.scan(indexed=False)
        self.assertEqual(len(result), 3)
        self.assertNotIn("scanblocks", calls)

    def test_incomplete_scan(self):
        with self.assertRaises(RuntimeError):
            self.scan(completed=False)

    def test_duplicate_candidates(self):
        with self.assertRaises(RuntimeError):
            self.scan(candidates=[f"{101:064x}"] * 2)


class LazyDescriptorTests(unittest.TestCase):

    def test_fallback_does_not_require_descriptor(self):
        def derive():
            raise AssertionError(
                "Fallback must not derive HTLC address"
            )

        def cli(method, *args):
            if method == "getindexinfo":
                return {}

            if method == "getblockhash":
                return "11" * 32

            if method == "getblock":
                return {"tx": []}

            raise AssertionError(method)

        select = extract(
            "funding_candidate_blocks",
            {"json": json},
        )

        result = list(select(cli, derive, 100, 100))

        self.assertEqual(len(result), 1)

    def test_indexed_scan_derives_descriptor(self):
        calls = []

        def derive():
            calls.append("derive")
            return "test-address"

        def cli(method, *args):
            if method == "getindexinfo":
                return {
                    "basic block filter index": {
                        "synced": True,
                        "best_block_height": 100,
                    }
                }

            if method == "scanblocks":
                self.assertEqual(
                    json.loads(args[1]),
                    ["addr(test-address)"],
                )

                return {
                    "completed": True,
                    "from_height": 100,
                    "to_height": 100,
                    "relevant_blocks": [],
                }

            raise AssertionError(method)

        select = extract(
            "funding_candidate_blocks",
            {"json": json},
        )

        self.assertEqual(
            list(select(cli, derive, 100, 100)),
            [],
        )

        self.assertEqual(calls, ["derive"])


class SigningCompatibilityTests(unittest.TestCase):

    def sign(self, help_text):
        calls = []

        def cli(method, *args, wallet=None):
            calls.append((method, args, wallet))

            if method == "help":
                return help_text

            if method == "walletprocesspsbt":
                return {"psbt": "signed"}

            raise AssertionError(method)

        helper = extract("sign_wallet_psbt")

        helper(cli, "unsigned", "coin")

        return calls

    def test_options_interface(self):
        calls = self.sign(
            'walletprocesspsbt "psbt" ( options )\\n'
            'Named Arguments:\\n'
        )

        self.assertEqual(calls[1][1][1], {
            "sign": True,
            "sighashtype": "ALL",
            "bip32derivs": True,
            "finalize": False,
        })

    def test_positional_interface(self):
        calls = self.sign(
            'walletprocesspsbt "psbt" '
            '( sign "sighashtype" bip32derivs finalize )'
        )

        self.assertEqual(
            calls[1][1],
            ("unsigned", True, "ALL", True, False),
        )

    def test_unknown_interface(self):
        with self.assertRaises(RuntimeError):
            self.sign("unknown RPC interface")


class PendingFundingTests(unittest.TestCase):

    def observe(self, matches, completed=True):
        tip = "11" * 32

        def rpc(method, *args):
            if method == "getblockcount":
                return 100

            if method == "getblockhash":
                return tip

            if method == "scan-mempool-address":
                return {
                    "completed": completed,
                    "tip": tip,
                    "matches": matches,
                }

            if method == "gettxout":
                return {
                    "value": 0.00004160,
                    "confirmations": 0,
                    "scriptPubKey": {
                        "address": "test-address"
                    },
                }

            raise AssertionError(method)

        helper = extract("observe_pending_funding", {
            "btc_cli": rpc,
            "BTC_CLI": "/test/btc-rpc-cli",
            "get_btc_contract_descriptor": lambda s: "desc",
            "derive_btc_contract_address": lambda d: "test-address",
            "btc_sats_from_coin": lambda n: round(n * 100000000),
        })

        return helper(
            SimpleNamespace(btc_sats=4160),
            "btc",
            tip,
        )

    def test_absent(self):
        self.assertEqual(
            self.observe([])["status"],
            "absent",
        )

    def test_pending(self):
        result = self.observe([{
            "txid": "22" * 32,
            "vout": 0,
            "address": "test-address",
            "base_units": 4160,
        }])

        self.assertEqual(result["status"], "pending")

    def test_incomplete(self):
        with self.assertRaises(RuntimeError):
            self.observe([], completed=False)


if __name__ == "__main__":
    unittest.main(verbosity=2)
