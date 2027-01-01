"""Exercise the release manifest generator with temporary Ed25519 keys."""

import base64
import gzip
import hashlib
import json
import os
import subprocess
import sys
import tempfile
import unittest
from pathlib import Path


SCRIPT = Path(__file__).with_name("update-manifest.py").resolve()
COMMIT = "0123456789abcdef0123456789abcdef01234567"


def generate_keypair():
    private_key = subprocess.check_output(
        ["openssl", "genpkey", "-algorithm", "Ed25519", "-outform", "DER"]
    )
    public_key = subprocess.check_output(
        ["openssl", "pkey", "-inform", "DER", "-pubout", "-outform", "DER"],
        input=private_key,
    )
    return private_key, public_key


class UpdateManifestTest(unittest.TestCase):
    @classmethod
    def setUpClass(cls):
        cls.private_key, cls.public_key = generate_keypair()

    def setUp(self):
        directory = tempfile.TemporaryDirectory()
        self.addCleanup(directory.cleanup)
        self.directory = Path(directory.name)
        self.manifest = self.directory / "sigmo-update.json"
        self.signature = self.directory / "sigmo-update.json.sig"

    def run_generator(
        self, artifact, *, compression="none", private_key=None, public_key=None, notes_file=None
    ):
        env = dict(
            os.environ,
            TEST_MANIFEST_PRIVATE_KEY=private_key or base64.b64encode(self.private_key).decode(),
            TEST_MANIFEST_PUBLIC_KEY=public_key or base64.b64encode(self.public_key[-32:]).decode(),
        )
        command = [
            sys.executable, SCRIPT,
            "-channel", "stable",
            "-version", "v1.2.3",
            "-commit", COMMIT,
            "-published-at", "2026-08-09T12:00:00Z",
            "-private-key-env", "TEST_MANIFEST_PRIVATE_KEY",
            "-public-key-env", "TEST_MANIFEST_PUBLIC_KEY",
            "-compression", compression,
            "-artifact", f"linux-amd64={artifact}",
        ]
        if notes_file is not None:
            command.extend(["-notes-file", notes_file])
        return subprocess.run(
            command, cwd=self.directory, env=env, capture_output=True,
        )

    def test_writes_verifiable_manifest(self):
        executable = os.urandom(1024 * 1024 + 64) + b"sigmo binary" * 200_000
        raw_key = base64.urlsafe_b64encode(self.private_key[-32:] + self.public_key[-32:])
        for compression, contents, suffix, private_key in (
            ("none", executable, "", raw_key.rstrip(b"=").decode()),
            ("gzip", gzip.compress(executable), ".gz", None),
        ):
            with self.subTest(compression=compression):
                artifact = self.directory / ("sigmo-linux-amd64" + suffix)
                artifact.write_bytes(contents)
                result = self.run_generator(
                    artifact, compression=compression, private_key=private_key
                )
                self.assertEqual(result.returncode, 0, result.stderr.decode())
                manifest = json.loads(self.manifest.read_bytes())
                self.assertEqual(manifest["schemaVersion"], 1)
                self.assertEqual(manifest["version"], "v1.2.3")
                self.assertEqual(manifest["publishedAt"], "2026-08-09T12:00:00Z")
                self.assertEqual(manifest["artifacts"], [{
                    "target": "linux-amd64",
                    "name": artifact.name,
                    "compression": compression,
                    "size": len(contents),
                    "sha256": hashlib.sha256(contents).hexdigest(),
                    "executableSize": len(executable),
                    "executableSha256": hashlib.sha256(executable).hexdigest(),
                }])
                signature_bytes = self.signature.read_bytes()
                self.assertNotIn(b"=", signature_bytes)
                signature = self.directory / "signature.bin"
                signature.write_bytes(base64.b64decode(signature_bytes.strip() + b"=="))
                public_key = self.directory / "public.der"
                public_key.write_bytes(self.public_key)
                subprocess.run(
                    [
                        "openssl", "pkeyutl", "-verify", "-rawin", "-pubin", "-keyform", "DER",
                        "-inkey", public_key, "-in", self.manifest, "-sigfile", signature,
                    ],
                    check=True, capture_output=True,
                )

    def test_rejects_mismatched_public_key_before_writing(self):
        artifact = self.directory / "sigmo-linux-amd64"
        artifact.write_bytes(b"sigmo binary")
        _, other_public_key = generate_keypair()
        result = self.run_generator(
            artifact, public_key=base64.b64encode(other_public_key[-32:]).decode()
        )
        self.assertNotEqual(result.returncode, 0)
        self.assertIn(b"invalid signature", result.stderr)
        self.assertFalse(self.manifest.exists())
        self.assertFalse(self.signature.exists())

    def test_rejects_invalid_gzip_artifacts(self):
        artifact = self.directory / "sigmo-linux-amd64.gz"
        valid = gzip.compress(b"sigmo binary")
        for name, contents in (
            ("invalid", b"not gzip"),
            ("truncated", valid[:-2]),
            ("trailing", valid + b"\x00"),
            ("multiple members", valid + valid),
            ("empty executable", gzip.compress(b"")),
        ):
            with self.subTest(name=name):
                artifact.write_bytes(contents)
                result = self.run_generator(artifact, compression="gzip")
                self.assertNotEqual(result.returncode, 0)
                self.assertFalse(self.manifest.exists())
                self.assertFalse(self.signature.exists())

    def test_rejects_manifest_larger_than_the_updater_download_limit(self):
        artifact = self.directory / "sigmo-linux-amd64"
        artifact.write_bytes(b"sigmo binary")
        notes = self.directory / "notes.txt"
        notes.write_bytes(b"x" * (1024 * 1024))

        result = self.run_generator(artifact, notes_file=notes)

        self.assertNotEqual(result.returncode, 0)
        self.assertIn(b"exceeds 1 MiB", result.stderr)
        self.assertFalse(self.manifest.exists())
        self.assertFalse(self.signature.exists())

    def test_signature_write_failure_preserves_existing_manifest(self):
        artifact = self.directory / "sigmo-linux-amd64"
        artifact.write_bytes(b"sigmo binary")
        self.manifest.write_bytes(b"previous manifest")
        self.signature.mkdir()

        result = self.run_generator(artifact)

        self.assertNotEqual(result.returncode, 0)
        self.assertEqual(self.manifest.read_bytes(), b"previous manifest")
