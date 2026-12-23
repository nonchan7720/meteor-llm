r"""Writes testdata/documents.json: what PyYAML's safe_load makes of YAML documents, read as LiteLLM reads its
config file (text, in UTF-8).

Run it, from the repository root, with a Python that has PyYAML 6.0.3, the version of LiteLLM's own image
(6.0.4, which LiteLLM takes too, merges mappings with the same keys otherwise):

    uv run --isolated --no-project --with pyyaml==6.0.3 python pkg/infrastructure/pyyaml/testdata/gen/documents.py
"""

import base64
import datetime
import io
import json
import pathlib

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
          "!!pairs [a: 1, a: 2]", "!!int '１２'", "!!int '٣_٠'", "!!int '0b١'", "!!int '0x１f'", "!!int '٠'", "!!int '１:30'", "!!int ' 5 '", "!!int '5²'",
          "!!float '１.５'", "!!float '1e٣'", "!!float '１:30'", "!!float '٠x1'", "!!float infinity", "!!float '1_0'", "!!map [1]", "!!seq {a: 1}", "!!str [1]", "2024-10-21 10:11:12", "2024-10-21 10:11:12 +09:00"]

MERGES = """a: &a {x: 1, y: 2}
b: &b {y: 3, z: 4}
c: &c {<<: *a, w: 5}
d: {%s}
"""

DOCUMENTS = [
    *(f"k: {s}\n" for s in SCALARS + TAGGED),
    *(f"{s}: v\n" for s in ("yes", "no", "null", "~", "010", "1.0", "2024-10-21", "=", "<<", '"<<"', "'010'", "[a]", "{a: 1}", "? a\n", "''")),
    *(MERGES % s for s in ("<<: *a", "<<: [*a, *b]", "<<: [*b, *a]", "<<: *a, <<: *b", "<<: *b, <<: *a", "<<: *a, x: 7, <<: *b", "<<: [*a, *b], <<: {x: 5}", "<<: {x: 5}, <<: [*a, *b]", "x: 9, <<: *a", "<<: *a, x: 9", "<<: *c, y: 0",
                           "<<: [*c, *b]", "<<: []", "<<: 1", "<<: [1]", "<<: ", '"<<": *a', "<<: {q: 1}", "*a : 1", "k: *a, <<: *a", "=: 1")),
    # keys that are written twice
    "a: 1\nb: 2\na: 3\n", "a: {x: 1}\na: {y: 2}\n", "1: a\n1.0: b\ntrue: c\n01: d\n", "0: a\nno: b\n", "yes: a\n'yes': b\ntrue: c\n", "~: a\nnull: b\n'': c\n",
    "2024-10-21T10:00:00Z: a\n2024-10-21T19:00:00+09:00: b\n", "2024-10-21T10:00:00Z: a\n2024-10-21T10:00:00: b\n2024-10-21: c\n2024-10-21T10:00:00-00:00: d\n",
    "2024-10-21: a\n2024-10-21T00:00:00: b\n2024-10-21: c\n", "0001-01-01T00:00:00+01:00: a\n0001-01-01T00:00:00Z: b\n",
    "a: &a {one: 1, two: 2}\nb: &b {two: 3, é: 4}\nc: {<<: [*a, *b]}\nd: {<<: *a, <<: *b}\ne: {<<: [*b, *a, *b], one: 0}\nf: &f {<<: *a, two: 5}\ng: {<<: *f, <<: *a}\n",
    "a: &a {<<: {x: 1}, x: 2}\nb: {<<: *a}\n", "<<: {é: 1, '': 1, 日: 1}\n? <<\n: {é: 2, '': 2, 日: 2}\n", "a: {<<: {? [1] : 1}}\n",
    "{<<: {a: 1}, a: 2, <<: {a: 3, b: 4}}\n", "<<: {a: 1}\nb: 2\n<<: {a: 3, b: 4}\n", "<<: [{a: 1}, {a: 2}]\n<<: [{a: 3}, {a: 4}]\n",
    # anchors
    "a: &x 1\nb: *x\n", "a: &x {k: [1, 2]}\nb: *x\nc: *x\n", "a: *x\n", "a: &x 1\nb: &x 2\nc: *x\n", "b: *x\na: &x 1\n", "a: &x yes\nb: *x\n",
    # streams
    "", "\n", "# c\n", "---\n", "--- a\n", "a: 1\n...\n", "a: 1\n---\n", "a: 1\n---\nb: 2\n", "---\na: 1\n---\n---\n", "...\n", "a: 1\n... x\n",
    "%YAML 1.1\n---\na: yes\n", "%YAML 1.2\n---\na: yes\nb: 010\n", "%YAML 2.0\n---\na: 1\n", "%TAG !e! tag:yaml.org,2002:\n---\na: !e!int '7'\n", "%FOO x\n---\na: 1\n",
    *(f"%FOO\n---{t}" for t in ("1.5", "&x ", "a: 1\n", "-\n", " a", "\ta\n", "", "\r\na: 1\n", "\u0085a: 1\n", "\u2028a: 1\n", "'a'", "#c\n", "\n--- a\n")),
    *(f"%{d}\n---a: 1\n" for d in ("YAML 1.1", "YAML 1.2", "TAG !e! tag:e,2000:")), "---a: 1\n", "%FOO\n# c\n\n---1.5\n", "%FOO\na: 1\n", "%FOO\n", "%FOO\n---\n---1.5\n",
    # block scalars and lines
    "k: |\n  a\n  b\n", "k: |-\n  a\n\n", "k: |+\n  a\n\n", "k: >\n  a\n  b\n\n  c\n", "k: >-\n  yes\n", "k: |2\n   a\n", "k: a\n  b\n", "k: 'a\n\n  b'\n", 'k: "a\\\n  b"\n',
    "a: 1\r\nb: |\r\n  x\r\n  y\r\n", "a: 1\rb: 2\r", "k: >\n  010\n", "k: a # c\n", "k: a#c\n", "k: 'a' #c\n",
    *(f"k: ! |\n  {v}\n" for v in ("yes", "5", "0", "010", "0x1F", "0b1", "1:30", "1.5", "1:30.5", ".inf", ".nan", "~", "2024-10-21", "2024-10-21 10:11:12Z", "a", "=", "<<")),
    "k: ! |\n\n", "k: ! |-\n  yes\n", "k: ! |+\n  5\n\n", "k: ! >\n  true\n", "! |\n  no\n", "k: ! \"yes\\n\"\n", "? ! |\n  5\n: a\n", "? ! |\n  <<\n: {a: 1}\n", "k: !!timestamp \"2024-10-21\\n\"\n",
    "k: !!bool \"yes\\n\"\n", "k: !!int \"5\\n\"\n", "k: !!null \"~\\n\"\n",
    # tabs
    "a:\n\tb: 1\n", "a:\tb\n", "- a\n-\tb\n", "a: |\n  x\ty\n", "a: 'x\ty'\n", "a: 1\n\t\nb: 2\n", "[a,\tb]\n",
    "a: 1\t# c\n", "a: \t\n", "a: 1\t\n", "a: x\ty\n", "a:\t\n", "a: 1\n\t# c\n", "a: 'x'\t# c\n", "a: 'x'#\tc\n", "a: x#\tc\n", "a: x # \tc\n", "a:\n  b\n\tc\n",
    "a: |\t\n  x\n", "a: | #\tc\n  x\n", "a: |\n\tx\n", "a: |\n  x\n\t\nb: 1\n", "a: |\n  x\n \ty\n", "a: |\n  x\n  \ty\n", "a: |2\n  x\n\t\n", "a: >\n x\n \t\n x\n", "a: |\nb: 1\t\n",
    "- a: |\n   \tx\n", "- |\n \tx\n-\t\n", "k:\n    |\n  \tx\n", "k:\n- |\n \tx\n", "|-\n \tx\n", "k: >+\n\n    \tx\n    y\n", "k:\n  |\n              \tx\n", "'a':\n - |2-\n   \tx\n", '"a\t\n \tb": 1\n', "'a\t\n\tb'\n", "a: [1\t]\n", "a: [\n\t1]\n", "a: {b: 1,\n\tc: 2}\n",
    "a: [x,#\tc\n b]\n", "a: x,#\tc\n", "a: &x\t1\n", "a: !!str\t1\n", "a: &x 1\nb: *x\t\n", "? a\t\n: b\n", "?\ta\n", "---\t\na: 1\n", "--- \t\n", "a: 1\n...\t\n", "a: 1\n---\ta\n",
    "%YAML 1.1\t\n---\na: 1\n", "%YAML 1.1 #\tc\n---\na: 1\n", "%FOO \tx\n---\na: 1\n", "\t\n", "a: 1\n\t", "a: -\tb\n", "a: b\\\tc\n", 'a: "\\\t"\n',
    # structure
    "- a\n- b: 1\n  c: 2\n- - d\n", "a:\n- 1\n- 2\n", "a: [1, two, 3.0, yes, ]\n", "{a: 1, b, c: }\n", "{a:}\n", "[?]\n", "{?:a, ?:! '010', b: 1}\n", "[?, a]\n", "[? , ?\n , ! '010', ?]\n", "{?, a: ?}\n", "{?}\n", "{a: [? # c\n ], b: [? b, ? : c]}\n", "[?,, a]\n",
    "[? : ! '010', ?]\n", "a: !!binary =\n", "a: !!binary aG==aG\n", "a: !!binary aGk==\n", "a: !!binary aGk=aGk\n", "a: !!binary a=Gk=\n", "a: !!binary aG=k\n", "a: !!binary aGkx=\n", "a: !!binary aG=\n", "[a:, b:]\n", "{a:, b: {c:}, d: [e:[1], ! '010']}\n", "{a:{b: 1}, 'c':}\n", "[a:b, http://x:]\n", "[a: 1, b: 2]\n", "a: {b: [c, {d: e}]}\n", "a: b: c\n", "a: 1\n b: 2\n", "a\nb: 1\n",
    "a: [1\n", "a: }\n", "{\"a\":1}\n", "? a\n: b\n? c\n", "- \n- ~\n- ''\n", "a: @x\n", "a: `x`\n", "a: %x\n", "plain\n", "- [a, b]: c\n",
    # characters
    "\ufeffa: 1\n", "\ufeff# c\na: yes\n", "a: \ufeffb\n", "a: 日本\n", "a: \u00a0\n", "a: x\u0085b: 2\n", "a: x\u2028y\n", "a: \x01\n", "a: \x7f\n", "a: \U0001f600\n", 'a: "\\u65e5\\U0001F600"\n',
    'a: "\\/"\n', 'a: "\\ud83d\\ude00"\n', '{"x \\uD83D\\uDE00\\ud83d\\ude00 y": ! "010", b: "\\\\ud83d"}\n', 'a: "\\ud83d\\ude00\n  b": ! "010"\n', "a: '\\ud83d\\ude00'\nb: \\ud83d\\ude00\n",
    '{"\\/\\/": ! "010", "\\\\/": "\\/\\ud83d\\ude00"}\n', "'\\/': 1\n",
    'a: "\\ud83d\\u0041"\n', "\ufeff\ufeffa: 1\n", "\ufeff\ufeff# c\n", "\ufeff\ufeff\n", "a: 1\n\ufeff\n", "a: 1\n---\n\ufeffb: 1\n", "\ufeff---\na: 1\n", "\ufeff%YAML 1.1\n---\na: 1\n", "- \ufeff\n", "\ufeff \ufeffa\n",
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
        case tuple():
            return ["tuple", [value(x) for x in v]]
        case list():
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
with open(pathlib.Path(__file__).parent.parent / "documents.json", "w", encoding="utf-8") as f:
    f.write('{"pyyaml": %s, "cases": [\n' % json.dumps(yaml.__version__))
    f.write(",\n".join(json.dumps(c, ensure_ascii=True) for c in cases))
    f.write("\n]}\n")
