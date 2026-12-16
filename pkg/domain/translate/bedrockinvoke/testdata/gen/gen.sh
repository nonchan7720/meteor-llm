#!/usr/bin/env bash
# Regenerates testdata/golden.json and capabilities_gen.go by running LiteLLM's own transformation
# inside its official image, offline, at the digest below.
set -euo pipefail
cd "$(dirname "$0")"
image=ghcr.io/berriai/litellm@sha256:fa0193a7d76e0c23df25d7dc1012724a18e833267242572001a7b470f4e1c982
run() {
	docker run --rm --network none -e LITELLM_LOCAL_MODEL_COST_MAP=True -v "$PWD:/gen:ro" \
		--entrypoint python "$image" /gen/gen.py "$1"
}
run goldens >../golden.json
run capabilities | gofmt >../../capabilities_gen.go
