# Records loads.json: CPython's json.loads on fixed and random documents, the str of each
# JSONDecodeError (null when the document decodes). Standard library only; run with the Python
# LiteLLM's image ships (3.13), from testdata: python3 -I gen/loads.py > loads.json
import json, random, sys
random.seed(7)
cases = ['', ' ', 'x', '-', '--1', '-x', '0', '01', '1.', '1.e5', '1e', '1e+', '1E-3', '-0.5e10x', '1 2',
 '{', '}', '{"a"', '{"a":', '{"a":1', '{"a":1,', '{"a":1,}', '{"a" 1}', '{a:1}', '{"a":1 "b":2}', '{,}', '{"a":1,,}',
 '[', ']', '[1', '[1,', '[1,]', '[1 2]', '[,]', '[]x', '{}  x', ' {} ', '\n\n  {"a":\n  }', '{"a":1,\n "b"',
 '"', '"abc', '"a\\', '"a\\q"', '"a\tb"', '"\\u12"', '"\\u12', '"\\u12345"', '"\\uzzzz"', '"\\ud800"', '"\\ud800\\udc00"',
 '"\\ud800\\u12"', '"\\ud800\\uzzzz"', '"\\ud800\\', '"\\ud800\\u"', '"\\u1234', '"\\u123"', '\ufeff{}', 'nul', 'null', 'nulll',
 'tru', 'true', 'fals', 'false', 'NaN', 'Na', 'Infinity', 'Infinit', '-Infinity', '-Infinit', '-I', '[NaN, -Infinity]',
 '{"a":[{"b":}]}', '[[[[', '{"é":"ü", "x": é}', '"日本"x', '{"type":"content_block_delta", "index":0,', 'not json',
 '{"type":"ping"} {"a":"é"}', '\r\n\t', '[1,\n\n 2,\n x]', '"a\nb"', '"a\x7fb"', '"\x00"', '{"a":1}\n', '0x10', '.5', '+1',
 '{"a":"\\/\\b\\f\\n\\r\\t\\"\\\\"}', '[true,false,null]', '[1e5, 2.5E-3, -0]', '"\\u00e9"', '{"":""}', '[-]', '[-1-]']
alphabet = '{}[]":,ntfrueals0123456789.-+eE \n\\uNaIy'
for _ in range(3000):
    cases.append(''.join(random.choice(alphabet) for _ in range(random.randint(0, 12))))
out = []
for s in cases:
    try:
        json.loads(s); out.append({"in": s, "err": None})
    except json.JSONDecodeError as e:
        out.append({"in": s, "err": str(e)})
    except RecursionError as e:
        pass
json.dump(out, sys.stdout, ensure_ascii=True)
