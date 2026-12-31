# コールバック

`litellm_settings.callbacks` は成功・失敗の両方、`success_callback` は成功のみ、`failure_callback` は失敗のみを記録します。設定は LiteLLM と同じくトップレベルの `callback_settings.<名前>` に書きます。どのコールバックもバッチで送り、停止時に残りを送ります。

## 送り先

| 名前 | 送り先 | 設定 |
| --- | --- | --- |
| `generic_api` | 任意の HTTP エンドポイント | 環境変数 `GENERIC_LOGGER_ENDPOINT` / `GENERIC_LOGGER_HEADERS`、`litellm_settings.generic_logger_headers`。`callback_settings.<任意の名前>` に `callback_type: generic_api` を書くと、その名前で `endpoint` / `headers` / `event_types` / `log_format`（`json_array` / `ndjson` / `single`）/ `max_retries` / `retry_delay` / `timeout` を持つ generic_api を定義できます（`headers` は省略できます。LiteLLM は `headers` の無い定義を警告だけ出して使いませんが、ログが黙って落ちるのを避けるためです） |
| `datadog` | Datadog Logs（`/api/v2/logs`） | `DD_API_KEY` と `DD_SITE`、または `LITELLM_DD_AGENT_HOST`（`LITELLM_DD_AGENT_PORT`）。`DD_BASE_URL`、`DD_SOURCE`、`DD_SERVICE`、`DD_ENV`、`DD_VERSION`、`DD_TAGS`、`DD_BATCH_SIZE` |
| `s3` / `s3_v2` | S3（呼び出しごとに 1 オブジェクト） | `litellm_settings.s3_callback_params`（`s3_bucket_name`、`s3_path`、`s3_region_name`、`s3_endpoint_url`、`s3_aws_*`、`s3_use_key_prefix`、`s3_partition_granularity`、`s3_server_side_encryption` など）。チームを保存しないため `s3_use_team_prefix` には対応せず、指定すると起動時に警告します |
| `otel` | OpenTelemetry（`litellm_request` スパン。ガードレールの実行ごとに子の `guardrail` スパン） | `OTEL_EXPORTER`（`console` / `otlp_http` / `otlp_grpc`。`OTEL_ENDPOINT` だけを指定すると LiteLLM と同じく `otlp_http`）、`OTEL_ENDPOINT`、`OTEL_HEADERS`（`OTEL_EXPORTER_OTLP_*` も可）、`OTEL_SERVICE_NAME`。リクエストの `traceparent` ヘッダがあれば呼び出し元のトレースに入れます。`callback_settings.otel.message_logging: false` でプロンプト・システムプロンプト・ツール・応答を載せない |

## ログの形式

- ログの StandardLoggingPayload は LiteLLM の形に合わせています（`model` は `<provider>/<上流のモデル>`、Messages API の `messages` は先頭にシステムプロンプト、`usage_object` は Chat Completions の形、空の値は `null` など。差分テストで LiteLLM の出力と比べています）。
- 仮想キー・master key で認証できなかった呼び出しも LiteLLM と同じく失敗として記録し（`error_information.error_class` は `ProxyException`）、failure フックも呼びます。このとき LiteLLM は送信元の情報を載せませんが、meteor-llm は無効なキーを誰が使おうとしたか分かるよう、送信元の IP・User-Agent・リクエストのタグとパラメータを記録します。
- 知らないモデル名の呼び出しは `ProxyModelNotFoundError`（`model_group` とパラメータは空）、JSON のオブジェクトとして読めないボディは `ProxyException`（`messages` は LiteLLM の既定の値で、送信元の情報は載せません）として、LiteLLM と同じに記録します。
- プロバイダに送る前に断った呼び出しも LiteLLM と同じ形で記録します。対応しないパラメータ（`UnsupportedParamsError`）は `custom_llm_provider` と `error_information.llm_provider` を `null`（LiteLLM がプロバイダ名を付ける、Responses API の変換できない項目のエラーでは `llm_provider` を付けます）、`model_parameters` を `{}`、`api_base` を空にします（`model` はプロバイダ付きのまま）。変換の途中で断ったときも、プロバイダが決まる前なら同じ形で（`llm_provider` は、Responses のツールや項目を読めないエラーでは空、パラメータのエラーではプロバイダ名）、Converse のリクエストを組み立てるときのエラーは `api_base` だけが空です。`max_tokens` の無い InvokeModel の呼び出しは `ProxyMissingRequiredParamError` です。
- `model_parameters` の `tools` と `mcp_servers` の各要素の認証情報（`authorization` / `authorization_token` / `headers`）は、LiteLLM と同じく `REDACTED` にします。要素の内側にあるものと、名前が認証情報を表すほかの項目（`password`・`secret`・`cookie`・`credential`・`*_token`・`*_key` など。JSON スキーマのプロパティ名は除く）、URL に含まれる認証情報も `REDACTED` にします。ログの `messages` と `response` に載るツールの定義も同じです。LiteLLM はこれらをそのままログに出します。`api_base` の URL に含まれる認証情報（`user:password@` と、`key` / `token` / `signature` などのクエリパラメータ）も `REDACTED` にします（LiteLLM が伏せるのは `key=` の一部だけですが、認証情報は平文でログに書かない方針のためです）。
- ログの JSON は LiteLLM の `safe_dumps` と同じく、深さ 100 を超える値を `"MaxDepthExceeded"` に置き換えます（generic_api の `json_array` はバッチ全体、`single` / `ndjson` は 1 件、datadog はメッセージが深さの起点です）。
- `normalized_error` は LiteLLM の `normalize_error` と同じ順（文面 → ステータス 529 → 例外クラス → ステータス）で決めます。ただし meteor-llm が自分の言葉で文面を書く例外クラス（接続エラー・タイムアウトなど）は、クラスを先に見ます。
- 環境変数を空文字にしたものは未設定と同じに扱います（LiteLLM は空文字のまま使います）。

## リダイレクト

送信先がリダイレクトを返したとき、`datadog` と `generic_api` は LiteLLM と同じくたどります（301・302・303 は GET、307・308 はログの本文を付けて送り直します）。ただし、別のホスト・ポート・スキームへは `DD-API-KEY` や `headers` に設定したヘッダーを送りません（本文の `Content-Type` と `Content-Encoding` だけを付けます）。送信先の認証情報をほかのサーバーに渡さないためです。同じホストの中と、同じホストの HTTP から HTTPS（既定のポート）へのリダイレクトには付けます。`otel` の OTLP/HTTP は、LiteLLM と同じくリダイレクトをたどりません。

## 送信に失敗したときのログ

コールバックの送信先の認証情報は、meteor-llm 自身のログ（標準エラー出力）に出しません。`generic_api`・`datadog`・`otel`（OTLP/HTTP と gRPC）・`s3` の起動時のエラー、送信の失敗、再試行のログが対象です。

- **URL**: ユーザー情報（`user:password@`）・クエリの値・フラグメントを `REDACTED` にします。リダイレクト先など、エラーに出るほかの URL も同じで、`/login?sig=...` のようにホストのない URL も伏せます。クエリの名前は残ります。
- **設定した値**: 送信先の URL に含まれる値と、送信に使うヘッダーの値・API キー・AWS のシークレットは、エラーや送信先の応答に出てきたときも `REDACTED` にします（4 文字以上のもの。短い値は URL の中だけで伏せます）。JSON の `\/` や `\u002f`、URL の `%2F` や `%252F`、HTML の `&#x2F;` のように書き換えられた形や、ヘッダーの一部だけ（`Bearer` の後ろ、Cookie の 1 つの値など）でも伏せます。応答が途中で切れたときは、値の始まりかもしれない末尾も出しません。
- **AWS SDK が見つけた認証情報**: `s3` では、環境変数・プロファイル・引き受けたロールの認証情報も、失敗したリクエストに使ったセッショントークンと署名を応答から伏せます。`credential_process` の出力もエラーに出しません。
- **読めない URL**: 送信先を URL として読めないときは、URL もエラーの詳細も出さず、読めないことだけを出します。
- **伏せないもの**: ホストとパスはそのまま出ます。パスの一部がトークンかどうかは見分けられないので、パスにトークンを含む送信先では、ログにそのトークンが残ります。トークンは、ヘッダーかクエリで渡してください。

## 停止時

停止時にコールバックの送信先が応答しなくても、送信は停止の猶予時間で打ち切ります。

## LiteLLM との差分

- ログに載せるリクエストヘッダー（`metadata.requester_custom_headers` など）では、LiteLLM が伏せる認証ヘッダーに加えて、名前に `token`・`secret`・`password`・`passwd`・`credential`・`auth`・`apikey`・`api-key` の語を含むヘッダー（`X-Auth-Token`・`X-Access-Token` など。`x-pass-` 付きも）の値も `***REDACTED***` にします。LiteLLM はこれらをそのままログに出しますが、トークンをログに残さないためです。語は `-` か `_` で区切った単位で見るので、`X-Max-Tokens` のような件数は伏せません。

未移植の機能は各パッケージのドキュメントコメントに書いています。
