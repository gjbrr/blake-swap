#!/usr/bin/env python3
"""Offline tests for BLAKE RPC network selection."""

import os
import subprocess
import sys
from pathlib import Path

ROOT = Path(__file__).resolve().parents[1]
ENGINE = ROOT / "src" / "swap_v2.py"
PYTHON = sys.executable

PROBE = """
import sys
sys.path.insert(0, 'src')
import swap_v2

calls = []

def capture(label, cmd, stdin_text=None, method=None):
    calls.append(cmd)
    return 123

swap_v2.run_chain_cli = capture
swap_v2.blake_cli('getblockcount')
print(' '.join(calls[0]))
"""


def run_probe(network, rpc_args=""):
    env = os.environ.copy()

    for name in list(env):
        if name.startswith("BLAKE_SWAP_BLAKE_"):
            del env[name]

    env["BLAKE_SWAP_BLAKE_NETWORK"] = network
    env["BLAKE_SWAP_BLAKE_CLI"] = "/bin/true"
    env["BLAKE_SWAP_BLAKE_RPC_ARGS"] = rpc_args

    return subprocess.run(
        [PYTHON, "-c", PROBE],
        cwd=ROOT,
        env=env,
        capture_output=True,
        text=True,
    )


def check(name, condition, detail=""):
    if not condition:
        print(f"FAIL  {name}")
        if detail:
            print(detail)
        raise SystemExit(1)
    print(f"PASS  {name}")


regtest = run_probe("regtest")
check(
    "regtest selection succeeds",
    regtest.returncode == 0,
    regtest.stderr,
)
check(
    "regtest includes -regtest",
    "-regtest" in regtest.stdout,
)

main = run_probe("main")
check(
    "mainnet selection succeeds",
    main.returncode == 0,
    main.stderr,
)
check(
    "mainnet omits regtest flag",
    "-regtest" not in main.stdout,
)
check(
    "mainnet omits invalid -main flag",
    "-main" not in main.stdout,
)

conflict = run_probe("main", "-regtest -rpcport=18443")
check(
    "contradictory flags rejected",
    conflict.returncode != 0
    and "ChainConfigurationError" in conflict.stderr,
)

invalid = run_probe("invalid-network")
check(
    "unknown network rejected",
    invalid.returncode != 0
    and "ChainConfigurationError" in invalid.stderr,
)

print("\nNETWORK SELECTION: 7 PASS, 0 FAIL")
