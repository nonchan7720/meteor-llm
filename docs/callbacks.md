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
- プロバイダに送る前に断った呼び出しも LiteLLM と同じ形で記録します。対応しないパラメータ（`UnsupportedParamsError`）は `custom_llm_provider` と `error_information.llm_provider` を `null`（LiteLLM がプロバイダ名を付ける、Responses API の変換できない項目のエラーでは `llm_provider` を付けます）、`model_parameters` を `{}`、`api_base` を空にし（`model` はプロバイダ付きのまま）、`max_tokens` の無い InvokeModel の呼び出しは `ProxyMissingRequiredParamError` です。
- ログの JSON は LiteLLM の `safe_dumps` と同じく、深さ 100 を超える値を `"MaxDepthExceeded"` に置き換えます（generic_api の `json_array` はバッチ全体、`single` / `ndjson` は 1 件、datadog はメッセージが深さの起点です）。
- `normalized_error` は LiteLLM の `normalize_error` と同じ順（文面 → ステータス 529 → 例外クラス → ステータス）で決めます。ただし meteor-llm が自分の言葉で文面を書く例外クラス（接続エラー・タイムアウトなど）は、クラスを先に見ます。
- 環境変数を空文字にしたものは未設定と同じに扱います（LiteLLM は空文字のまま使います）。

## 停止時

停止時にコールバックの送信先が応答しなくても、送信は停止の猶予時間で打ち切ります。

## LiteLLM との差分

- ログに載せるリクエストヘッダー（`metadata.requester_custom_headers` など）では、LiteLLM が伏せる認証ヘッダーに加えて、名前に `token`・`secret`・`password`・`passwd`・`credential`・`auth`・`apikey`・`api-key` の語を含むヘッダー（`X-Auth-Token`・`X-Access-Token` など。`x-pass-` 付きも）の値も `***REDACTED***` にします。LiteLLM はこれらをそのままログに出しますが、トークンをログに残さないためです。語は `-` か `_` で区切った単位で見るので、`X-Max-Tokens` のような件数は伏せません。

未移植の機能は各パッケージのドキュメントコメントに書いています。

## ログと上流へのリクエストに入れない認証情報

認証情報は、別のプロバイダやログに届かないようにします。次の点は LiteLLM と意図的に変えています。

- **リクエストのボディ**: 認証情報の項目（`azure_ad_token`・`*_api_key`・`*_secret`・`aws_*`・`vertex_*` など）は、どのプロバイダへのボディにも入れません。`extra_body` の直下に書いたものも同じです。LiteLLM は `azure_ad_token` と `extra_body` の中身を OpenAI に送ります。
- **`extra_body` とリクエストの `fallbacks`**: ガードレールは、本文を置き換える `extra_body` とリクエスト自身のフォールバック先の `input`・`messages`・`instructions` も検査します。`pre_call` では、拒否した呼び出しは送らず、伏せたときは伏せた結果を送ります。`during_call` は、本文の `input` などの検査も含めて、プロバイダの呼び出しと並んで動きます。そのため、拒否したときには内容がもう送られていることがあり、クライアントに応答を返さないだけです（続いている呼び出しは取り消します）。伏せ字も、送る内容には反映しません。送る前に拒否する・伏せるには `pre_call` を使ってください。LiteLLM は外側の本文だけを検査します。`extra_body` の `model`・`previous_response_id`・`conversation`・`extra_body`・`stream`・`stream_options` とプロキシ向けの項目（`guardrails`・`num_retries` など）、フォールバック先に書いた `previous_response_id`・`conversation`・`stream` は送りません。ストリームにするかどうかはリクエスト本文の `stream` だけで決めます。応答の検査と課金がこれに従うためです。そのほかの項目は LiteLLM と同じく本文より優先して送ります（自動ルーターの段階の出力上限も置き換えます）。`service_tier`・`tools`・`web_search_options` は料金の計算にも使います。
- **読めない応答**: `post_call` のガードレールがある呼び出しで、プロバイダの応答が JSON のオブジェクトでないときは、検査できないので返さず、エラーにします。
- **ヘッダの値**: 自動ルーターの段階に書いた `extra_headers`・`headers` の値は、名前によらず `routing_decision` で伏せます。LiteLLM は `Authorization` のような名前のものだけを伏せます。`apikey` など LiteLLM が伏せない名前の認証情報、段階の `tools`・`mcp_servers`・`container` にある認証情報、値の中の URL に含まれる認証情報とクエリの値（`api-version` を除く）も伏せます。
- **伏せ字の形**: 自動ルーターの段階に書いた認証情報は、32 文字未満なら全体を `*` にします。それより長いものは LiteLLM と同じく前後の 4 文字ずつを残します。LiteLLM は 9 文字以上で前後を残します。
- **ツールの認証情報**: MCP サーバーの `authorization`・`authorization_token`・`headers` は、LiteLLM と同じく `model_parameters` で `REDACTED` にします。加えて、URL に含まれる認証情報とシェルの `domain_secrets` の値、応答の `tools` にあるものも伏せます。プロバイダにはそのまま送ります。
- **URL**: `api_base` などに含まれる `user:password@` とキーのパラメータは伏せます。課金の記録（キューに送る `api_base`）には、スキームとホストだけを入れます。
- **エラー**: プロバイダのエラーや接続エラーがデプロイメントのキーを引用しているときは、クライアントへの応答でもログでも `REDACTED` に置き換えます。URL に書いたものは、パスワードと、キーを表す名前のパラメータの値が対象です。ユーザー名は、パスワードがないか短いとき、または 20 文字を超えるときに、トークンとみなして置き換えます。
