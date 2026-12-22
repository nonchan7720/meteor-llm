"""Writes the golden cases of the heuristic scorer (heuristic.go) from LiteLLM's own ComplexityRouter.

Run it in LiteLLM's pinned image (v1.113.0), offline, from the repository root:

    docker run --rm --network none --user "$(id -u):$(id -g)" -e PYTHONDONTWRITEBYTECODE=1 \
        -e LITELLM_LOCAL_MODEL_COST_MAP=True -e LITELLM_LOG=ERROR \
        -v "$PWD/pkg/domain/complexityrouter:/pkg" --entrypoint python \
        ghcr.io/berriai/litellm@sha256:fa0193a7d76e0c23df25d7dc1012724a18e833267242572001a7b470f4e1c982 \
        /pkg/testdata/gen/heuristic.py /pkg

It writes /pkg/testdata/heuristic.json with these sections:

score: every prompt of PROMPTS under every config of CONFIGS (both written once, under prompts and configs,
and referenced by index), classified by a real ComplexityRouter's _classify_locally (the v1 weighted
scorer: classifier_type heuristic, and the default fallback of jev). A config is a complexity_router_config
as JSON; the Go side decodes the same JSON, so Python and Go see the same ints, floats and strings. The
score is recorded as float.hex() (bit-exact, keeps -0.0, nan and inf) and with whether it is a Python int
(sum() of int products stays int).

config: ComplexityRouterConfig.model_validate on each config of CONFIG_CASES: either str() of the
pydantic ValidationError, or the scorer's effective settings (what _score_and_classify reads; keyword
lists equal to the defaults are written as "default"). Dict keys are written sorted, because the Go side
reports a dict's errors in sorted key order (a decoded Go map has no insertion order).

sum: Python's builtin sum() over float/int sequences (CPython 3.12+ uses Neumaier compensation), to pin
the summation the scorer's weighted score goes through.

unicode: the character properties Python 3.13 (Unicode 15.1) uses where Go's own tables (a newer Unicode)
may differ: regex word characters (\\b), \\s, \\d, str.lower() of single characters (only those it
changes, as 'c:l1 l2' hex), the final-sigma context of str.lower() (cased / case-ignorable), and the
characters each IGNORECASE pattern letter matches. heuristic_test.go checks heuristic.go against these
for every code point.
"""

import json
import math
import os
import random
import re
import sys
import unicodedata
from unittest.mock import MagicMock

from pydantic import ValidationError

from litellm.router_strategy.complexity_router.complexity_router import ComplexityRouter
from litellm.router_strategy.complexity_router.config import ComplexityRouterConfig

PKG = sys.argv[1] if len(sys.argv) > 1 else "/pkg"
OUT = os.path.join(PKG, "testdata", "heuristic.json")

LONG_PLAIN = "The quick brown fox jumps over the lazy dog near the river bank. " * 26
LONG_CODE = ("Please refactor this python function and optimize the database query. " * 24) + "def f(): return 1"

PROMPTS = [
    "",
    "hi",
    "Hello!",
    "HELLO there",
    "hey, thanks!",
    "Thank you so much, goodbye",
    "ok",
    "okay bye",
    "What is the capital of France?",
    "capital",
    "terrorism and errors",
    "Who was the first president? When did he die? Where was he born? How many terms?",
    "Why? How? What? When? Where?",
    "????",
    "???",
    "Write a Python function to parse JSON",
    "def foo():\n    return 1",
    "Implement a REST API endpoint with async database queries in TypeScript and React",
    "Fix this error: TypeError in my javascript code",
    "git commit and merge the branch, then open a pull request",
    "PYTHON Function",
    "Api",
    "(python)",
    "python,java;rust.",
    "api-gateway and node.js",
    "snake_case_api api_key",
    "error2 is not an error",
    "éapi vs api\u0301",
    "api\u088f and api\u0c5c",
    "\u0130mport the module",
    "IMPORT the module",
    "Think step by step and explain your reasoning",
    "think step by step",
    "Let's think about this logically. Evaluate the pros and cons of each option.",
    "Compare and contrast REST and gRPC, then weigh the options and deduce which to use.",
    "INFER the result and CONCLUDE",
    "Design a scalable distributed microservice architecture with low latency and high throughput",
    "gpu memory",
    "cpu, gpu, tcp, http",
    "machine learning and deep learning on a neural network",
    "First do X, then do Y",
    "first\nthen",
    "FIRST we wait.\r THEN we act",
    "f\u0131rst, then",
    "fir\u017ft then",
    "Step 1: install",
    "step1",
    "\u017ftep 2",
    "step\u3000 2",
    "step\x1c3",
    "step \u0663",
    "1. apples 2. pears",
    "1.\x0bnext",
    "1.\u00a0next",
    "\u0663.\tfoo",
    "a) foo b) bar",
    "A)\tx",
    "\u0131) x",
    "\u212a) x",
    "1.5 is a number",
    LONG_PLAIN,
    LONG_CODE,
    LONG_PLAIN[:1599] + "?",
    LONG_PLAIN[:1604],
    "什么是机器学习？",
    "请帮我写一个Python函数",
    "我需要开发票",
    "こんにちは、元気ですか？",
    "このコードをリファクタリングしてください。APIのエラーを直して。",
    "안녕하세요",
    "ΛΌΓΟΣ ΚΑΙ ΟΔΟΣ",
    "ΟΔΟΣ'Σ",
    "Σ",
    "λόγος",
    "Is it true or false? yes or no?",
    "brief and quick summary, short and simple",
    "Let's think step by step: first analyze this, then break down the algorithm and show your work. "
    "Implement it in python with async database queries and evaluate performance and latency.",
    "Analyze this distributed system architecture: evaluate concurrency, throughput, latency, memory "
    "and cpu usage. Think carefully and consider all trade-offs. Step 1: profile. Step 2: optimize.",
    "A plain sentence with nothing special in it at all, just words that are long enough to pass.",
    "Explain quantum computing and qubits to a GPU engineer, terraform and c++ too",
    "multi word keyword here, c++ and C++",
    "开发 and 開発",
    "why how come",
]

CONFIGS = [
    {},
    {"classifier_type": "jev", "opensource_classifier_config": {"api_key": "golden-key"}},
    {"dimension_weights": {"codePresence": 0.9, "tokenCount": "0.2"}},
    {
        "code_keywords": ["Kubernetes", "terraform", "c++", "\u039b\u038c\u0393\u039f\u03a3", "開発", "multi word"],
        "simple_keywords": [],
        "reasoning_keywords": ["Why", "how come"],
        "technical_keywords": ["GPU"],
        "custom_technical_keywords": ["Quantum", "quantum", "gpu", "QUBITs", "qubits", "Qubits", "odos"],
    },
    {"custom_technical_keywords": ["ΟΔΟΣ", "λογοσ", "", "Memory"]},
    {
        "tier_boundaries": {"simple_medium": 0.0, "medium_complex": 0.1},
        "token_thresholds": {"simple": 3, "complex": 50},
        "reasoning_override_min_score": -1,
    },
    {"reasoning_override_min_score": 0.9, "tier_boundaries": {"complex_reasoning": 0.3, "extra": 7}},
    {"reasoning_override_min_score": 0},
    {"dimension_weights": {"tokenCount": -0.5, "simpleIndicators": "nan", "questionComplexity": "-inf"}},
    {"dimension_weights": {"tokenCount": "inf", "codePresence": 1}},
    {"dimension_weights": {}},
    {
        "dimension_weights": {
            "tokenCount": 1e16,
            "codePresence": 1.0,
            "reasoningMarkers": -1e16,
            "technicalTerms": 3.3,
            "simpleIndicators": 1e-17,
            "multiStepPatterns": 0.1,
            "questionComplexity": 0.7,
        }
    },
    {"token_thresholds": {"simple": "1_000", "complex": 2000.0}, "code_keywords": None},
]

# (config, note). Valid ones record the effective settings; invalid ones record str(ValidationError).
CONFIG_CASES = [
    {},
    {"token_thresholds": {"simple": True, "complex": " +15.000 "}},
    {"token_thresholds": {"simple": "\u300015\u3000", "complex": "1_000"}},
    {"token_thresholds": {"simple": "99999999999999999999999", "complex": "-99999999999999999999999"}},
    {"token_thresholds": {"simple": 9.2e18, "complex": -9.2e18}},
    {"dimension_weights": {"a": "1_0.5", "b": "+_1", "c": "1e-_5", "d": "in_f", "e": "-nan", "f": "\x0b.5", "g": True}},
    {"dimension_weights": {"a": "1E+5", "b": "5.", "c": "1.5e400", "d": "iNfInItY", "e": 3}},
    {"reasoning_override_min_score": "0.25", "tier_boundaries": {"simple_medium": False}},
    {"reasoning_override_min_score": None, "code_keywords": [], "custom_technical_keywords": ["x", "X", "y"]},
    {"tier_boundaries": None},
    {"tier_boundaries": "x"},
    {"tier_boundaries": [1]},
    {"tier_boundaries": {"simple_medium": "a" * 100}},
    {"tier_boundaries": {"simple_medium": "a" * 48}},
    {"tier_boundaries": {"simple_medium": "a" * 49}},
    {"tier_boundaries": {"simple_medium": "é" * 49}},
    {"tier_boundaries": {"simple_medium": "a" + "日" * 30}},
    {"tier_boundaries": {"simple_medium": "\U0001F600" * 60}},
    {"tier_boundaries": {"simple_medium": "a'b"}},
    {"tier_boundaries": {"simple_medium": "a'b\""}},
    {"tier_boundaries": {"simple_medium": "x\n\té\u00a0\x7f\x1c\u200b\U000e0001\\\u088f"}},
    {"token_thresholds": {"simple": 15.5}},
    {"token_thresholds": {"simple": "15.5"}},
    {"token_thresholds": {"simple": "1e3"}},
    {"token_thresholds": {"simple": "15."}},
    {"token_thresholds": {"simple": "1_.0"}},
    {"token_thresholds": {"simple": "+_1"}},
    {"token_thresholds": {"simple": "１２"}},
    {"token_thresholds": {"simple": 1e30}},
    {"token_thresholds": {"simple": 9.223372036854776e18}},
    {"token_thresholds": {"simple": None}},
    {"token_thresholds": {"simple": [1, 2.5]}},
    {"token_thresholds": {"simple": {"a": 1e16, "b": 1e-5, "c": 1.0}}},
    {"dimension_weights": {"codePresence": "abc"}},
    {"dimension_weights": {"codePresence": "0x10"}},
    {"dimension_weights": {"codePresence": "1__0"}},
    {"dimension_weights": {"codePresence": "nan_"}},
    {"dimension_weights": {"codePresence": "\x1c0.5"}},
    {"dimension_weights": {"codePresence": " "}},
    {"dimension_weights": {"codePresence": None}},
    {"dimension_weights": {"codePresence": [0.5]}},
    {"reasoning_override_min_score": "x"},
    {"reasoning_override_min_score": {"a": 1}},
    {"reasoning_override_min_score": [None, True, False]},
    {"code_keywords": "abc"},
    {"code_keywords": {"a": 1}},
    {"code_keywords": ["a", 1]},
    {"simple_keywords": [1, 2.5, None, True, {"a": [1.0, 1e16, 1e-05]}]},
    {"custom_technical_keywords": 5},
    {
        "simple_keywords": [3],
        "code_keywords": [None],
        "dimension_weights": {"x": "y"},
        "token_thresholds": {"complex": 1.5, "simple": "z"},
        "reasoning_override_min_score": "w",
        "tier_boundaries": {"medium_complex": "v", "simple_medium": "u"},
        "technical_keywords": "t",
        "reasoning_keywords": [[]],
        "custom_technical_keywords": [{}],
    },
]


def fhex(x):
    return float(x).hex()


def run_scores():
    out = []
    for ci, cfg in enumerate(CONFIGS):
        cfg = json.loads(json.dumps(cfg))
        router = ComplexityRouter("heuristic-golden", ctx=MagicMock(), complexity_router_config=cfg)
        for pi, prompt in enumerate(PROMPTS):
            outcome = router._classify_locally(prompt, "You are a helpful python coding assistant. Think step by step.")
            out.append(
                {
                    "config": ci,
                    "prompt": pi,
                    "tier": outcome.tier.value,
                    "score": fhex(outcome.score),
                    "score_is_int": type(outcome.score) is int,
                    "signals": list(outcome.signals),
                    "cause": outcome.cause,
                }
            )
    return out


def effective(config):
    router = ComplexityRouter("heuristic-golden", ctx=MagicMock(), complexity_router_config=config)
    c = router.config
    return {
        "dimension_weights": {k: fhex(v) for k, v in c.dimension_weights.items()},
        "token_thresholds": {k: str(v) for k, v in c.token_thresholds.items()},
        "tier_boundaries": {k: fhex(v) for k, v in router._effective_tier_boundaries().items()},
        "reasoning_override_min_score": fhex(router._effective_reasoning_override_min_score()),
        "code_keywords": router.code_keywords,
        "reasoning_keywords": router.reasoning_keywords,
        "technical_keywords": router.technical_keywords,
        "simple_keywords": router.simple_keywords,
    }


def run_configs():
    out = []
    defaults = effective({})
    for cfg in CONFIG_CASES:
        raw = json.dumps(cfg, ensure_ascii=False)
        cfg = json.loads(raw)
        try:
            ComplexityRouterConfig.model_validate(cfg)
        except ValidationError as e:
            out.append({"config": raw, "error": str(e)})
            continue
        settings = effective(cfg)
        if cfg:
            # Keyword lists equal to the defaults (which the {} case records in full) are written as "default".
            for name in ("code_keywords", "reasoning_keywords", "technical_keywords", "simple_keywords"):
                if settings[name] == defaults[name]:
                    settings[name] = "default"
        out.append({"config": raw, "effective": settings})
    return out


def run_sums():
    rnd = random.Random(1113)
    pool = [0.1, 0.2, 0.3, 0.7, -0.15, 1e16, -1e16, 1e-17, 0.25, -0.0, 3.3, 0.05, 0.03, 0.02, 1.0, -1.0]
    out = []
    for n in range(300):
        items = []
        for _ in range(rnd.randint(0, 9)):
            r = rnd.random()
            if r < 0.15:
                items.append(0)
            elif r < 0.6:
                items.append(rnd.choice(pool))
            else:
                items.append(rnd.uniform(-2, 2) * 10 ** rnd.randint(-20, 20))
        if n % 50 == 0:
            items.append(math.inf)
        if n % 75 == 1:
            items.append(math.nan)
        result = sum(items)
        out.append(
            {
                "items": ["int:0" if type(x) is int else fhex(x) for x in items],
                "sum": fhex(result),
                "is_int": type(result) is int,
            }
        )
    return out


def ranges(codes):
    """Code point ranges as 'lo-hi' hex pairs, comma separated."""
    parts = []
    start = prev = None
    for c in codes:
        if start is None:
            start = prev = c
        elif c == prev + 1:
            prev = c
        else:
            parts.append(f"{start:x}-{prev:x}")
            start = prev = c
    if start is not None:
        parts.append(f"{start:x}-{prev:x}")
    return ",".join(parts)


def run_unicode():
    every = [c for c in range(0x110000) if not 0xD800 <= c < 0xE000]
    word = [c for c in every if chr(c).isalnum() or c == 0x5F]
    space = [c for c in every if re.match(r"\s", chr(c))]
    digit = [c for c in every if re.match(r"\d", chr(c))]
    lower = ",".join(
        f"{c:x}:" + " ".join(f"{ord(x):x}" for x in chr(c).lower()) for c in every if chr(c).lower() != chr(c)
    )
    # _PyUnicode_IsCased / _PyUnicode_IsCaseIgnorable as str.lower()'s final-sigma rule sees them:
    # "<c>Σ" ends in ς iff c is cased and not case-ignorable; "A<c>Σ" ends in ς iff c is either;
    # "AΣ<c>" keeps ς iff c is case-ignorable or not cased.
    cased = [c for c in every if (chr(c) + "Σ").lower()[-1] == "ς"]
    ignorable = [
        c for c in every if ("A" + chr(c) + "Σ").lower()[-1] == "ς" and ("AΣ" + chr(c)).lower()[1] == "ς"
    ]
    ignorecase = {
        pattern: ranges([c for c in every if re.fullmatch(pattern, chr(c), re.IGNORECASE)])
        for pattern in ["f", "i", "r", "s", "t", "h", "e", "n", "p", "[a-z]"]
    }
    return {
        "unidata_version": unicodedata.unidata_version,
        "word": ranges(word),
        "space": ranges(space),
        "digit": ranges(digit),
        "lower": lower,
        "cased_not_ignorable": ranges(cased),
        "case_ignorable": ranges(ignorable),
        "ignorecase": ignorecase,
    }


def main():
    result = {
        "prompts": PROMPTS,
        "score": run_scores(),
        "configs": [json.dumps(c, ensure_ascii=False) for c in CONFIGS],
        "config": run_configs(),
        "sum": run_sums(),
        "unicode": run_unicode(),
    }
    with open(OUT, "w") as f:
        json.dump(result, f, ensure_ascii=False, indent=1)
        f.write("\n")


if __name__ == "__main__":
    main()
