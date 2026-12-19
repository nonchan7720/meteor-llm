# 開発環境

ツールは [mise](https://mise.jdx.dev/) で固定しています（Go 1.27.5、golangci-lint、depgraph、feedback-gate）。

```bash
mise install          # ツールチェーン
mise run ci           # tidy / vet / lint / test / test:bedrock / test:scripts / build / licenses:check / release:check（GitHub Actions でも同じものを実行）
mise run test:bedrock # MiniStack（AWS エミュレータ）上の Bedrock への実通信テスト（Docker が必要）
mise run test:db      # 仮想キーとコストの DB のテストを PostgreSQL と MySQL でも実行（Docker が必要）
mise run test:queue   # 集計のキューのテストを Redis・Kafka・MiniStack（SQS / SNS）でも実行（Docker が必要）
mise run test:compat  # LiteLLM との差分テストと公式 SDK のテスト（Docker が必要）
mise run test:live    # 無料のモデル（API キー不要）での実通信テストと Codex CLI・Claude Code のテスト、Bedrock のテスト（インターネットと Docker が必要）
mise run gen:cost        # LiteLLM からコストマップ（model_prices_gen.json）とゴールデン（golden.json）を作り直す（uv とインターネットが必要）
mise run gen:cost:check  # その 2 つが LiteLLM から作ったものと同じか確かめる（CI でも、関係するファイルを変えた PR で実行）
mise run gen:cost:update # LiteLLM の main のコストマップが変わっていれば、それに固定し直して作り直す
```

## CI

CI は draft の PR でも、push のたびに全部のジョブを実行します（PR タイトルの検査と `cost-map` の確認も含みます）。

Go のビルドとテストのキャッシュ、モジュール、golangci-lint のキャッシュは、main で実行した `ci` ジョブ（push か、Actions の画面からの手動実行）が保存し、PR の各ジョブはそれを読みます。変わっていないパッケージは、コンパイルも lint もし直しません。テストの結果も再利用します（`go test` の `(cached)`）。

GitHub Actions では `ci` ジョブのほかに、重いテストのジョブ（`databases`・`compat` など）も実行します。main に向けた PR の変更がドキュメントだけ（`*.md` と `LICENSE`）のときは、重いテストのジョブを skip します。判定は `scripts/ci-needs-tests.sh` で行い、名前を変えたファイルは変更前と変更後の両方の名前で判定します。skip したジョブは必須チェックでは成功として扱われます。次の場合は skip しません。

- main 以外に向けた PR（スタックした PR）。あとで向き先が main に変わっても、新しく CI が走らないためです。
- 判定のスクリプト自体を変える PR。
- 変更の一覧が読めなかったときと、判定のジョブが失敗したとき。

`ci` ジョブはどの変更でも実行します。

## コストマップの更新

`pkg/domain/cost/model_prices_gen.json`（同梱のコストマップ）と `pkg/domain/cost/testdata/golden.json`（ゴールデン）は、`scripts/cost-map.sh` が LiteLLM から作ります。手で編集しないでください。何を元にするかは `pkg/domain/cost/testdata/gen/litellm.env` で固定しています。

- `LITELLM_VERSION`: 価格の計算を移植した LiteLLM の版。ゴールデンはこの版のコード（PyPI の wheel を、`LITELLM_RESOLVED_AT` 時点の依存で入れたもの）で計算します。`test/compat` の LiteLLM のイメージも同じ版です。
- `LITELLM_COST_MAP_REF` / `LITELLM_COST_MAP_SHA256`: コストマップ（`model_prices_and_context_window.json`）を取る LiteLLM のコミットと、そのファイルの SHA-256。ゴールデンの計算と `test/compat` の LiteLLM（同梱のコストマップの代わりにマウントする）も、このコストマップを使います。

毎週（月曜）の `cost-map` workflow が `mise run gen:cost:update` を実行し、LiteLLM の main のコストマップから作り直します。同梱の `model_prices_gen.json` かゴールデンと違えば（同梱していないモデルの行だけが変わったときは、ピンも動かしません）、作り直したものを `chore/litellm-cost-map` ブランチに push して PR を作ります（開いた PR があれば更新します）。PR を作るには、リポジトリの設定で GitHub Actions による PR の作成を許可するか、PR を作れるトークンを secret `COST_MAP_TOKEN` に入れてください。既定の `GITHUB_TOKEN` で作った PR では、GitHub は CI を起動しません。そのため workflow の中で `go test ./pkg/domain/cost/...` を実行し、その結果を PR の本文に書きます。`COST_MAP_TOKEN` があれば、通常の PR と同じく CI が走ります。`litellm.env` やゴールデンのケースを変えた PR では、`mise run gen:cost:check` で、ファイルが LiteLLM から作ったものと同じかを確かめます。LiteLLM の版を上げるときは、`LITELLM_VERSION` と `test/compat/harness_test.go` のイメージの digest を一緒に変えます。

## Coding agent 向けツール

- [claude-hook-gate](https://github.com/nonchan7720/claude-hook-gate) (`feedback-gate`):
  `.claude/gate.yaml` のチェック（gofmt / vet / テスト、停止時に `mise run ci`）を Claude Code の編集ごと・停止時に実行します。
- [depgraph](https://github.com/nonchan7720/depgraph): 依存グラフを Neo4j に載せ、未使用コード・重複・循環・レイヤ違反などの負債を検出します。

`.claude/settings.json` で両方のプラグインを有効にしています。depgraph は Neo4j を使います。

```bash
mise run neo4j            # Neo4j を起動（docker compose、bolt://localhost:7687）
mise run depgraph:watch   # リポジトリをスキャンし、変更を監視（UI: http://127.0.0.1:7777）
```
