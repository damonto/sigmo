"""Generate and sign the update manifest for a Sigmo release."""

import argparse
import base64
import binascii
import hashlib
import json
import os
import re
import subprocess
import tempfile
import zlib
from datetime import datetime, timezone
from pathlib import Path


CHUNK_SIZE = 1024 * 1024
# The updater's GitHub source limits the manifest download to 1 MiB.
MAX_MANIFEST_SIZE = 1024 * 1024
STABLE_VERSION = r"v(?:0|[1-9][0-9]*)(?:\.(?:0|[1-9][0-9]*)){2}"
# RFC 8410 DER prefixes for an Ed25519 PKCS#8 seed and SubjectPublicKeyInfo.
PRIVATE_KEY_PREFIX = bytes.fromhex("302e020100300506032b657004220420")
PUBLIC_KEY_PREFIX = bytes.fromhex("302a300506032b6570032100")


def publication_time(value):
    if value is None:
        return datetime.now(timezone.utc).isoformat().replace("+00:00", "Z")
    value = value.replace(",", ".")
    if not re.fullmatch(
        r"[0-9]{4}-[0-9]{2}-[0-9]{2}T[0-9]{2}:[0-9]{2}:[0-9]{2}"
        r"(?:\.[0-9]+)?(?:Z|[+-][0-9]{2}:[0-5][0-9])",
        value,
    ):
        raise ValueError("publication time must be RFC3339")
    if datetime.fromisoformat(value.replace("Z", "+00:00")) == datetime.min.replace(
        tzinfo=timezone.utc
    ):
        raise ValueError("publication time must be nonzero")
    return value


def file_digest(stream):
    size = 0
    checksum = hashlib.sha256()
    while chunk := stream.read(CHUNK_SIZE):
        size += len(chunk)
        checksum.update(chunk)
    return size, checksum.hexdigest()


def gzip_digests(stream):
    # The updater accepts a single gzip member with no trailing bytes.
    reader = zlib.decompressobj(16 + zlib.MAX_WBITS)
    archive_checksum = hashlib.sha256()
    executable_checksum = hashlib.sha256()
    archive_size = executable_size = 0
    while chunk := stream.read(CHUNK_SIZE):
        archive_size += len(chunk)
        archive_checksum.update(chunk)
        while chunk:
            executable = reader.decompress(chunk, CHUNK_SIZE)
            executable_size += len(executable)
            executable_checksum.update(executable)
            if reader.eof:
                if reader.unused_data or stream.read(1):
                    raise ValueError("gzip artifact contains trailing data or multiple members")
                return (
                    (archive_size, archive_checksum.hexdigest()),
                    (executable_size, executable_checksum.hexdigest()),
                )
            chunk = reader.unconsumed_tail
    raise ValueError("gzip artifact is truncated")


def inspect_artifact(target, path, compression):
    name = path.name
    if not name or name.strip() != name:
        raise ValueError(f"invalid artifact name {name!r}")
    if compression == "gzip" and not name.endswith(".gz"):
        raise ValueError(f"gzip artifact name {name!r} must end in .gz")

    try:
        with path.open("rb") as stream:
            if compression == "gzip":
                archive, executable = gzip_digests(stream)
            else:
                archive = executable = file_digest(stream)
    except (OSError, ValueError, zlib.error) as error:
        raise ValueError(f"inspect artifact {target}: {error}") from error

    size, checksum = archive
    executable_size, executable_checksum = executable
    if not size or not executable_size:
        raise ValueError(f"artifact {target} is empty")

    return {
        "target": target,
        "name": name,
        "compression": compression,
        "size": size,
        "sha256": checksum,
        "executableSize": executable_size,
        "executableSha256": executable_checksum,
    }


def read_key(env_name, kind):
    value = os.environ.get(env_name, "").strip().replace("\r", "").replace("\n", "")
    if not value:
        raise ValueError(f"release {kind} key is missing from {env_name}")
    if not re.fullmatch(r"[A-Za-z0-9+/]+={0,2}|[A-Za-z0-9_-]+={0,2}", value):
        raise ValueError(f"decode release {kind} key: invalid base64")
    value = value.replace("-", "+").replace("_", "/")
    if "=" not in value:
        value += "=" * (-len(value) % 4)
    try:
        return base64.b64decode(value, validate=True)
    except binascii.Error as error:
        raise ValueError(f"decode release {kind} key: invalid base64") from error


def openssl(*args, error, key):
    try:
        return subprocess.check_output(["openssl", *args], input=key, stderr=subprocess.PIPE)
    except subprocess.CalledProcessError as exc:
        raise ValueError(error) from exc
    except FileNotFoundError as exc:
        raise ValueError("OpenSSL is required to sign the update manifest") from exc


def ed25519_private_der(private_key):
    # Go's raw private key format stores the seed followed by the public key.
    raw_key = private_key if len(private_key) == 64 else None
    if raw_key is not None:
        private_key = PRIVATE_KEY_PREFIX + raw_key[:32]
    derived_key = openssl(
        "pkey", "-inform", "DER", "-pubout", "-outform", "DER",
        error="decode release private key: want raw Ed25519 or PKCS#8", key=private_key,
    )
    if (
        len(derived_key) != len(PUBLIC_KEY_PREFIX) + 32
        or not derived_key.startswith(PUBLIC_KEY_PREFIX)
    ):
        raise ValueError("decode release private key: key is not Ed25519")
    if raw_key is not None and raw_key[32:] != derived_key[-32:]:
        raise ValueError("decode release private key: raw public key does not match the seed")
    return private_key


def sign_manifest(manifest, signature_file, private_key, public_key):
    if public_key is not None and len(public_key) != 32:
        raise ValueError("decode release public key: want raw Ed25519")
    # Ed25519 requires a seekable message input. Pass only the key through stdin.
    signature = openssl(
        "pkeyutl", "-sign", "-rawin", "-keyform", "DER", "-inkey", "/dev/stdin",
        "-in", manifest, error="sign update manifest", key=ed25519_private_der(private_key),
    )
    if public_key is not None:
        signature_file.write_bytes(signature)
        openssl(
            "pkeyutl", "-verify", "-rawin", "-pubin", "-keyform", "DER",
            "-inkey", "/dev/stdin", "-in", manifest, "-sigfile", signature_file,
            error="verify update manifest with release public key: invalid signature",
            key=PUBLIC_KEY_PREFIX + public_key,
        )
    signature_file.write_bytes(base64.b64encode(signature).rstrip(b"=") + b"\n")


def generate(args):
    if not re.fullmatch(r"[0-9a-f]{40}", args.commit):
        raise ValueError("commit must be a full Git SHA")
    if args.channel == "stable" and not re.fullmatch(STABLE_VERSION, args.version):
        raise ValueError("stable version must be a semantic vMAJOR.MINOR.PATCH tag")
    if args.channel == "dev" and args.version.lower() != f"dev-{args.commit[:8]}":
        raise ValueError(f"dev version must match dev-{args.commit[:8]}")

    artifacts = []
    targets = set()
    for value in args.artifact:
        target, _, path = value.partition("=")
        target, path = target.strip(), path.strip()
        if not target or not path:
            raise ValueError(f"parse artifact {value!r}: want target=path")
        if target in targets:
            raise ValueError(f"duplicate target {target!r}")
        artifacts.append(inspect_artifact(target, Path(path), args.compression))
        targets.add(target)

    notes = args.notes
    if args.notes_file:
        notes = args.notes_file.read_bytes().decode("utf-8", errors="replace")
    manifest = {
        "schemaVersion": 1,
        "channel": args.channel,
        "version": args.version,
        "commit": args.commit,
        "publishedAt": publication_time(args.published_at),
        "notes": notes.strip(),
        "artifacts": artifacts,
    }
    data = (json.dumps(manifest, ensure_ascii=False, indent=2) + "\n").encode("utf-8")
    if len(data) > MAX_MANIFEST_SIZE:
        raise ValueError("update manifest exceeds 1 MiB")
    private_key = read_key(args.private_key_env, "private")
    public_key = read_key(args.public_key_env, "public") if args.public_key_env else None

    with tempfile.TemporaryDirectory(dir=args.output.parent) as directory:
        manifest_file = Path(directory) / "manifest.json"
        signature_file = Path(directory) / "manifest.sig"
        manifest_file.write_bytes(data)
        sign_manifest(manifest_file, signature_file, private_key, public_key)
        # Publish the manifest last so a signature write failure leaves it intact.
        signature_file.replace(args.output.with_name(args.output.name + ".sig"))
        manifest_file.replace(args.output)


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("-channel", choices=("stable", "dev"), required=True)
    parser.add_argument("-version", required=True)
    parser.add_argument("-commit", required=True, help="full Git commit SHA")
    parser.add_argument("-notes", default="")
    parser.add_argument("-notes-file", type=Path)
    parser.add_argument("-published-at", help="RFC3339 publication time, defaults to now")
    parser.add_argument("-output", type=Path, default=Path("sigmo-update.json"))
    parser.add_argument("-private-key-env", default="SIGMO_RELEASE_PRIVATE_KEY")
    parser.add_argument("-public-key-env")
    parser.add_argument("-compression", choices=("none", "gzip"), default="none")
    parser.add_argument("-artifact", action="append", required=True, metavar="TARGET=PATH")
    try:
        generate(parser.parse_args())
    except (OSError, ValueError) as error:
        parser.exit(1, f"{error}\n")


if __name__ == "__main__":
    main()
