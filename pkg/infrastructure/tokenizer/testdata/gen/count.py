r"""Counts each case's messages as LiteLLM's router does (embedding_aware_token_count with no text:
litellm.token_counter(messages=...), 0 when it raises), and writes the golden file.

Run inside the official LiteLLM image (the one test/compat runs), with no network:

    python3 -I testdata/gen/cases.py /tmp/cases.json
    docker run --rm --network none -v /tmp:/in:ro -v $PWD/testdata/gen:/gen:ro --entrypoint python \
        ghcr.io/berriai/litellm@sha256:fa0193a7d76e0c23df25d7dc1012724a18e833267242572001a7b470f4e1c982 \
        -I /gen/count.py /in/cases.json > testdata/litellm_messages.json
"""

import json
import sys

import litellm

cases = json.load(open(sys.argv[1]))
golden = []
for name, messages in cases.items():
    try:
        tokens = litellm.token_counter(messages=messages, text=None)
    except Exception:  # the router estimates 0 for what it cannot count
        tokens = 0
    golden.append({"name": name, "messages": messages, "tokens": tokens})
json.dump(golden, sys.stdout, ensure_ascii=False, indent=1)
print()
