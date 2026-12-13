#!/usr/bin/env python3
"""Build Debian packages for aswap: python3 scripts/deb.py v0.11.0

Writes dist/aswap_<version>_<arch>.deb for linux/amd64 and linux/arm64 (or the
architectures after --arches). Only the standard library is used, so this runs
on macOS as well as Linux: the .deb is an ar archive of debian-binary,
control.tar.gz and data.tar.gz.
"""

import argparse
import gzip
import hashlib
import io
import os
import shutil
import subprocess
import sys
import tarfile

ROOT = os.path.dirname(os.path.dirname(os.path.abspath(__file__)))
DIST = os.path.join(ROOT, "dist")
DEB_ARCH = {"amd64": "amd64", "arm64": "arm64", "386": "i386"}
EPOCH = int(os.environ.get("SOURCE_DATE_EPOCH", "0"))

MAINTAINER = "Bill Tanthowi Jauhari <bill@qiscus.co>"
HOMEPAGE = "https://aswap.bill.web.id"

DESCRIPTION = """\
aswap runs Claude Code, the Codex CLI and OpenCode across several of your own
accounts and moves to the next account when one hits its usage limit, with the
same session and the same options.
.
"aswap serve" also speaks the OpenAI and Anthropic APIs locally: the model
"round-robin" rotates your Claude Code logins first and only falls back to
API-key providers, so pi, OpenCode, Codex and Claude Code can point at it
without environment variables.
"""


def go_build(version, goos, goarch, out):
    env = dict(os.environ, CGO_ENABLED="0", GOOS=goos, GOARCH=goarch)
    subprocess.run(
        ["go", "build", "-trimpath", "-ldflags",
         "-s -w -X main.version=v" + version, "-o", out, "./cmd/aswap"],
        cwd=ROOT, env=env, check=True,
    )


def add_file(tar, name, mode, data):
    info = tarfile.TarInfo(name)
    info.size = len(data)
    info.mode = mode
    info.mtime = EPOCH
    info.uid = info.gid = 0
    info.uname = info.gname = "root"
    tar.addfile(info, io.BytesIO(data))


def tar_gz(files, directories=()):
    """files is [(path, mode, bytes)]; paths get the ./ prefix dpkg expects."""
    raw = io.BytesIO()
    with gzip.GzipFile(fileobj=raw, mode="wb", mtime=EPOCH) as gz:
        with tarfile.open(fileobj=gz, mode="w", format=tarfile.GNU_FORMAT) as tar:
            for path in directories:
                info = tarfile.TarInfo("./" + path)
                info.type = tarfile.DIRTYPE
                info.mode = 0o755
                info.mtime = EPOCH
                info.uid = info.gid = 0
                info.uname = info.gname = "root"
                tar.addfile(info)
            for path, mode, data in files:
                add_file(tar, "./" + path, mode, data)
    return raw.getvalue()


def ar_archive(members):
    """members is [(name, bytes)] in the order dpkg expects."""
    out = io.BytesIO()
    out.write(b"!<arch>\n")
    for name, data in members:
        header = "{:<16}{:<12}{:<6}{:<6}{:<8o}{:<10}".format(
            name, EPOCH, 0, 0, 0o100644, len(data)).encode()
        out.write(header + b"`\n")
        out.write(data)
        if len(data) % 2:
            out.write(b"\n")
    return out.getvalue()


def control_text(version, arch, installed):
    return (
        "Package: aswap\n"
        f"Version: {version}\n"
        "Section: utils\n"
        "Priority: optional\n"
        f"Architecture: {arch}\n"
        "Depends: ca-certificates\n"
        f"Installed-Size: {installed}\n"
        f"Maintainer: {MAINTAINER}\n"
        f"Homepage: {HOMEPAGE}\n"
        "Description: switch coding agents between accounts, serve a local proxy\n"
        + "".join(" " + line + "\n" for line in DESCRIPTION.splitlines())
    )


def build(version, goarch):
    debarch = DEB_ARCH[goarch]
    work = os.path.join(DIST, "deb-" + debarch)
    os.makedirs(work, exist_ok=True)
    binary = os.path.join(work, "aswap")
    go_build(version, "linux", goarch, binary)

    readme = open(os.path.join(ROOT, "README.md"), "rb").read()
    license_text = open(os.path.join(ROOT, "LICENSE"), "rb").read()
    bin_data = open(binary, "rb").read()

    files = [
        ("usr/bin/aswap", 0o755, bin_data),
        ("usr/share/doc/aswap/README.md", 0o644, readme),
        ("usr/share/doc/aswap/copyright", 0o644, license_text),
    ]
    sums = "".join(
        f"{hashlib.md5(data).hexdigest()}  {path}\n"
        for path, _, data in files if path.startswith("usr/bin/")
    )
    installed = (len(bin_data) + len(readme) + len(license_text) + 1023) // 1024

    control = control_text(version, debarch, installed).encode()
    control_tar = tar_gz([
        ("control", 0o644, control),
        ("md5sums", 0o644, sums.encode()),
    ])
    data_tar = tar_gz(files, directories=["usr", "usr/bin", "usr/share", "usr/share/doc", "usr/share/doc/aswap"])

    name = f"aswap_{version}_{debarch}.deb"
    path = os.path.join(DIST, name)
    with open(path, "wb") as f:
        f.write(ar_archive([
            ("debian-binary", b"2.0\n"),
            ("control.tar.gz", control_tar),
            ("data.tar.gz", data_tar),
        ]))
    shutil.rmtree(work, ignore_errors=True)
    return path


def main():
    ap = argparse.ArgumentParser(description=__doc__)
    ap.add_argument("tag", help="release tag, for example v0.11.0")
    ap.add_argument("--arches", default="amd64,arm64",
                    help="go architectures to package (default amd64,arm64)")
    args = ap.parse_args()
    version = args.tag[1:] if args.tag.startswith("v") else args.tag
    os.makedirs(DIST, exist_ok=True)
    for goarch in [a.strip() for a in args.arches.split(",") if a.strip()]:
        if goarch not in DEB_ARCH:
            sys.exit(f"aswap deb: no Debian architecture for GOARCH {goarch}")
        path = build(version, goarch)
        print(f"{path}  {os.path.getsize(path)} bytes")


if __name__ == "__main__":
    main()
