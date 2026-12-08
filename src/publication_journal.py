"""Durable request journal for marketplace publication."""

import fcntl
import json
import os
import re
from contextlib import contextmanager
from pathlib import Path


@contextmanager
def publication_record(directory, request_id):
    if not isinstance(request_id, str) or not re.fullmatch(
        r"[0-9a-f]{32}", request_id
    ):
        raise ValueError("Invalid publication request ID")

    directory = Path(directory)
    directory.mkdir(mode=0o700, parents=True, exist_ok=True)

    # Ensure a newly created journal directory is durable.
    parent_fd = os.open(directory.parent, os.O_RDONLY | os.O_DIRECTORY)
    try:
        os.fsync(parent_fd)
    finally:
        os.close(parent_fd)

    lock_path = directory / ".publication.lock"

    fd = os.open(
        lock_path,
        os.O_CREAT | os.O_RDWR | os.O_NOFOLLOW,
        0o600,
    )

    try:
        fcntl.flock(fd, fcntl.LOCK_EX | fcntl.LOCK_NB)

        path = directory / f"{request_id}.json"

        if path.is_symlink():
            raise RuntimeError("Invalid journal record")

        record = (
            json.loads(path.read_text())
            if path.exists()
            else None
        )

        yield path, record

    finally:
        os.close(fd)


def prepare_publication(
    directory,
    request_id,
    terms,
    *,
    build_event,
    verify_event,
    write_json,
):
    """Create or recover the exact signed event for one request."""

    with publication_record(directory, request_id) as (
        path, record
    ):
        if record is not None:
            if record.get("terms") != terms:
                raise RuntimeError(
                    "Request ID already belongs to different terms"
                )

            event = record["event"]
            verify_event(event)

            return record

        event = build_event()
        verify_event(event)

        record = {
            "version": 1,
            "request_id": request_id,
            "terms": terms,
            "event": event,
            "status": "prepared",
        }

        write_json(
            path,
            record,
            mode=0o600,
            fsync_directory=True,
        )

        return record


def mark_publication(
    directory,
    request_id,
    event_id,
    status,
    *,
    write_json,
):
    if status not in ("acknowledged", "uncertain"):
        raise ValueError("Invalid publication status")

    with publication_record(directory, request_id) as (
        path, record
    ):
        if record is None:
            raise RuntimeError("Publication record missing")

        if record["event"]["id"] != event_id:
            raise RuntimeError("Publication event ID mismatch")

        # A later failed retry must not erase a known acknowledgement.
        if record.get("status") != "acknowledged":
            record["status"] = status

            write_json(
                path,
                record,
                mode=0o600,
                fsync_directory=True,
            )

        return record
