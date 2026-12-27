# meteor-llm

軽量な LLM proxy です。[LiteLLM Proxy](https://github.com/BerriAI/litellm) の **LLM proxy・ガードレール・コールバック** を Go に移植したもので、LiteLLM の `config.yaml` をそのまま（対応範囲内で）読めます。

## 特徴

- **LLM proxy**: OpenAI Responses API と Anthropic Messages API を、OpenAI・Anthropic・AWS Bedrock・Azure OpenAI へ転送します。どちらの API からもすべてのモデルを呼べます（形式は自動で相互変換）。OpenAI Chat Completions API も OpenAI・Azure OpenAI・Bedrock（Converse）のモデルへ送れます。
- **ルーター**: LiteLLM の Router と同じ規則での振り分け・リトライ・フォールバック・クールダウン。Redis で LiteLLM のプロセスと状態を共有できます。
- **自動ルーター**: LiteLLM の complexity router。リクエストの難しさを TypeSafe の Jev（またはヒューリスティック）で判定し、段階ごとのモデルへ振り分けます。
- **ガードレール**: LiteLLM のガードレール I/F（`pre_call` / `during_call` / `post_call` / `logging_only`、`default_on`、リクエストごとの `guardrails`）と AWS Bedrock Guardrails。
- **コールバック**: LiteLLM の CustomLogger と StandardLoggingPayload、`generic_api` / `datadog` / `s3`（`s3_v2`）/ `otel`。
- **仮想キー**: LiteLLM 互換の `/key/*` API。SQLite / MySQL / PostgreSQL に保存します。
- **コスト集計と上限**: LiteLLM と同じ計算でコストを求め、ヘッダで指定した単位（プロジェクト・セッションなど）ごとに集計して上限をかけます。

LiteLLM との互換性は、LiteLLM の公式コンテナイメージとの差分テストで確かめています（[テスト](docs/testing.md)）。

## インストール

[GitHub Releases](https://github.com/nonchan7720/meteor-llm/releases) に Linux / macOS / Windows（amd64・arm64）のバイナリがあります。コンテナイメージは `ghcr.io/nonchan7720/meteor-llm`（linux/amd64・linux/arm64）です。

- **タグ:** リリースごとに `X.Y.Z`・`X.Y`・`latest`、`main` への push ごとに開発版 `X.Y.Z-dev.g<commit>`（`latest` は付けません）。
- **イメージ:** [distroless](https://github.com/GoogleContainerTools/distroless) の static がベースで、シェルはなく nonroot ユーザーで動きます。既定のコマンドは `proxy` です。
- **ライセンス表記:** アーカイブとイメージ（`/usr/share/doc/meteor-llm/`）には `LICENSE` と `THIRD_PARTY_NOTICES.md` を入れています。後者には、移植元でモデルのコストデータも取り込んでいる LiteLLM のライセンス（MIT）と、同梱する Go モジュールのライセンスをまとめています。
- **バージョン:** `meteor-llm version`（または `--version`）で表示します。

## クイックスタート

`config.yaml` を書きます（LiteLLM と同じ形です）。

```yaml
model_list:
  - model_name: gpt
    litellm_params:
      model: openai/gpt-5-mini
      api_key: os.environ/OPENAI_API_KEY
  - model_name: claude
    litellm_params:
      model: anthropic/claude-sonnet-4-5
      api_key: os.environ/ANTHROPIC_API_KEY

general_settings:
  master_key: os.environ/MASTER_KEY
```

起動します。

```bash
docker run --rm -p 4000:4000 -v "$PWD/config.yaml:/config.yaml:ro" \
  -e MASTER_KEY -e OPENAI_API_KEY -e ANTHROPIC_API_KEY \
  ghcr.io/nonchan7720/meteor-llm:latest proxy -c /config.yaml
```

呼び出します。Messages API から `gpt` を呼ぶと、Responses API に変換して OpenAI へ送ります。

```bash
curl -s localhost:4000/v1/messages -H "x-api-key: $MASTER_KEY" \
  -d '{"model": "gpt", "max_tokens": 256, "messages": [{"role": "user", "content": "Hello"}]}'
```

設定項目の一通りの例は [`config.example.yaml`](config.example.yaml) にあります。

## ドキュメント

| ドキュメント | 内容 |
| --- | --- |
| [使い方](docs/usage.md) | コマンド、共通フラグ、エンドポイント、認証 |
| [設定](docs/configuration.md) | `config.yaml` の書き方、環境変数、タイムアウト |
| [ルーター](docs/router.md) | 振り分け方式、リトライ、フォールバック、クールダウン、Redis での共有 |
| [自動ルーター](docs/auto-router.md) | Jev やヒューリスティックでリクエストの難しさを判定し、段階ごとのモデルへ振り分ける complexity router |
| [応答キャッシュ](docs/cache.md) | 仮想キーごとの応答キャッシュ、リクエストごとの制御、ヒットの請求 |
| [API 形式の相互変換](docs/api-translation.md) | Responses API・Messages API・Chat Completions API の変換、`drop_params` |
| [AWS Bedrock](docs/bedrock.md) | InvokeModel / Converse、認証、エラー、未対応のもの |
| [System One（Jev）](docs/systemone.md) | TypeSafe の Jev への `/v1/systemone` の中継と、chat のモデルで Jev の問いに答える LocalJev 方式のバックエンド |
| [Azure OpenAI](docs/azure.md) | Responses API と Chat Completions への送り先、認証、エラー、コスト、未対応のもの |
| [ガードレール](docs/guardrails.md) | 実行のタイミング、ブロック、Bedrock Guardrails |
| [コールバック](docs/callbacks.md) | `generic_api` / `datadog` / `s3` / `otel`、ログの形式 |
| [仮想キー](docs/virtual-keys.md) | DB の設定、`/key/*` API |
| [コスト集計と上限](docs/cost.md) | コストの計算、コストキー、上限、集計のキュー（Redis / SQS / SNS / Kafka） |
| [アーキテクチャ](docs/architecture.md) | レイヤとパッケージ構成 |
| [開発環境](docs/development.md) | ツールチェーン、`mise` タスク、CI、コストマップの更新 |
| [テスト](docs/testing.md) | LiteLLM との差分テスト、実モデルでの検証 |
| [リリース](docs/release.md) | release-please と GoReleaser によるリリースの流れ |

## 開発

ツールは [mise](https://mise.jdx.dev/) で固定しています。

```bash
mise install    # ツールチェーン
mise run build  # ./bin/meteor-llm
mise run ci     # tidy / vet / lint / test / build など（GitHub Actions と同じ）
```

詳しくは [開発環境](docs/development.md) を参照してください。

## ライセンス

[MIT](LICENSE)
