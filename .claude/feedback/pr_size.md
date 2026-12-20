---
name: pr_size
description: 1 つの PR で変えるファイルは 25 個までにする。超えるなら PR を分ける。
type: feedback
count: 3
enforce:
  - event: pre_bash
    when: '(^|[;&|]\s*)git\s+push\b'
    check: 'n=$(git diff --name-only origin/main...HEAD 2>/dev/null | wc -l); [ "$n" -le 25 ] || { echo "$n files"; exit 1; }'
    message: 'main との差分が 25 ファイルを超えている。PR を分け、1 つの PR を 25 ファイル以内にしてから push する。'
---

1 つの PR で変えるファイル（main との差分）は 25 個以内に収める。超えそうなら、レビューできる単位（ドメインのパッケージ、組み込み、compat、ドキュメントなど）で PR を分け、順に積む。

**言い訳:** 1 つの機能は 1 つの PR にまとめたほうが、途中の状態が main に入らず安全だと考えた。
**Pointer:** 分けても、使われていないパッケージや、設定に出ていない機能なら main を壊さない。下の層から順に出せば、それぞれの PR は単独でビルドとテストが通る。

**Why:** ユーザーが「1PR辺り25ファイル以内に収めるようにルール化して」と指示した（System One の作業が 53 ファイルになったとき）。

**How to apply:** push の前に `git diff --name-only origin/main...HEAD | wc -l` で数える。生成ファイル（THIRD_PARTY_NOTICES.md、テストの golden など）も 1 ファイルと数える。25 を超えるなら、ブランチを分けて PR を積む（2 つ目以降は前の PR のブランチを base にする）。
