#!/usr/bin/env python3

from swap_timeout_policy import (
    TimeoutPolicy,
    build_timeout_plan,
    build_proposal_timeout_plan,
    validate_timeout_plan,
)


def main():
    policy = TimeoutPolicy()

    btc_height = 978336
    blake_height = 984364

    minimum = build_timeout_plan(
        btc_height=btc_height,
        blake_height=blake_height,
        policy=policy,
    )

    proposal = build_proposal_timeout_plan(
        btc_height=btc_height,
        blake_height=blake_height,
        policy=policy,
    )

    validate_timeout_plan(minimum, policy)
    validate_timeout_plan(proposal, policy)

    assert minimum.btc_blocks == 21
    assert minimum.blake_blocks == 46
    assert minimum.bob_recovery_seconds == 14700

    assert proposal.btc_blocks == 27
    assert proposal.blake_blocks == 58
    assert proposal.bob_recovery_seconds == 14700

    print("PASS: minimum policy unchanged")
    print("PASS: proposal windows extended")

    count = 0

    for btc_advance in range(7):
        for blake_advance in range(7):
            btc_remaining = (
                proposal.btc_timeout_height
                - btc_height
                - btc_advance
            ) * policy.btc_block_seconds

            blake_remaining = (
                proposal.blake_timeout_height
                - blake_height
                - blake_advance
            ) * policy.blake_block_seconds

            recovery = (
                blake_remaining - btc_remaining
            )

            assert (
                btc_remaining
                >= minimum.btc_window_seconds
            ), (btc_advance, blake_advance)

            assert (
                recovery
                >= minimum.bob_recovery_seconds
            ), (btc_advance, blake_advance)

            count += 1

    print(f"PASS: {count} block advancement combinations")
    print("PASS: timeout proposal buffer regression suite")


if __name__ == "__main__":
    main()
