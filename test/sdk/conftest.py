"""Fixtures for the SDK tests. test/compat (go test -tags compat) starts LiteLLM and meteor-llm,
each in front of its own scripted upstream, and passes them in COMPAT_TARGETS."""

import json
import os
import urllib.request
from dataclasses import dataclass

import anthropic
import openai
import pytest

# Known failures, by (target, test name): each is a strict xfail, so the run fails once it passes
# and the entry has to go.
MODEL_NAME = "returns the upstream model name instead of the one the client asked for"
KNOWN: dict[tuple[str, str], str] = {
    ("meteor-llm", "test_responses_text"): MODEL_NAME,
    ("meteor-llm", "test_responses_stream"): MODEL_NAME,
    ("meteor-llm", "test_messages_text"): MODEL_NAME,
    ("meteor-llm", "test_messages_stream"): MODEL_NAME,
}


@dataclass(frozen=True)
class Target:
    name: str
    url: str
    upstream: str


def _load(var: str):
    path = os.environ.get(var)
    if not path:
        pytest.skip(f"{var} is not set: run these through `mise run test:compat`")
    with open(path, encoding="utf-8") as f:
        return json.load(f)


def pytest_generate_tests(metafunc):
    if "target" in metafunc.fixturenames:
        path = os.environ.get("COMPAT_TARGETS")
        targets = [Target(**t) for t in json.load(open(path, encoding="utf-8"))] if path else []
        metafunc.parametrize("target", targets, ids=[t.name for t in targets])


def pytest_collection_modifyitems(items):
    for item in items:
        target = getattr(item, "callspec", None) and item.callspec.params.get("target")
        if target is None:
            continue
        reason = KNOWN.get((target.name, item.originalname))
        if reason:
            item.add_marker(pytest.mark.xfail(reason=reason, strict=True))


@pytest.fixture(scope="session")
def fixtures() -> dict:
    return _load("COMPAT_FIXTURES")


@pytest.fixture
def script(target, fixtures):
    """script("openai_text", ...) makes the target's upstream answer with those replies, in order."""

    def set_replies(*names: str) -> None:
        body = json.dumps([fixtures[n] for n in names]).encode()
        req = urllib.request.Request(
            target.upstream + os.environ["COMPAT_CONTROL_PATH"], data=body, method="POST"
        )
        with urllib.request.urlopen(req) as resp:
            assert resp.status == 204

    return set_replies


@pytest.fixture
def oai(target) -> openai.OpenAI:
    return openai.OpenAI(base_url=target.url + "/v1", api_key=os.environ["COMPAT_MASTER_KEY"], max_retries=0)


@pytest.fixture
def ant(target) -> anthropic.Anthropic:
    return anthropic.Anthropic(base_url=target.url, api_key=os.environ["COMPAT_MASTER_KEY"], max_retries=0)
