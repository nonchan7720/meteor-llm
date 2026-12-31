#!/usr/bin/env bash
# Generates package cost's model cost map (pkg/domain/cost/model_prices_gen.json), what its model
# listing reads of it (pkg/domain/cost/model_info_gen.json) and golden cases
# (golden.json, responses_params.json and modelinfo_golden.json in pkg/domain/cost/testdata) from
# LiteLLM, as pkg/domain/cost/testdata/gen/litellm.env pins it: the LiteLLM release's code (its wheel from PyPI, installed with uv), pricing with the cost
# map of the pinned commit (downloaded, checked against its SHA-256).
#
#   scripts/cost-map.sh            write them
#   scripts/cost-map.sh --check    fail if the files written differ from those generated
#   scripts/cost-map.sh --update   pin the cost map of LiteLLM's main and write them, when what they
#                                  generate changes (a change to fields of the map they do not read
#                                  alone moves no pin)
#
# LiteLLM's virtualenv and the cost maps are kept in $METEOR_LITELLM_CACHE
# (default ~/.cache/meteor-llm/litellm). Run from anywhere.
set -euo pipefail

root=$(cd "$(dirname "$0")/.." && pwd)
cd "$root"
pin=pkg/domain/cost/testdata/gen/litellm.env
gen=pkg/domain/cost/testdata/gen
targets=(pkg/domain/cost/model_prices_gen.json pkg/domain/cost/testdata/golden.json
  pkg/domain/cost/testdata/responses_params.json
  pkg/domain/cost/model_info_gen.json pkg/domain/cost/testdata/modelinfo_golden.json)
repo=https://github.com/BerriAI/litellm
cache=${METEOR_LITELLM_CACHE:-${XDG_CACHE_HOME:-$HOME/.cache}/meteor-llm/litellm}
mode=${1:-write}
case "$mode" in
  write | --check | --update) ;;
  *)
    echo "usage: $0 [--check | --update]" >&2
    exit 2
    ;;
esac

# shellcheck source=/dev/null
. "$pin"
: "${LITELLM_VERSION:?} ${LITELLM_RESOLVED_AT:?} ${LITELLM_COST_MAP_REF:?} ${LITELLM_COST_MAP_SHA256:?}"

sha256() { sha256sum "$1" | cut -d' ' -f1; }

# fetch_map REF OUT downloads the cost map of the commit REF to OUT.
fetch_map() {
  curl -fsSL --retry 3 --retry-all-errors -o "$2" \
    "https://raw.githubusercontent.com/BerriAI/litellm/$1/model_prices_and_context_window.json"
}

mkdir -p "$cache/maps"
if [ "$mode" = --update ]; then
  head=$(git ls-remote "$repo.git" refs/heads/main | cut -f1)
  [ -n "$head" ] || {
    echo "cost-map: could not read LiteLLM's main" >&2
    exit 1
  }
  tmp=$(mktemp "$cache/maps/main.XXXXXX")
  fetch_map "$head" "$tmp"
  sum=$(sha256 "$tmp")
  if [ "$sum" = "$LITELLM_COST_MAP_SHA256" ]; then
    rm -f "$tmp"
    echo "cost-map: LiteLLM's main ($head) has the cost map pinned already"
    exit 0
  fi
  mv "$tmp" "$cache/maps/$sum.json"
  LITELLM_COST_MAP_REF=$head LITELLM_COST_MAP_SHA256=$sum
fi

# the cost map, checked
map=$cache/maps/$LITELLM_COST_MAP_SHA256.json
if [ ! -f "$map" ] || [ "$(sha256 "$map")" != "$LITELLM_COST_MAP_SHA256" ]; then
  fetch_map "$LITELLM_COST_MAP_REF" "$map.part"
  if [ "$(sha256 "$map.part")" != "$LITELLM_COST_MAP_SHA256" ]; then
    echo "cost-map: the cost map of $LITELLM_COST_MAP_REF is not the one pinned ($LITELLM_COST_MAP_SHA256)" >&2
    rm -f "$map.part"
    exit 1
  fi
  mv "$map.part" "$map"
fi

# LiteLLM's code, installed once a version (golden.py needs its proxy extra)
dir=$cache/$LITELLM_VERSION-$LITELLM_RESOLVED_AT
py=$dir/venv/bin/python
if [ ! -x "$py" ] || [ ! -f "$dir/installed" ]; then
  rm -rf "$dir"
  uv venv -q --python 3.13 "$dir/venv"
  VIRTUAL_ENV=$dir/venv uv pip install -q --exclude-newer "$LITELLM_RESOLVED_AT" \
    "litellm[proxy]==${LITELLM_VERSION#v}"
  touch "$dir/installed"
fi
# LiteLLM prices with the map bundled in its package (LITELLM_LOCAL_MODEL_COST_MAP): the one pinned
site=$("$py" -I -c 'import importlib.util, os; print(os.path.dirname(importlib.util.find_spec("litellm").origin))')
cp "$map" "$site/model_prices_and_context_window_backup.json"

out=$(mktemp -d)
trap 'rm -rf "$out"' EXIT
LITELLM_LOCAL_MODEL_COST_MAP=True "$py" -I "$gen/costmap.py" >"$out/model_prices_gen.json"
LITELLM_LOCAL_MODEL_COST_MAP=True "$py" -I "$gen/golden.py" >"$out/golden.json"
LITELLM_LOCAL_MODEL_COST_MAP=True "$py" -I "$gen/responses.py" >"$out/responses_params.json"
LITELLM_LOCAL_MODEL_COST_MAP=True "$py" -I "$gen/modelinfo.py" >"$out/model_info_gen.json"
LITELLM_LOCAL_MODEL_COST_MAP=True "$py" -I "$gen/modelinfo_golden.py" >"$out/modelinfo_golden.json"

if [ "$mode" = --check ]; then
  stale=0
  for f in "${targets[@]}"; do
    if ! cmp -s "$out/$(basename "$f")" "$f"; then
      echo "cost-map: $f is not what LiteLLM generates (run mise run gen:cost):" >&2
      diff -u "$f" "$out/$(basename "$f")" | head -40 >&2 || true
      stale=1
    fi
  done
  exit "$stale"
fi
if [ "$mode" = --update ]; then
  same=1
  for f in "${targets[@]}"; do
    cmp -s "$out/$(basename "$f")" "$f" || same=0
  done
  if [ "$same" = 1 ]; then
    echo "cost-map: the cost map of LiteLLM's main ($LITELLM_COST_MAP_REF) changes none of ${targets[*]}"
    exit 0
  fi
  sed -i.bak -e "s/^LITELLM_COST_MAP_REF=.*/LITELLM_COST_MAP_REF=$LITELLM_COST_MAP_REF/" \
    -e "s/^LITELLM_COST_MAP_SHA256=.*/LITELLM_COST_MAP_SHA256=$LITELLM_COST_MAP_SHA256/" "$pin"
  rm -f "$pin.bak"
  echo "cost-map: pinned the cost map of LiteLLM's main ($LITELLM_COST_MAP_REF)"
fi
for f in "${targets[@]}"; do
  cp "$out/$(basename "$f")" "$f"
done
echo "cost-map: wrote ${targets[*]}"
