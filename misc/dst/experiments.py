"""Durable, single-writer manifests and rows for the optional DST experiments."""

import contextlib
import fcntl
import hashlib
import json
import os
from pathlib import Path
import tempfile


def digest(path):
    with path.open("rb") as f:
        return hashlib.file_digest(f, "sha256").hexdigest()


def publish(path, text):
    f = tempfile.NamedTemporaryFile(mode="w", dir=path.parent, delete=False)
    try:
        with f:
            f.write(text)
            f.flush()
            os.fsync(f.fileno())
        os.replace(f.name, path)
        fd = os.open(path.parent, os.O_RDONLY | os.O_DIRECTORY)
        try:
            os.fsync(fd)
        finally:
            os.close(fd)
    finally:
        Path(f.name).unlink(missing_ok=True)


@contextlib.contextmanager
def batch(output, resume, spec, binaries, build):
    if not resume:
        output.mkdir(parents=True, exist_ok=False)
    fd = os.open(output, os.O_DIRECTORY)
    try:
        fcntl.flock(fd, fcntl.LOCK_EX | fcntl.LOCK_NB)
        if not resume:
            build()
        manifest = dict(spec, executables={name: digest(output / name) for name in binaries},
                        runtime={k: os.getenv(k, "") for k in ("GOGC", "GODEBUG", "GOMAXPROCS", "GOMEMLIMIT")})
        path = output / "manifest.json"
        text = json.dumps(manifest, sort_keys=True, indent=2) + "\n"
        if resume:
            if path.read_text() != text:
                raise ValueError("resume requires identical settings and saved executables")
        else:
            publish(path, text)
        yield Ledger(output, digest(path))
    finally:
        os.close(fd)


class Ledger:
    """Only complete, checksummed rows can be skipped. JSONL is a derived view."""

    def __init__(self, output, identity):
        self.output = output
        self.identity = identity
        self.rows = []
        (output / "completed").mkdir(exist_ok=True)

    def row(self, key, run):
        path = self.output / "completed" / (key + ".json")
        if path.exists():
            entry = json.loads(path.read_text())
            payload = entry["payload"]
            if hashlib.sha256(payload.encode()).hexdigest() != entry["sha256"]:
                raise ValueError(f"damaged row {path}")
            ident, saved, data = json.loads(payload)
            if saved != key or ident != self.identity:
                raise ValueError(f"incompatible row {path}")
        else:
            data = run()
            payload = json.dumps([self.identity, key, data])
            publish(path, json.dumps(dict(payload=payload, sha256=hashlib.sha256(payload.encode()).hexdigest())))
        self.rows.append(data)
        return data

    def finish(self):
        publish(self.output / "trials.jsonl", "".join(json.dumps(row) + "\n" for row in self.rows))
