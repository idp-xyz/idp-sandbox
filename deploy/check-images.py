#!/usr/bin/env python3
"""Every base image this repository builds on is the platform mirror's (ghcr.io/idp-xyz/mirror:<tag>, whose digest releases/mirror-images.yaml pins), never a floating
name from Docker Hub or an image by its source (delivered-files-design-v2.md appendix 4, 4).

  * Dockerfiles: a FROM is `scratch`, a stage declared earlier with AS, an ${ARG}, or the mirror's; any other, a bare `python` or `alpine` included, is refused.
    An ARG that a FROM uses must default to the mirror's (a bare name too); any ARG default that looks like an image (a ':' or a '/') is the mirror's.
  * Scripts: every `--build-arg NAME=value` and every `${NAME:-value}` whose NAME is used by a FROM or says image (BASE, IMAGE, IMG) has the mirror's name, one of this
    repository's own images (idp-...), or a variable.

  python3 deploy/check-images.py [DIR]    exit 1 with a line for each name that is not the mirror's
"""
import os
import re
import sys

MIRROR = "ghcr.io/idp-xyz/mirror:"
root = sys.argv[1] if len(sys.argv) > 1 else os.path.join(os.path.dirname(os.path.abspath(__file__)), "..")
SKIP = {".git", "build", "node_modules", "__pycache__"}
bad = []


def files(pred):
    for d, dirs, names in os.walk(root):
        dirs[:] = [x for x in dirs if x not in SKIP]
        for n in names:
            if pred(n):
                yield os.path.join(d, n)


def ok_value(v):
    v = v.strip().strip("\"'")
    return v.startswith(MIRROR) or v.startswith("$") or re.match(r"^idp-[a-z0-9-]+(:[\w.-]+)?$", v) is not None


from_args = set()  # the ARG names a FROM uses
for f in files(lambda n: n.startswith("Dockerfile")):
    stages, defaults = set(), {}
    lines = open(f, encoding="utf-8").read().replace("\\\n", " ").split("\n")
    for line in lines:
        m = re.match(r"^ARG\s+(\w+)=(\S*)", line)
        if m:
            defaults[m.group(1)] = m.group(2)
        m = re.match(r"^FROM\s+(--platform=\S+\s+)?(\S+)(\s+AS\s+(\S+))?", line, re.I)
        if not m:
            continue
        img = m.group(2)
        var = re.match(r"^\$\{?(\w+)\}?$", img)
        if var:
            from_args.add(var.group(1))
            if var.group(1) in defaults and not defaults[var.group(1)].startswith(MIRROR):
                bad.append("%s: ARG %s defaults to %s, which a FROM uses and is not the mirror's" % (f, var.group(1), defaults[var.group(1)]))
        elif not (img == "scratch" or img.lower() in stages or img.startswith(MIRROR)):
            bad.append("%s: FROM %s is not the mirror's" % (f, img))
        if m.group(4):
            stages.add(m.group(4).lower())
    for name, val in defaults.items():
        if re.search(r"[:/]", val) and not val.startswith(MIRROR):
            bad.append("%s: ARG %s default %s is not the mirror's" % (f, name, val))

imagey = re.compile(r"BASE|IMAGE|IMG|FROM", re.I)
for f in files(lambda n: n.endswith(".sh")):
    text = open(f, encoding="utf-8").read().replace("\\\n", " ")
    for m in re.finditer(r"--build-arg[ =]+[\"']?(\w+)=(\"[^\"]*\"|'[^']*'|\S*)", text):
        name, val = m.group(1), m.group(2)
        if (name in from_args or imagey.search(name)) and not ok_value(val):
            bad.append("%s: --build-arg %s=%s is not the mirror's" % (f, name, val))
    for m in re.finditer(r"\$\{(\w+):-([^}]*)\}", text):
        name, val = m.group(1), m.group(2)
        if (name in from_args or imagey.search(name)) and val and not re.fullmatch(r"[0-9]+|true|false", val) and not ok_value(val):
            bad.append("%s: ${%s:-%s} is not the mirror's" % (f, name, val))

for b in sorted(set(bad)):
    print(b, file=sys.stderr)
sys.exit(1 if bad else 0)
