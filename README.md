# meteor-llm
軽量LLM proxy

## 開発環境

ツールは [mise](https://mise.jdx.dev/) で固定しています（Go 1.27.5、golangci-lint、depgraph、feedback-gate）。

```bash
mise install          # ツールチェーン
mise run ci           # tidy / vet / lint / test / build
```

### Coding agent 向けツール

- [claude-hook-gate](https://github.com/nonchan7720/claude-hook-gate) (`feedback-gate`):
  `.claude/gate.yaml` のチェック（gofmt / vet / テスト、停止時に `mise run ci`）を Claude Code の編集ごと・停止時に実行します。
- [depgraph](https://github.com/nonchan7720/depgraph): 依存グラフを Neo4j に載せ、未使用コード・重複・循環などの負債を検出します。

`.claude/settings.json` で両方のプラグインを有効にしています。depgraph は Neo4j を使います。

```bash
mise run neo4j            # Neo4j を起動（docker compose、bolt://localhost:7687）
mise run depgraph:watch   # リポジトリをスキャンし、変更を監視（UI: http://127.0.0.1:7777）
```
