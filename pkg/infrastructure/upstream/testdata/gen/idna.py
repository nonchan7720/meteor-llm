"""The tables of upstream's port of idna.encode, and its golden cases, written by the Python of the
pinned LiteLLM image (v1.113.0, test/compat's), whose httpx encodes a host that is not ASCII with
idna.encode(host.lower()).

Run it inside that image, offline, from the repository root (both files must exist and be
writable by the image's user):

    touch pkg/infrastructure/upstream/idnadata.go pkg/infrastructure/upstream/testdata/idna_golden.json
    chmod 666 pkg/infrastructure/upstream/idnadata.go pkg/infrastructure/upstream/testdata/idna_golden.json
    docker run --rm --network none -v "$PWD/pkg/infrastructure/upstream:/pkg" --entrypoint python \
      ghcr.io/berriai/litellm@sha256:fa0193a7d76e0c23df25d7dc1012724a18e833267242572001a7b470f4e1c982 \
      -I /pkg/testdata/gen/idna.py
    gofmt -w pkg/infrastructure/upstream/idnadata.go
    chmod 644 pkg/infrastructure/upstream/idnadata.go pkg/infrastructure/upstream/testdata/idna_golden.json

The tables are what check_label reads of a code point: its IDNA 2008 class (idnadata, PVALID,
CONTEXTJ or CONTEXTO), and for those code points their bidirectional class, whether they are a mark
and of combining class 9 (unicodedata), their joining type and script (idnadata); and what
str.lower reads: each code point's lowercase (all but U+0130 map to one code point) and which are
cased or case-ignorable (its Final_Sigma rule). A code point of no class fails check_label
whatever else it is, so nothing else is kept of it.
"""

import base64
import json
import random
import sys
import unicodedata

import idna
import idna.idnadata as idnadata
from httpx._urlparse import encode_host
from idna.intranges import intranges_contain

OUT_GO = "/pkg/idnadata.go"
OUT_GOLDEN = "/pkg/testdata/idna_golden.json"
MAX = 0x110000
SURROGATES = range(0xD800, 0xE000)

CLASSES = ("PVALID", "CONTEXTJ", "CONTEXTO")
JOINING = ("C", "D", "L", "R", "T")
SCRIPTS = ("Greek", "Hebrew", "Hiragana", "Katakana", "Han")


def lookup(cp, table, names):
    for i, name in enumerate(names):
        if intranges_contain(cp, table[name]):
            return i + 1
    return 0


def attrs(cp):
    cls = lookup(cp, idnadata.codepoint_classes, CLASSES)
    if cls == 0:
        return None
    ch = chr(cp)
    return (
        cls,
        unicodedata.bidirectional(ch),
        unicodedata.category(ch)[0] == "M",
        unicodedata.combining(ch) == 9,
        lookup(cp, idnadata.joining_types, JOINING),
        lookup(cp, idnadata.scripts, SCRIPTS),
    )


def runs(value):
    """[(start, value)] of each run of code points with the same value, the first from 0."""
    out = []
    prev = object()
    for cp in range(MAX):
        v = value(cp)
        if v != prev:
            out.append((cp, v))
            prev = v
    return out


def b64(data):
    s = base64.b64encode(bytes(data)).decode()
    return "\n".join(s[i : i + 96] for i in range(0, len(s), 96))


def case_ignorable(ch):
    # str.lower's Final_Sigma context, as it answers: a case-ignorable code point is skipped on both
    # sides of the sigma
    return ("A" + ch + "Σ").lower()[-1] == "ς" and ("AΣ" + ch).lower()[1] == "ς"


def cased(ch):
    return ("A" + ch + "Σ").lower()[-1] == "ς"


def case_kind(cp):
    if cp in SURROGATES:
        return 0
    ch = chr(cp)
    if case_ignorable(ch):
        return 1
    return 2 if cased(ch) else 0


def lower_runs():
    """(start, count, stride, delta) of the code points whose lowercase is one other code point."""
    deltas = []
    for cp in range(MAX):
        if cp in SURROGATES or cp == 0x130:
            continue
        low = chr(cp).lower()
        if low != chr(cp):
            assert len(low) == 1, hex(cp)
            deltas.append((cp, ord(low) - cp))
    out = []
    for cp, d in deltas:
        if out:
            start, count, stride, delta = out[-1]
            last = start + (count - 1) * stride
            if delta == d and (count == 1 and cp - last <= 2 or count > 1 and cp - last == stride):
                out[-1] = (start, count + 1, cp - last if count == 1 else stride, delta)
                continue
        out.append((cp, 1, 1, d))
    return out


def write_go():
    attr_index = {}
    idna_runs = runs(attrs)
    data = bytearray()
    for start, a in idna_runs:
        if a is not None and a not in attr_index:
            attr_index[a] = len(attr_index) + 1
        data += start.to_bytes(3, "big") + bytes([attr_index.get(a, 0)])
    case_data = bytearray()
    for start, kind in runs(case_kind):
        case_data += start.to_bytes(3, "big") + bytes([kind])
    lower_data = bytearray()
    for start, count, stride, delta in lower_runs():
        lower_data += start.to_bytes(3, "big") + count.to_bytes(2, "big") + bytes([stride])
        lower_data += delta.to_bytes(3, "big", signed=True)
    attr_lines = "\n".join(
        f"\t{{class: {cls}, bidi: {json.dumps(bidi)}, mark: {str(mark).lower()}, virama: {str(virama).lower()}, "
        f"joining: {joining}, script: {script}}},"
        for (cls, bidi, mark, virama, joining, script) in attr_index
    )
    with open(OUT_GO, "w") as f:
        f.write(
            f"""// Code generated by testdata/gen/idna.py from Python {sys.version.split()[0]} (unicodedata
// {unicodedata.unidata_version}) and idna {idna.__version__} (idnadata {idnadata.__version__}). DO NOT EDIT.

package upstream

// idnaAttrs are the code point attributes check_label reads, idnaAttrs[0] those of a code point
// of no IDNA 2008 class.
var idnaAttrs = [...]idnaAttr{{
\t{{}},
{attr_lines}
}}

// idnaRunsData is, for each run of code points of the same attributes, its first code point (3
// bytes) and its index in idnaAttrs (1 byte).
const idnaRunsData = `
{b64(data)}`

// caseRunsData is, for each run of code points of the same Final_Sigma kind, its first code point
// (3 bytes) and the kind (1 byte: 0 neither, 1 case-ignorable, 2 cased).
const caseRunsData = `
{b64(case_data)}`

// lowerRunsData is, for each run of code points whose lowercase is the code point delta on, its
// first code point (3 bytes), the count of code points (2 bytes), the stride between them (1 byte)
// and delta (3 bytes, signed).
const lowerRunsData = `
{b64(lower_data)}`
"""
        )


def golden_hosts():
    hosts = [
        # the earlier probes
        "münchen.de", "ＡＢＣ.com", "ß.de", "a_b.ü", "Ü.de", "例え.テスト", "é.", "☃.com", "a\u200db.ü",
        "-ü.de", "ü-.de", "xn--ü.de", "١.ü", "ü..de", "ü。de", "é..", ".é", "ab--c.ü", "xn--tda.com",
        "XN--TDA.com", "ü.xn--zz", "ϑ.de", "ǅ.de", "ü.de.", "ü", "ü.", "ü..", "。", "ü｡de", "ü．de",
        # symbols and other code points IDNA 2008 disallows
        "\u2603", "\u2603.de", "a\u2603b.ü", "😀.de", "ü.😀", "\u00a0ü", "ü\u00ad", "\ue000.ü", "\U0010fffd.ü",
        "Ⅻ.de", "ℌ.de", "ﬁ.de", "ü\u200b", "ü\ufeff", "ü\x7f",
        # lowercase as str.lower writes it
        "İ.de", "İstanbul.ü", "K.ü", "ẞ.de", "ΑΣ.de", "ΑΣ", "Σ.de", "aΣb.ü", "ΑΣ.Σ", "Α.Σ", "ΑΣ'Σ.ü",
        "ΑΣ\u0301", "ΑΣ\u0301.ü", "\u0301Σ", "ΣΑ", "ΆΣ", "ᏚᎢᎵᎬᎢᎬᏒ.ü", "Ꭰ.ü", "ϴ.de", "Ω.de", "Å.de",
        "ǅǈǋ.ü", "ᾈ.ü", "ⓐ.ü", "Ⓐ.ü", "𐐀.ü", "𞤀.ü", "Ა.ü", "ꭰ.ü",
        # CONTEXTO
        "l·l.ü", "a·b.ü", "·l.ü", "l·.ü", "l·l·l.ü", "\u0375α.ü", "α\u0375.ü", "\u0375a.ü", "\u0375",
        "א׳.ü", "a׳.ü", "׳א.ü", "א״.ü", "ア・ア", "a・b.ü", "・.ü", "漢・", "ひ・", "٠١.ü", "٠۰.ü", "ب٠.ü",
        "ب۰.ü", "۰۱.ü", "ب٠١.ü",
        # CONTEXTJ
        "क्\u200cष", "क\u200cष", "क्\u200dष", "क\u200dष", "ب\u200cب", "ب\u200cا", "ا\u200cب", "a\u200cb.ü",
        "ب\u064b\u200c\u064bب", "\u200cب", "ب\u200c", "\u200d",
        # bidi
        "ابc", "1اب", "اب1", "اب١", "א1٠", "אב.ü", "אa.ü", "aא.ü", "א-ב", "א\u05b0", "\u05b0א",
        "ab١", "a١.ü", "١a", "a\u0301b.ü", "اب-", "ا.ب", "א1", "1א", "a1", "ا٠1",
        # NFC and marks
        "e\u0301.de", "é.de", "\u0301a.ü", "\u0301", "a\u0301", "Å.ü", "Å.ü", "ḍ̇.ü", "ḍ̇.ü", "\u1100\u1161.ü",
        "가.ü", "\u0915\u093c.ü", "क़.ü",
        # hyphens
        "ü--x", "üx--y", "ab--ü", "-ü", "ü-", "ü-x", "--ü", "a-b.ü",
        # A-labels
        "xn--tda.ü", "xn--TDA.ü", "xn---bbk.ü", "xn--bbk.ü", "xn--.ü", "xn--a-.ü", "xn--zz.ü", "xn--abc.ü",
        "xn--ls8h.ü", "xn--n3h.ü", "xn--mnchen-3ya.ü", "xn--Mnchen-3ya.ü", "xn--mnchen-3yA.ü",
        "xn--mnchen-3ya-.ü", "xn--a.ü", "xn--99999999999.ü", "xn--zzzzzzzzzzzzzzzzz.ü", "xn--ab_c-.ü",
        "xn--a_b-3ya.ü", "xn--A-.ü", "xn--1ca.ü", "xn--0ca.ü", "xn--9ca.ü", "xn--e-ufa.ü", "xn--ngbc5azd.ü",
        "xn--4gbrim.ü", "xn--ss-.ü", "xn--zca.ü", "xn--bea.ü", "xn--d1acufc.ü", "xn--p1ai.ü", "xn--80ak6aa92e.ü",
        "xn--11b5bs3a9aj6g.ü", "xn--a-ecp.ü", "xn--0zwm56d.ü", "xn--ses554g.ü", "xn----ufa.ü", "xn---tda.ü",
        "xn--tda-.ü", "xn--ab--tda.ü", "xn--u-ccb.ü",
        # ASCII labels
        "a_b.ü", "a b.ü", "a!.ü", "a*.ü", "123.ü", "0.ü", "a" * 63 + ".ü", "a" * 64 + ".ü",
        "ab-.ü", "-ab.ü", "ab--cd.ü", "abc--d.ü",
        # lengths
        "ü" * 59 + ".de", "ü" * 60 + ".de", "ü" * 63, "ü" * 64, "a" * 63 + "." + "a" * 63 + "." + "a" * 63 + ".ü" + "a" * 59,
        ("a" * 62 + ".") * 4 + "ü", ("a" * 62 + ".") * 3 + "a" * 61 + ".ü", ("a" * 62 + ".") * 3 + "a" * 61 + ".üü",
        ("a" * 62 + ".") * 3 + "a" * 63 + ".ü", "ü." + "a." * 125 + "b", "ü." + "a." * 125 + "b.", "ü." + "a." * 126,
        "ü." + "a." * 127, "ü" * 1024, "ü" * 1025, "ü" * 254, "ü" * 255,
        # unassigned in unicodedata, newer in idnadata
        "\u0378.ü", "\U0001e5d0.ü", "\U00011f00.ü", "\u088f.ü", "\u1c89.ü", "\U00016ea0.ü", "\U0001f8c0.ü",
    ]
    rnd = random.Random(20261222)
    allowed = [cp for cp in range(MAX) if attrs(cp) is not None]
    marks = [cp for cp in allowed if unicodedata.category(chr(cp))[0] == "M"]
    rtl = [cp for cp in allowed if unicodedata.bidirectional(chr(cp)) in ("R", "AL", "AN")]
    contexts = [
        cp for cp in range(MAX)
        if intranges_contain(cp, idnadata.codepoint_classes["CONTEXTJ"])
        or intranges_contain(cp, idnadata.codepoint_classes["CONTEXTO"])
    ]
    disallowed = [cp for cp in range(0x80, MAX) if cp not in SURROGATES and attrs(cp) is None]
    upper = [cp for cp in range(0x80, MAX) if cp not in SURROGATES and chr(cp).lower() != chr(cp)]
    ascii_ = [ord(c) for c in "abcdefghijklmnopqrstuvwxyz0123456789-_.ABCXN"]
    pools = (allowed, allowed, marks, rtl, contexts, disallowed, upper, ascii_, [0x3a3, 0x2e, 0x3002, 0x200c, 0x200d])
    for _ in range(3000):
        n = rnd.choice((1, 2, 3, 4, 6, 10))
        cps = [rnd.choice(rnd.choice(pools)) for _ in range(n)]
        host = "".join(map(chr, cps))
        if host.isascii():
            host += "ü"
        if rnd.random() < 0.3:
            host += rnd.choice((".de", ".ü", ".", ".xn--tda"))
        hosts.append(host)
    # labels of one script, as a host names them
    for pool in (rtl, marks, contexts, allowed):
        for _ in range(300):
            hosts.append("".join(chr(rnd.choice(pool)) for _ in range(rnd.choice((1, 2, 3, 5)))))
    return list(dict.fromkeys(h for h in hosts if not h.isascii()))


def write_golden():
    cases = []
    for host in golden_hosts():
        try:
            want = encode_host(host)
        except Exception:
            want = None
        cases.append({"host": host, "encoded": want})
    with open(OUT_GOLDEN, "w") as f:
        json.dump({"cases": cases}, f, ensure_ascii=False, indent=0)
        f.write("\n")


write_go()
write_golden()
