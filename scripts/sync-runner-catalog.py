#!/usr/bin/env python3
"""Generate the bundled Ephemera catalog from GitHub's hosted runner table."""
import argparse
import json
import re
import urllib.request
from pathlib import Path

SOURCE = "https://raw.githubusercontent.com/actions/runner-images/main/README.md"
DESTINATION = Path("internal/imageops/runner_catalog.json")


def decode_catalog(readme):
    match = re.search(r"^## Available Images\s*$(.*?)(?=^#{2,3} )", readme, re.M | re.S)
    if not match:
        raise ValueError("GitHub's Available Images section was not found")
    rows = [line for line in match[1].splitlines() if line.startswith("|")]
    if len(rows) < 3 or [cell.strip() for cell in rows[0].strip("|").split("|")][:3] != [
        "Image", "Architecture", "YAML Label"
    ]:
        raise ValueError("GitHub's runner table format changed")

    entries = []
    aliases = set()
    for row in rows[2:]:
        name, architecture, labels, _ = [cell.strip() for cell in row.strip("|").split("|")]
        name = re.split(r"<br\s*/?>", name, maxsplit=1, flags=re.I)[0]
        arch = {"x64": "amd64", "arm64": "arm64"}[architecture]
        labels = re.findall(r"`([a-z0-9.-]+)`", labels)
        if not labels or aliases.intersection(labels):
            raise ValueError(f"missing or duplicate runner labels for {name}")
        aliases.update(labels)
        profile = next((label for label in labels if not re.search(r"-latest|-xlarge$|-large$", label)), None)
        if not profile:
            raise ValueError(f"missing versioned runner label for {name}")
        if profile == "windows-2025" and "windows-2025-vs2026" in labels:
            profile = "windows-2025-vs2026"
        if profile.startswith("ubuntu-") and arch == "arm64":
            profile = profile.removesuffix("-arm")
        backend, tag = "qemu", profile
        if profile == "ubuntu-24.04":
            tag = "ubuntu"
        elif profile == "ubuntu-slim":
            backend, tag = "container", "ubuntu"
        elif profile.startswith(("macos-", "xcode-")):
            backend, tag = "tart", "macos"
        elif profile.startswith("windows-"):
            tag = "windows"
        name = re.sub(r" Arm64\b", "", name)
        if re.fullmatch(r"Ubuntu \d+\.\d+", name):
            name += " LTS"
        if profile.startswith("macos-") and arch == "amd64":
            name += " Intel"
        entries.append(dict(id=f"{profile}/{arch}", name=name, backend=backend, tag=tag, arch=arch, labels=labels))

    if len({entry["id"] for entry in entries}) != len(entries):
        raise ValueError("duplicate canonical runner ID")
    if not {"ubuntu-latest", "macos-latest", "windows-latest"} <= aliases:
        raise ValueError("expected GitHub default labels are missing")
    return sorted(entries, key=lambda entry: (not is_default(entry), entry["id"]))


def is_default(entry):
    return any(label.endswith("-latest") for label in entry["labels"])


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--readme", type=Path, help="use a local upstream README fixture")
    parser.add_argument("--check", action="store_true", help="check the bundled catalog without rewriting it")
    args = parser.parse_args()
    if args.readme:
        readme = args.readme.read_text(encoding="utf-8")
    else:
        with urllib.request.urlopen(SOURCE, timeout=30) as response:
            readme = response.read().decode("utf-8")
    data = json.dumps(decode_catalog(readme), indent=2, ensure_ascii=False) + "\n"
    if args.check:
        if not DESTINATION.exists() or DESTINATION.read_text(encoding="utf-8") != data:
            raise SystemExit("Bundled GitHub runner catalog is stale")
    else:
        DESTINATION.write_text(data, encoding="utf-8")


if __name__ == "__main__":
    main()
