"""Update one published image in a local copy of the public preview index."""

import argparse
import hashlib
import json
import os
from pathlib import Path
import tempfile
from urllib.parse import urlsplit


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("index", type=Path)
    parser.add_argument("profile", choices=("nanokvm", "pro-sd", "pro-emmc"))
    parser.add_argument("image", type=Path)
    parser.add_argument("url", help="HTTPS URL of the published signed image")
    args = parser.parse_args()

    url = urlsplit(args.url)
    if url.scheme != "https" or not url.hostname or url.username is not None:
        parser.error("use a public HTTPS image URL without credentials")
    name = Path(url.path).name
    prefix = "onekvm-nanokvm"
    if args.profile == "nanokvm":
        if name.startswith(("onekvm-nanokvm-pro-", "onekvm-nanokvm-go-")):
            parser.error("expected an SG200x image")
    else:
        prefix += "-" + args.profile
    if (name != args.image.name or not name.startswith((prefix + "-", prefix + "."))
            or not name.endswith((".img", ".img.gz", ".img.xz"))):
        parser.error("the local and remote image names must match the selected profile")

    index = json.loads(args.index.read_text()) if args.index.exists() else {}
    if not isinstance(index, dict):
        parser.error("expected an object keyed by profile")
    digest = hashlib.sha256()
    with args.image.open("rb") as image:
        for chunk in iter(lambda: image.read(1024 * 1024), b""):
            digest.update(chunk)
        size = image.tell()
    if not size:
        parser.error("empty image")
    index[args.profile] = {"url": args.url, "size": size, "sha256": digest.hexdigest()}

    with tempfile.NamedTemporaryFile("w", dir=args.index.parent, delete=False) as output:
        json.dump(index, output, indent=2, sort_keys=True)
        output.write("\n")
        os.fchmod(output.fileno(), 0o644)
    os.replace(output.name, args.index)


if __name__ == "__main__":
    main()
