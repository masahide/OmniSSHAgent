"""Verify a SignPath test response without trusting a new root on the host."""

import hashlib
import os
from pathlib import Path
import re
import ssl
import struct
import subprocess
import sys
from tempfile import TemporaryDirectory


def check_image(original, signed):
    # Both release targets are PE32+. Authenticode updates two header fields
    # and appends a quadword-aligned certificate table to the original image.
    pe = struct.unpack_from("<I", original, 0x3C)[0]
    optional = pe + 24
    if original[pe:pe + 4] != b"PE\0\0" or original[optional:optional + 2] != b"\x0b\x02":
        raise ValueError("Expected a PE32+ executable")
    checksum = optional + 64
    security = optional + 112 + 4 * 8
    if original[security:security + 8] != bytes(8):
        raise ValueError("The input already has a certificate table")
    offset, size = struct.unpack_from("<II", signed, security)
    aligned_size = (len(original) + 7) & ~7
    if not size or offset != aligned_size or offset + size != len(signed):
        raise ValueError("Invalid certificate table bounds")
    if (original[:checksum] != signed[:checksum] or
            original[checksum + 4:security] != signed[checksum + 4:security] or
            original[security + 8:] != signed[security + 8:len(original)] or
            any(signed[len(original):offset])):
        raise ValueError("The signed image differs from the build")


def verify_signature(exe, pin):
    with TemporaryDirectory() as tmp:
        signature = Path(tmp) / "signature.pem"
        trusted = Path(tmp) / "test-certificate.pem"
        subprocess.run(["osslsigncode", "extract-signature", "-pem", "-in", exe,
                        "-out", signature], check=True, stdout=subprocess.DEVNULL)
        certs = subprocess.check_output(
            ["openssl", "pkcs7", "-in", signature, "-print_certs"], text=True)
        for pem in re.findall(r"-----BEGIN CERTIFICATE-----.*?-----END CERTIFICATE-----", certs, re.S):
            if hashlib.sha256(ssl.PEM_cert_to_DER_cert(pem)).hexdigest() == pin:
                trusted.write_text(pem + "\n", encoding="ascii")
                break
        else:
            raise ValueError("Expected SignPath test certificate was not found")
        # Require that the pinned certificate actually signed this file.
        # Keep the timestamp authority separate from the test certificate.
        subprocess.run(["osslsigncode", "verify", "-CAfile", trusted,
                        "-TSA-CAfile", "/etc/ssl/certs/ca-certificates.crt",
                        "-require-leaf-hash", "sha256:" + pin, "-in", exe],
                       check=True, stdout=subprocess.DEVNULL)


def verify(unsigned, signed, pin):
    if not re.fullmatch(r"[0-9a-f]{64}", pin):
        raise ValueError("Expected a SHA-256 test certificate fingerprint")
    files = {f"OmniSSHAgent-windows-{arch}.exe" for arch in ("amd64", "arm64")}
    for folder in (unsigned, signed):
        entries = list(folder.iterdir())
        if {p.name for p in entries} != files or any(p.is_symlink() or not p.is_file() for p in entries):
            raise ValueError("Expected exactly the two Windows executables")
    for name in sorted(files):
        exe = signed / name
        check_image((unsigned / name).read_bytes(), exe.read_bytes())
        verify_signature(exe, pin)
        print(f"Verified original build and test signature for {name}")


if __name__ == "__main__":
    verify(Path(sys.argv[1]), Path(sys.argv[2]), os.environ["CERT_SHA256"].lower())
