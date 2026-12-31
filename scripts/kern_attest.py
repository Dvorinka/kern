#!/usr/bin/env python3
"""Create a KERN-signed in-toto/SLSA DSSE provenance bundle from a KERN job.

Runs inside a workflow job with `permissions: {id-token: write}` and a
configured KERN job OIDC issuer. Reads ACTIONS_ID_TOKEN_REQUEST_URL and
ACTIONS_ID_TOKEN_REQUEST_TOKEN, hashes the requested files, asks the KERN
control plane to sign an in-toto Statement v1, and writes the DSSE envelope.

Usage:
  kern_attest.py --subject-path 'dist/*' --output dist/provenance.intoto.dsse.json
  kern_attest.py --subject-checksums dist/SHA256SUMS --output dist/provenance.intoto.dsse.json
"""

import argparse
import glob
import hashlib
import json
import os
import sys
import urllib.error
import urllib.parse
import urllib.request


def fail(message):
    print(message, file=sys.stderr)
    return 2


def sha256_file(path):
    h = hashlib.sha256()
    with open(path, "rb") as f:
        for chunk in iter(lambda: f.read(1024 * 1024), b""):
            h.update(chunk)
    return h.hexdigest()


def subject_name(path):
    try:
        rel = os.path.relpath(path, os.getcwd())
        if not rel.startswith(".."):
            return rel.replace(os.sep, "/")
    except ValueError:
        pass
    return path.replace(os.sep, "/")


def collect_paths(patterns):
    subjects = []
    seen = set()
    for pattern in patterns:
        matches = sorted(glob.glob(pattern, recursive=True))
        if not matches and os.path.exists(pattern):
            matches = [pattern]
        if not matches:
            raise ValueError(f"no files match {pattern!r}")
        files = []
        for match in matches:
            if os.path.isdir(match):
                for root, _, names in os.walk(match):
                    for name in names:
                        files.append(os.path.join(root, name))
            else:
                files.append(match)
        for path in sorted(files):
            name = subject_name(path)
            if name in seen:
                continue
            seen.add(name)
            subjects.append({"name": name, "digest": {"sha256": sha256_file(path)}})
    return subjects


def collect_checksums(file):
    base = os.path.dirname(os.path.abspath(file))
    subjects = []
    with open(file, "r", encoding="utf-8") as f:
        for line in f:
            line = line.strip()
            if not line:
                continue
            parts = line.split(None, 1)
            if len(parts) != 2:
                raise ValueError(f"malformed checksum line {line!r}")
            digest, name = parts[0].lower(), parts[1].lstrip("*")
            if len(digest) != 64 or any(c not in "0123456789abcdef" for c in digest):
                raise ValueError(f"invalid sha256 {parts[0]!r}")
            path = os.path.join(base, name)
            if not os.path.isfile(path):
                raise ValueError(f"checksum subject {name!r} not found next to {file}")
            subjects.append({"name": name.replace(os.sep, "/"), "digest": {"sha256": digest}})
    if not subjects:
        raise ValueError(f"no subjects found in {file}")
    subjects.sort(key=lambda s: s["name"])
    return subjects


def attestation_url(request_url):
    parsed = urllib.parse.urlparse(request_url)
    suffix = "/oidc-token"
    if not parsed.path.endswith(suffix):
        raise ValueError(f"unexpected OIDC request URL path {parsed.path!r}")
    path = parsed.path[: -len(suffix)] + "/attestations"
    return urllib.parse.urlunparse((parsed.scheme, parsed.netloc, path, "", "", ""))


def main():
    parser = argparse.ArgumentParser(description="Sign KERN job build provenance")
    parser.add_argument("--subject-path", action="append", default=[], help="file or glob to attest (repeatable)")
    parser.add_argument("--subject-checksums", default="", help="sha256sum-format file of subjects")
    parser.add_argument("--output", default="provenance.intoto.dsse.json", help="DSSE bundle output path")
    args = parser.parse_args()

    request_url = os.environ.get("ACTIONS_ID_TOKEN_REQUEST_URL", "").strip()
    request_token = os.environ.get("ACTIONS_ID_TOKEN_REQUEST_TOKEN", "").strip()
    if not request_url or not request_token:
        return fail(
            "KERN job OIDC is unavailable: ACTIONS_ID_TOKEN_REQUEST_URL/ACTIONS_ID_TOKEN_REQUEST_TOKEN are not set. "
            "The job must declare permissions: {id-token: write}, run at trusted/protected/deployment trust, "
            "and KERN_OIDC_ISSUER_KEY_FILE must be configured on the KERN API."
        )

    try:
        subjects = []
        if args.subject_checksums:
            subjects.extend(collect_checksums(args.subject_checksums))
        if args.subject_path:
            subjects.extend(collect_paths(args.subject_path))
        if not subjects:
            raise ValueError("supply --subject-path or --subject-checksums")
        endpoint = attestation_url(request_url)
    except ValueError as exc:
        return fail(f"kern_attest: {exc}")

    body = json.dumps({"subjects": subjects}).encode()
    req = urllib.request.Request(
        endpoint,
        data=body,
        method="POST",
        headers={
            "Authorization": f"Bearer {request_token}",
            "Content-Type": "application/json",
            "Accept": "application/json",
        },
    )
    try:
        with urllib.request.urlopen(req, timeout=60) as resp:
            payload = json.loads(resp.read().decode())
    except urllib.error.HTTPError as exc:
        detail = exc.read().decode(errors="replace").strip()
        return fail(f"kern_attest: provenance signing failed ({exc.code}): {detail}")
    except urllib.error.URLError as exc:
        return fail(f"kern_attest: provenance request failed: {exc.reason}")

    bundle = payload.get("bundle")
    if not bundle:
        return fail("kern_attest: response is missing the DSSE bundle")
    out_dir = os.path.dirname(args.output)
    if out_dir:
        os.makedirs(out_dir, exist_ok=True)
    with open(args.output, "w", encoding="utf-8") as f:
        json.dump(bundle, f, indent=2)
        f.write("\n")
    print(
        f"provenance signed: {len(subjects)} subject(s) -> {args.output} "
        f"(issuer={payload.get('issuer')}, key={payload.get('key_id')})"
    )
    return 0


if __name__ == "__main__":
    sys.exit(main())
