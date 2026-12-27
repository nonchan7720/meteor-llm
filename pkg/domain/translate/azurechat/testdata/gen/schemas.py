"""The tool schemas LiteLLM sanitizes before it sends them to Azure (gen.py writes schemas.json).

REGEX_CORPUS are regexes whose fate is whether Python's re compiles them: LiteLLM drops a
"pattern" it cannot compile (drop_non_python_regex_patterns), and meteor-llm's own check of the
same is held to Python's answers here. SCHEMA_CASES run whole schemas through
flatten_combinators_and_drop_non_python_regex_patterns.
"""

import re

from litellm.litellm_core_utils.prompt_templates.json_schema_utils import (
    flatten_combinators_and_drop_non_python_regex_patterns,
)

REGEX_CORPUS = [
    # compiled by both engines
    "^[0-9]{5}$", "^[a-z]+$", "a|b", "(a)(b)", "(?:a)", "a*?", "a+?", "a??", "a{2,3}", "a{2,}", "a{,3}",
    "\\d\\w\\s\\D\\W\\S", "\\bword\\b", "\\Bx", "^\\A", "x\\Z", "[\\d]", "[^\\]]", "[]a]", "[a-]", "[-a]",
    "\\.", "\\$", "\\\\", "\\x41", "\\u0041", "\\U00000041", "\\U0010FFFF", "\\n\\t\\r\\f\\v\\a", "\\0", "\\07", "\\101",
    "(?P<year>[0-9]{4})", "(?P<a>x)(?P=a)", "(a)\\1", "(?i)abc", "(?i:abc)", "(?ims)a", "(?-i:a)",
    "(?=a)", "(?!a)", "(?<=a)b", "(?<!a)b", "(?#comment)a", "(a)?(?(1)b|c)", "(?>a+)", "a*+", "a++", "a?+",
    "a{2}+", "[\\w.-]+@[\\w-]+\\.[a-z]{2,}", "^\\+?[1-9]\\d{1,14}$", "^#[0-9a-fA-F]{6}$", "", "a{", "a{x}",
    "{", "}", "]", "x{2,1", "[\\b]", "\\N{LATIN SMALL LETTER A}", "[\\N{LATIN SMALL LETTER A}]", "a{1,2}?",
    "(?a)\\w", "(?u)\\w", "(?x) a b # c", "[[:alpha:]]", "\\-", "\\/", "\\#", "\\ ", "\\:", "\\_",
    "^(?!\\s*$).+", "^\\S+$", "[\\u4e00-\\u9fa5]", "\\$\\{[^}]+\\}",
    # refused by Python's re
    "^(?<year>[0-9]{4})$", "\\p{L}", "\\P{L}", "[\\p{Cc}]", "^[^\\p{Cc}\\p{Cf}]*$", "\\k<a>", "(?<a>x)\\k<a>",
    "\\e", "\\i", "\\c", "\\y", "\\o", "\\q", "\\z", "\\R", "\\h", "\\H", "\\X", "\\K", "\\G", "\\Q.\\E", "\\x4",
    "\\xZZ", "\\u004", "\\U0041", "\\U00110000", "\\UFFFFFFFF", "(", ")", "a)", "(a", "[a", "[", "*a", "+a", "?a", "a**", "a|*", "(*a)",
    "(?Q)", "(?<x)", "(?P<1>a)", "(?P<a>x)(?P<a>y)", "(?P=b)", "\\2", "(a)\\2", "a{3,2}", "[z-a]", "(?i", "a(?i)",
    "(?<=a+)b", "\\N", "\\N{NO SUCH NAME}", "[\\B]", "[\\Z]", "[\\A]", "\\8", "(?P<a", "(?P>a)", "(?&a)", "(?R)",
    "(?(a)b)", "(?(1)a|b|c)", "x{2}{3}", "\\u{41}", "[[:alpha:]", "a{1,2}{3}",
    # names of characters, and the characters of a set's ranges
    "\\N{latin small letter a}", "\\N{LINE FEED}", "\\N{NBSP}", "\\N{HANGUL SYLLABLE GAGG}",
    "\\N{CJK UNIFIED IDEOGRAPH-4E00}", "[\\N{CJK UNIFIED IDEOGRAPH-4E00}-\\N{CJK UNIFIED IDEOGRAPH-9FFF}]", "[\\N{DIGIT ZERO}-\\N{DIGIT NINE}]", "\\N{KHITAN SMALL SCRIPT CHARACTER-18CD5}",
    "\\N{EGYPTIAN HIEROGLYPH A001}", "[\\t-\\r]", "[\\a-\\f]", "[\\b-\\v]",
    "[\\n-Z]", "\\N{KEYCAP NUMBER SIGN}", "\\N{CJK UNIFIED IDEOGRAPH-04E00}", "\\N{CJK UNIFIED IDEOGRAPH-FA0E}",
    "\\N{HANGUL SYLLABLE GAX}", "\\N{HANGUL SYLLABLE }", "\\N{}", "\\N{ SPACE}",
    "\\N{SPACE;20}", "\\N{\\u00e9}", "[\\N{LATIN SMALL LETTER Z}-\\N{LATIN SMALL LETTER A}]", "[\\\\-\\n]",
    "[\\r-\\t]", "\\N{LATIN CAPITAL LETTER S WITH DIAGONAL STROKE}", "\\N{GARAY DIGIT ZERO}",
]

_BASE = {"type": "object", "properties": {"q": {"type": "string"}}, "required": ["q"]}

SCHEMA_CASES = [
    ("plain", _BASE),
    ("nested_patterns", {"type": "object", "properties": {
        "a": {"type": "string", "pattern": "\\p{L}+"},
        "b": {"type": "array", "items": {"type": "string", "pattern": "(?<n>x)"}},
        "c": {"type": "array", "prefixItems": [{"type": "string", "pattern": "\\p{N}"}, {"type": "string", "pattern": "^ok$"}]},
        "d": {"anyOf": [{"type": "string", "pattern": "\\k<x>"}, {"type": "null"}]},
        "e": {"type": "object", "additionalProperties": {"type": "string", "pattern": "\\e"}},
        "f": {"type": "string", "pattern": "^ok$", "default": "x", "examples": [{"pattern": "\\p{L}"}]},
        "g": {"type": "object", "properties": {"pattern": {"type": "string", "pattern": "\\p{L}"}}},
        "h": {"not": {"type": "string", "pattern": "\\p{L}"}},
        "i": {"if": {"pattern": "\\p{L}"}, "then": {"pattern": "\\p{L}"}, "else": {"pattern": "a"}},
        "j": {"type": "array", "contains": {"pattern": "\\p{L}"}},
        "k": {"type": "object", "propertyNames": {"pattern": "\\p{L}"}},
        "l": {"type": "object", "dependentSchemas": {"x": {"properties": {"y": {"pattern": "\\p{L}"}}}}},
        "m": {"type": "string", "pattern": 5},
    }, "$defs": {"D": {"type": "string", "pattern": "\\p{L}"}}, "definitions": {"E": {"pattern": "\\p{L}"}}}),
    ("pattern_properties_open", {"type": "object", "patternProperties": {
        "^\\p{L}+$": {"type": "string"}, "^[a-z]+$": {"type": "integer"}}}),
    ("pattern_properties_closed", {"type": "object", "additionalProperties": False, "patternProperties": {
        "^\\p{L}+$": {"type": "string"}, "^[a-z]+$": {"type": "integer"}}}),
    ("pattern_properties_closed_two", {"type": "object", "additionalProperties": False, "patternProperties": {
        "^\\p{L}+$": {"type": "string"}, "^\\p{N}+$": {"type": "integer", "pattern": "\\p{N}"}}}),
    ("top_any_of", {"type": "object", "properties": {"q": {"type": "string"}}, "required": ["q"], "anyOf": [
        {"properties": {"a": {"type": "string"}}, "required": ["a", "b"]},
        {"properties": {"b": {"type": "integer"}}, "required": ["a"]}]}),
    ("top_one_of_untyped", {"oneOf": [
        {"type": "object", "properties": {"a": {"type": "string"}}, "required": ["a"]},
        {"type": "object", "properties": {"b": {"type": "string"}, "a": {"type": "integer"}}, "required": ["b", "a"]}]}),
    ("top_all_of", {"type": "object", "allOf": [
        {"properties": {"a": {"type": "string"}}, "required": ["a"]},
        {"properties": {"b": {"type": "string"}}, "required": ["b"]}], "description": "d"}),
    ("top_all_of_ref", {"type": "object", "allOf": [{"$ref": "#/$defs/A"}, {"$ref": "#/definitions/B"}],
        "$defs": {"A": {"properties": {"a": {"type": "string"}}, "required": ["a"]}},
        "definitions": {"B": {"type": "object", "properties": {"b": {"type": "string"}}}}}),
    ("top_ref_missing", {"type": "object", "allOf": [{"$ref": "#/$defs/Nope"}]}),
    ("top_ref_external", {"type": "object", "allOf": [{"$ref": "https://example.com/s.json"}]}),
    ("top_ref_cycle", {"type": "object", "anyOf": [{"$ref": "#/$defs/A"}],
        "$defs": {"A": {"anyOf": [{"$ref": "#/$defs/A"}]}}}),
    ("top_ref_nested_combinator", {"type": "object", "anyOf": [{"$ref": "#/$defs/A"}],
        "$defs": {"A": {"type": "object", "allOf": [{"properties": {"x": {"type": "string"}}, "required": ["x"]}]}}}),
    ("top_branch_bool", {"type": "object", "anyOf": [True, {"properties": {"a": {}}}]}),
    ("top_branch_non_object", {"anyOf": [{"type": "string"}, {"type": "object"}]}),
    ("top_non_object", {"type": "string", "anyOf": [{"minLength": 1}]}),
    ("top_enum", {"type": "object", "properties": {"a": {}}, "enum": [{"a": 1}]}),
    ("top_const_not", {"type": "object", "const": {}, "not": {"required": ["x"]}}),
    ("top_enum_non_object", {"type": "string", "enum": ["a"]}),
    ("top_empty_any_of", {"type": "object", "anyOf": []}),
    ("top_no_type_empty_any_of", {"anyOf": []}),
    ("top_mixed", {"type": "object", "properties": {"z": {"type": "string"}}, "anyOf": [
        {"properties": {"a": {"type": "string"}, "z": {"type": "integer"}}, "required": ["a"]}], "oneOf": [
        {"properties": {"b": {"type": "string"}, "a": {"type": "integer"}}, "required": ["b", "a"]}]}),
    ("top_any_of_not_list", {"type": "object", "anyOf": {"properties": {}}}),
    ("top_and_pattern", {"type": "object", "anyOf": [{"properties": {"a": {"type": "string", "pattern": "\\p{L}"}}}]}),
    ("top_branch_nested_any_of", {"type": "object", "anyOf": [
        {"anyOf": [{"properties": {"a": {"type": "string"}}, "required": ["a"]}, {"properties": {"b": {}}, "required": ["a"]}]}]}),
    ("top_required_not_list", {"type": "object", "required": "q", "anyOf": [{"properties": {}, "required": [1, "a"]}]}),
]


def _compiles(pattern):
    try:
        re.compile(pattern)
    except (re.error, RecursionError):
        return False
    return True


def cases():
    return {
        "regex": [{"pattern": p, "python": _compiles(p)} for p in REGEX_CORPUS],
        "schemas": [
            {"name": name, "schema": schema, "want": flatten_combinators_and_drop_non_python_regex_patterns(schema)}
            for name, schema in SCHEMA_CASES
        ],
    }
