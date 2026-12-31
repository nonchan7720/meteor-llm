# 使い方

## コマンド

| コマンド | 内容 |
| --- | --- |
| `meteor-llm proxy` | LLM proxy。ガードレール・コールバック・`/guardrails/apply_guardrail` を含む |
| `meteor-llm guardrail serve` | 設定したガードレールだけを `/guardrails/apply_guardrail` で提供（モデルの転送はしない） |
| `meteor-llm cost-worker` | `general_settings.cost_queue` のキューからコストの集計を読み、DB に書く（提供するのはヘルスチェックだけ）。[集計のキュー](cost.md#集計のキュー)を参照 |

ソースからビルドして試す場合:

```bash
mise run build
CONFIG_FILE_PATH=config.example.yaml ./bin/meteor-llm proxy            # LLM proxy（:4000）
./bin/meteor-llm guardrail serve -c config.example.yaml --port 4001     # ガードレール専用サーバー
./bin/meteor-llm cost-worker -c config.example.yaml --port 4002         # 集計のキューを DB に書くワーカー
```

## 共通フラグ

| フラグ | 内容 |
| --- | --- |
| `--config` / `-c` | 設定ファイル。省略時は環境変数 `CONFIG_FILE_PATH` |
| `--host` | 待ち受けるアドレス（既定 `0.0.0.0`） |
| `--port` | 待ち受けるポート（既定 `4000`） |
| `--log-level` | `debug` / `info` / `warn` / `error` |

ログは標準エラーに JSON で出力します。

## 停止とエラー

- SIGINT / SIGTERM でグレースフルに停止し、処理中のリクエストを最大 30 秒待ってから（終わらないストリームはそこで切ります）、別に最大 30 秒かけてコールバックのキューを送り切ります。2 回目のシグナルですぐに終了します。
- DB の障害などプロキシ自身が説明しないエラーは、クライアントには `Internal Server Error` だけを返し、詳細はログに出します。

## エンドポイント

| メソッドとパス | 内容 |
| --- | --- |
| `POST /v1/responses`（`/responses` も可） | OpenAI Responses API。ストリーミング対応 |
| `GET` / `DELETE /v1/responses/{id}`、`POST /v1/responses/{id}/cancel`、`GET /v1/responses/{id}/input_items` | レスポンス ID を作ったデプロイメントへ転送。使えるのはレスポンスの持ち主だけです（[レスポンス ID](api-translation.md#レスポンス-id)） |
| `GET /v1/models` | 設定したモデル名の一覧。LiteLLM と同じく、LiteLLM のモデル情報（とデプロイメントの `model_info`）にあるモードとコンテキスト長（`mode`・`max_input_tokens`・`max_output_tokens`）を付けます。`created` は LiteLLM と同じ固定値（1677610602。環境変数 `DEFAULT_MODEL_CREATED_AT_TIME` で変えられます）です。`general_settings.cost_map`（[コストマップの上書き](cost.md#コストマップの上書き)）はここには反映しません（追加したモデルは一覧に出ず、置き換えた値も付きません）。`lemonade/` のモデルと、モデル情報に無い `ollama/`・`ollama_chat/` のモデル（モデル名か `base_model`）は、LiteLLM と同じくそのサーバーに問い合わせます。接続先とキーは環境変数 `OLLAMA_API_BASE`（既定 `http://localhost:11434`）・`OLLAMA_API_KEY`、`LEMONADE_API_BASE`（既定 `http://localhost:8000/api/v1`）・`LEMONADE_API_KEY` です。1 回の問い合わせ（転送先を含む）を待つのは `litellm_settings.request_timeout`（既定 6000 秒）までです。4 MiB を超える答え（展開した後の大きさも含む）は、読めなかったものとして扱います。答えはプロセスの中で覚え、失敗したものは 60 秒後に問い合わせ直します |
| `POST /v1/messages` | Anthropic Messages API。ストリーミング対応 |
| `POST /v1/chat/completions`（`/chat/completions` も可） | OpenAI Chat Completions API。ストリーミング対応。OpenAI・Azure OpenAI・Bedrock（Converse で呼ぶモデル）のデプロイメントへ送ります（[API 形式の相互変換](api-translation.md#chat-completions-api)） |
| `POST /v1/messages/count_tokens` | Anthropic のトークン数計測 |
| `POST /v1/systemone`（`/systemone` も可） | TypeSafe の System One API（Jev）。ストリーミングはありません（[System One（Jev）](systemone.md)） |
| `POST /guardrails/apply_guardrail`（`/apply_guardrail` も可） | ガードレールを単体で適用 |
| `GET /health/liveliness`、`GET /health/readiness` | ヘルスチェック |
| `/key/*` | 仮想キーの管理（[仮想キー](virtual-keys.md)） |
| `/cost/*` | コスト上限の設定と集計の参照（[コスト集計と上限](cost.md)） |

## 応答のモデル名

応答が名乗る `model` は、LiteLLM の proxy と同じくクライアントが指定したモデル名（モデルグループ名）にします。プロバイダが返したモデル名ではありません。

- ストリームでない応答（Responses・Messages・Chat Completions）: 応答に `model` があれば書き換えます。フォールバック先が答えた呼び出し、Azure Model Router（モデル名に `model-router` / `model_router` を含む）への呼び出しは、プロバイダ（変換した応答では変換結果）のモデル名のままです。ガードレール・post-call フック・キャッシュ・コストの計算はプロバイダのモデル名で見ます。
- Responses API のストリーム: すべてのイベントに `model` を付け、`response` を持つイベントはその `model` も書き換えます。フォールバックが答えたと分かってからはフォールバック先のグループ名です。呼び出す前のフォールバックなら最初のイベントから、ストリームが途中で切れたあとのフォールバックなら `response.completed` からで、2 段以上たどったときも最初のフォールバック先の名前です。ストリームを終わらせるプロキシ自身の `response.failed` は書き換えません。Azure Model Router への呼び出しと `fastest_response` 付きの呼び出しは、フォールバックするまで書き換えません。
- Chat Completions のストリーム: すべてのチャンクの `model` を書き換えます。フォールバック先のストリームのチャンクはフォールバック先（最初のフォールバック先）のグループ名です。
- Messages API のストリーム: 最初の `message_start` の `message.model` を、フォールバックしたときも含めて指定したモデル名にします。
- キャッシュから返すストリームも同じです。

リクエストの `metadata` か `litellm_metadata` に `"_complexity_router_return_raw_model_name": true` があると、どれも書き換えません。

## 認証

認証は LiteLLM と同じく `x-litellm-api-key`、`Authorization`（`Bearer` / `Basic` / AWS SigV4 の `Credential=`）、`API-Key`、`x-api-key`、`x-goog-api-key`、`Ocp-Apim-Subscription-Key` の順にキーを読みます。空のヘッダはないものとして扱います。キーがない・形式が違う・見つからない・期限切れ・停止中の 401 は、メッセージ・`type`・`param` とも LiteLLM と同じです。`master_key` が未設定なら起動しません（[設定](configuration.md)）。
