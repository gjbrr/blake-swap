#!/usr/bin/env python3
"""Isolated safety tests of the production immature BTC refund guard."""

import ast
import json
from pathlib import Path
from types import SimpleNamespace

SOURCE = Path(__file__).resolve().parents[1] / "src/swap_v2.py"
TXID = "ab" * 32
OTHER_TXID = "cd" * 32


def load_guard():
    source = SOURCE.read_text()
    tree = ast.parse(source)

    function = next(
        x for x in tree.body
        if isinstance(x, ast.FunctionDef)
        and x.name == "command_refund_btc"
    )

    guard = next(
        x for x in ast.walk(function)
        if isinstance(x, ast.If)
        and "current_height < swap.btc_timeout"
        in ast.unparse(x.test)
    )

    block = ast.get_source_segment(source, guard)

    # Compile the actual production guard as an isolated function.
    wrapper = (
        "def execute_guard():" + chr(10)
        + "".join(
            "    " + line + chr(10)
            for line in block.splitlines()
        )
    )

    namespace = {}
    exec(compile(wrapper, str(SOURCE), "exec"), namespace)
    return namespace["execute_guard"]


def run_case(name, response, expected_error=None):
    calls = []

    def rpc(method, *args):
        calls.append(method)

        if method == "sendrawtransaction":
            raise AssertionError(
                "SECURITY FAILURE: premature refund broadcast"
            )

        if method == "decoderawtransaction":
            return {"txid": TXID}

        if method == "testmempoolaccept":
            assert json.loads(args[0]) == ["signed-refund-hex"]
            return response

        raise AssertionError(f"Unexpected RPC: {method}")

    guard = load_guard()

    guard.__globals__.update({
        "current_height": 100,
        "swap": SimpleNamespace(btc_timeout=200),
        "refund_hex": "signed-refund-hex",
        "btc_cli": rpc,
        "json": json,
    })

    error = None

    try:
        guard()
    except RuntimeError as exc:
        error = str(exc)

    assert "sendrawtransaction" not in calls, (
        f"{name}: broadcast attempted"
    )

    assert calls.count("testmempoolaccept") == 1, (
        f"{name}: expected one mempool test"
    )

    if expected_error is None:
        assert error is None, (name, error)
    else:
        assert error is not None, (
            f"{name}: expected safety rejection"
        )
        assert expected_error.lower() in error.lower(), (
            name, error
        )

    print(f"PASS  {name}: no broadcast")


def main():
    run_case(
        "immature refund rejected",
        [{"txid": TXID,
          "allowed": False,
          "reject-reason": "non-final"}],
    )

    run_case(
        "unexpected acceptance refused",
        [{"txid": TXID, "allowed": True}],
        "not rejected",
    )

    run_case(
        "unrelated rejection refused",
        [{"txid": TXID,
          "allowed": False,
          "reject-reason": "missing-inputs"}],
        "unexpected reason",
    )

    run_case(
        "malformed response refused",
        [{"nonsense": True}],
        "identity mismatch",
    )

    run_case(
        "different transaction refused",
        [{"txid": OTHER_TXID,
          "allowed": False,
          "reject-reason": "non-final"}],
        "identity mismatch",
    )

    print()
    print("PASS: all immature refund safety tests")
    print("No mainnet or regtest nodes contacted.")


if __name__ == "__main__":
    main()
