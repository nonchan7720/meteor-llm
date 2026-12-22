r"""Writes testdata/documents.json: what PyYAML's safe_load makes of YAML documents, read as LiteLLM reads its
config file (text, in UTF-8).

Run it inside the pinned LiteLLM image, from the repository root:

    docker run --rm --network none --user "$(id -u):$(id -g)" -v "$PWD/pkg/infrastructure/pyyaml:/pkg" --entrypoint python \
      ghcr.io/berriai/litellm@sha256:fa0193a7d76e0c23df25d7dc1012724a18e833267242572001a7b470f4e1c982 \
      -I /pkg/testdata/gen/documents.py
"""

import base64
import datetime
import io
import json

import yaml

SCALARS = r"""
yes Yes YES yES no No NO on On ON oN off Off OFF y Y n N true True TRUE tRue false False FALSE
~ null Null NULL nUll
0 00 010 08 09 -010 +5 -5 0o17 0x1F 0X1f 0x 0b101 -0b11 0b 0_ 1_000 1__0 _1 1_ 123456789012345678901234567890
1:30 190:20:30 1:60 1:5 -1:30 01:30 0:30 1:30.5 1:1:1.5
1e3 1E3 1.0e3 1.0e+3 1.5E-3 1e-6 1.0e-6 2.5e-06 .5 5. -.5 +.5 .5e+3 . .. 1.2.3 1_0.5_0 1e+3 0.1 4.10 1.0e+16 1.0e+22
5.0e-324 1.7976931348623157e+309 100000000000000000.0 .inf -.INF +.Inf .nan .NAN -.nan inf nan
2024-10-21 2024-1-2 2024-02-30 0000-01-01 2024-10-21-preview 2024-10-21T10:11:12Z 2024-10-21T10:11:12.5+09:00
2024-10-21T1:02:03 2024-10-21T10:11:12-00:00 2024-10-21T25:00:00 2024-10-21T10:11:12.1234567 2024-10-21T10:11:12+5
= << a:b a#b http://x:1/y os.environ/X openai/gpt-4o openai/* sk-1 -x ? - %a @a `a` *a ! | > "yes" 'no' "\x41" "\q" 'it''s'
!!str !!null !!int
""".split()

TAGGED = ["!!str 010", "!!str", "!!int '010'", '!!int "x"', "!!float 1e3", "!!float 5", "!!float abc", '!!bool "Yes"', "!!bool y", "!!bool 1",
          "!!null x", "!!binary aGk=", "!!binary é", "!!timestamp 2024-10-21", "!!timestamp x", "! 010", '! "010"', "!foo x", "!!foo x",
          "!!python/name:os.system", "!!python/object/apply:os.system [x]", "!!map {a: 1}", "!!seq [1]", "!!set {a, b}", "!!omap [a: 1, b: 2]",
          "!!pairs [a: 1, a: 2]", "!!map [1]", "!!seq {a: 1}", "!!str [1]", "2024-10-21 10:11:12", "2024-10-21 10:11:12 +09:00"]

MERGES = """a: &a {x: 1, y: 2}
b: &b {y: 3, z: 4}
c: &c {<<: *a, w: 5}
d: {%s}
"""

DOCUMENTS = [
    *(f"k: {s}\n" for s in SCALARS + TAGGED),
    *(f"{s}: v\n" for s in ("yes", "no", "null", "~", "010", "1.0", "2024-10-21", "=", "<<", '"<<"', "'010'", "[a]", "{a: 1}", "? a\n", "''")),
    *(MERGES % s for s in ("<<: *a", "<<: [*a, *b]", "<<: [*b, *a]", "<<: *a, <<: *b", "x: 9, <<: *a", "<<: *a, x: 9", "<<: *c, y: 0",
                           "<<: [*c, *b]", "<<: []", "<<: 1", "<<: [1]", "<<: ", '"<<": *a', "<<: {q: 1}", "*a : 1", "k: *a, <<: *a", "=: 1")),
    # keys that are written twice
    "a: 1\nb: 2\na: 3\n", "a: {x: 1}\na: {y: 2}\n", "1: a\n1.0: b\ntrue: c\n01: d\n", "0: a\nno: b\n", "yes: a\n'yes': b\ntrue: c\n", "~: a\nnull: b\n'': c\n",
    # anchors
    "a: &x 1\nb: *x\n", "a: &x {k: [1, 2]}\nb: *x\nc: *x\n", "a: *x\n", "a: &x 1\nb: &x 2\nc: *x\n", "b: *x\na: &x 1\n", "a: &x yes\nb: *x\n",
    # streams
    "", "\n", "# c\n", "---\n", "--- a\n", "a: 1\n...\n", "a: 1\n---\n", "a: 1\n---\nb: 2\n", "---\na: 1\n---\n---\n", "...\n", "a: 1\n... x\n",
    "%YAML 1.1\n---\na: yes\n", "%YAML 1.2\n---\na: yes\nb: 010\n", "%YAML 2.0\n---\na: 1\n", "%TAG !e! tag:yaml.org,2002:\n---\na: !e!int '7'\n", "%FOO x\n---\na: 1\n",
    # block scalars and lines
    "k: |\n  a\n  b\n", "k: |-\n  a\n\n", "k: |+\n  a\n\n", "k: >\n  a\n  b\n\n  c\n", "k: >-\n  yes\n", "k: |2\n   a\n", "k: a\n  b\n", "k: 'a\n\n  b'\n", 'k: "a\\\n  b"\n',
    "a: 1\r\nb: |\r\n  x\r\n  y\r\n", "a: 1\rb: 2\r", "k: >\n  010\n", "k: a # c\n", "k: a#c\n", "k: 'a' #c\n",
    # tabs
    "a:\n\tb: 1\n", "a:\tb\n", "- a\n-\tb\n", "a: |\n  x\ty\n", "a: 'x\ty'\n", "a: 1\n\t\nb: 2\n", "[a,\tb]\n",
    # structure
    "- a\n- b: 1\n  c: 2\n- - d\n", "a:\n- 1\n- 2\n", "a: [1, two, 3.0, yes, ]\n", "{a: 1, b, c: }\n", "[a: 1, b: 2]\n", "a: {b: [c, {d: e}]}\n", "a: b: c\n", "a: 1\n b: 2\n", "a\nb: 1\n",
    "a: [1\n", "a: }\n", "{\"a\":1}\n", "? a\n: b\n? c\n", "- \n- ~\n- ''\n", "a: @x\n", "a: `x`\n", "a: %x\n", "plain\n", "- [a, b]: c\n",
    # characters
    "\ufeffa: 1\n", "\ufeff# c\na: yes\n", "a: \ufeffb\n", "a: 日本\n", "a: \u00a0\n", "a: x\u0085b: 2\n", "a: x\u2028y\n", "a: \x01\n", "a: \x7f\n", "a: \U0001f600\n", 'a: "\\u65e5\\U0001F600"\n',
]
BYTES = [b"a: \xff\n", "a: é\n".encode("latin-1"), "a: 1\n".encode("utf-16"), "a: 1\n".encode("utf-16-le")]


def value(v):
    """v with the type of each value, a scalar as str() writes it."""
    match v:
        case None:
            return ["null", "null"]
        case bool():
            return ["bool", str(v).lower()]
        case int():
            return ["int", str(v)]
        case float():
            return ["float", {"inf": ".inf", "-inf": "-.inf", "nan": ".nan"}.get(repr(v), repr(v))]
        case str():
            return ["str", v]
        case bytes():
            return ["binary", base64.b64encode(v).decode()]
        case datetime.date():
            return ["timestamp", str(v)]
        case list() | tuple():
            return ["seq", [value(x) for x in v]]
        case dict():
            return ["map", [[value(k), value(x)] for k, x in v.items()]]
        case set():
            return ["set", sorted(value(k) for k in v)]
    raise TypeError(type(v))


def read(document):
    try:
        return {"value": value(yaml.safe_load(io.TextIOWrapper(io.BytesIO(document), encoding="utf-8")))}
    except Exception as e:
        return {"error": type(e).__name__}


cases = []
for d in [*(d.encode() for d in DOCUMENTS), *BYTES]:
    try:
        name = {"document": d.decode()}
    except UnicodeDecodeError:
        name = {"base64": base64.b64encode(d).decode()}
    cases.append({**name, **read(d)})
with open("/pkg/testdata/documents.json", "w", encoding="utf-8") as f:
    f.write('{"pyyaml": %s, "cases": [\n' % json.dumps(yaml.__version__))
    f.write(",\n".join(json.dumps(c, ensure_ascii=True) for c in cases))
    f.write("\n]}\n")
