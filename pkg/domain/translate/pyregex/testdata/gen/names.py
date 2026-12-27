"""Writes names.txt.gz for package pyregex: the characters unicodedata.lookup() finds by name in the
Python of the pinned LiteLLM image (3.13, Unicode 15.1), which re reads \\N{...} with.

The first lines, "*PREFIX;FIRST;LAST", are the ranges whose names are PREFIX and the code point; the
others, "NAME;CODE POINT", every other name and alias (without its code point when that is the one
after the line before's), save the Hangul syllables, whose names names.go composes. unicodedata does not list the aliases: NameAliases.txt, beside this file, is
https://www.unicode.org/Public/15.1.0/ucd/NameAliases.txt.

Run it inside the pinned LiteLLM image (v1.113.0), offline, from the repository root:

    docker run --rm --network none --user "$(id -u):$(id -g)" \\
      -v "$PWD/pkg/domain/translate/pyregex:/pkg" --entrypoint python \\
      ghcr.io/berriai/litellm@sha256:fa0193a7d76e0c23df25d7dc1012724a18e833267242572001a7b470f4e1c982 \\
      -I /pkg/testdata/gen/names.py
"""

import gzip
import unicodedata

assert unicodedata.unidata_version == "15.1.0"



def name_of(cp):
    """The name lookup() finds the character by; None when it finds it by none."""
    name = unicodedata.name(chr(cp), None)
    if name is not None:
        return name
    # name() does not know the names of the Tangut ideographs, lookup() does
    name = f"TANGUT IDEOGRAPH-{cp:04X}"
    try:
        found = unicodedata.lookup(name)
    except KeyError:
        assert unicodedata.category(chr(cp)).startswith("C"), hex(cp)
        return None
    assert found == chr(cp)
    return name


ranges, names = [], []
for cp in range(0x110000):
    name = name_of(cp)
    if name is None or name.startswith("HANGUL SYLLABLE "):
        continue
    assert unicodedata.lookup(name) == chr(cp)
    if name.endswith(f"-{cp:04X}"):
        prefix = name[: -len(f"{cp:04X}")]
        if ranges and ranges[-1][0] == prefix and ranges[-1][2] == cp - 1:
            ranges[-1][2] = cp
        else:
            ranges.append([prefix, cp, cp])
    else:
        names.append((name, cp))

with open("/pkg/testdata/gen/NameAliases.txt") as f:
    for line in f:
        if line.strip() and not line.startswith("#"):
            cp, name, _ = line.split(";")
            assert unicodedata.lookup(name) == chr(int(cp, 16)), name
            names.append((name, int(cp, 16)))

text = "".join(f"*{p};{lo:X};{hi:X}\n" for p, lo, hi in ranges)
previous = None
for name, cp in names:
    text += f"{name}\n" if previous is not None and cp == previous + 1 else f"{name};{cp:X}\n"
    previous = cp
with open("/pkg/names.txt.gz", "wb") as f:
    f.write(gzip.compress(text.encode("ascii"), 9, mtime=0))
print(len(ranges), "ranges,", len(names), "names")
