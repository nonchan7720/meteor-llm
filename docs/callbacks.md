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

## 標準出力と標準エラーの暗号化

meteor-llm が標準出力と標準エラーに書くものでは、クライアントやモデルの文章が入りうる値をすべて暗号化します。成功・失敗・マスク・ブロックのどの呼び出しでも同じで、無効にする設定はありません。対象は次の 2 つです。

- `otel` コールバックの `console` が標準出力に書くスパン（送り先を指定しないときの既定）
- 標準エラーに書くプロキシ自身のログ。ライブラリが自分で書くログ（net/http・Redis・MySQL・OpenTelemetry・gRPC・AWS と Azure の SDK）もここに集めます

ネットワークの先に送るもの（`otlp_http`・`otlp_grpc`・`generic_api`・`datadog`・`s3`）は変わりません。

隠すものではなく、そのまま書くものを列挙し、**一覧にない値はすべて暗号化します**。

| 出力 | そのまま書く値 |
| --- | --- |
| スパン | 時刻、トレース ID・スパン ID、成否。属性では、モデル名・プロバイダ・呼び出しの種類・接続先のホスト、数値のパラメータ（`max_tokens`・`temperature`・`top_p`）、トークン数、応答と呼び出しの ID、終わり方、エラーのクラスとステータスコード、仮想キーのハッシュ・別名・ユーザー ID・チーム ID、ガードレールの名前・モード・結果、`hidden_params` のコストと所要時間 |
| プロキシのログ | 時刻・レベル・メッセージ（コードにある決まった文）、行ごとに決めた値だけ（コールバックやガードレールの名前、UUID の呼び出し ID、件数・試行回数・ステータスなど）。同じキーでも、ほかの行やグループの中では暗号化します |

- モデル名は、設定にある名前（グループ名とデプロイメントのモデル名）かコスト表にある名前のときだけそのまま書きます。それ以外は、クライアントやプロバイダが決めた文字列なので暗号化します（モデル名の欄に API キーを書いた呼び出しなど）。`openai/gpt-4o` のように `/` の前を除くとコスト表にある名前は、`/` の前が対応するプロバイダの名前のときだけそのまま書きます。
- 呼び出しの ID は、クライアントが決められる場合に備えて、UUID のときだけそのまま書きます。
- 応答の ID は、OpenAI・Azure・Anthropic・Bedrock とこのプロキシが作る形のときだけ、終わり方とトークン数の項目名は、知られているもののときだけそのまま書きます。`usage_object` のそれ以外の項目は、`other` に項目名ごとまとめて暗号化します。
- リクエストのパス、送信元の IP、`applied_guardrails` は、クライアントが書いた文字列が入りうるため暗号化します。
- ログの `error` と `panic` は暗号化し、原因の種類だけを `error_type`・`panic_type` にそのまま書きます（例: `syscall.Errno (connection refused)`）。呼び出しに属さない失敗（Redis・DB・キュー・ログの送信。OpenTelemetry の送り先への失敗も含みます）では、接続先のホストとポート（`error_at`）と、SQLSTATE・MySQL のエラー番号・AWS のエラーコード・gRPC のコード・HTTP ステータス（`error_code`）もそのまま書きます。
- `generic_api` の送り先は、スキームとホストだけをそのまま書きます。URL のユーザー名・パス・クエリには認証情報が入りうるためです。
- 認証ヘッダーなどは、これまでどおり伏せてから暗号化します。マスクした文章はマスクした後のもの、ブロックした文章は `[blocked by guardrail]` を暗号化します。復号しても元の文章は出ません。
- 停止時のエラーも、標準エラーには文面を出さず、暗号化したログにだけ書きます。起動時のエラー（設定の誤りなど）は、呼び出しを受ける前なのでそのまま出しますが、`os.environ/` で読んだ値と、鍵・パスワード・URL などの設定や環境変数の値は `(hidden)` に置き換えます。URL はスキームとホストだけを残します（パスの各部分も隠すので、DB の名前なども出ません）。設定の名前の書き間違いは行番号だけを示し、ほかの設定に書かれた値も、鍵のように見える語（英字と数字が混ざった長い語など）は隠します。Kafka の `brokers` はホストとポートを残し、認証情報だけを隠します。対応していない設定があるときの警告は、その数だけをそのまま書き、名前は暗号化します。
- プロセスを止める panic も、Go のランタイムではなくこのログに書きます。値は暗号化し、エラーならその種類（`panic_type`）と、起きた場所の関数名と行番号（`stack`）はそのまま書きます。終了コードは Go のランタイムと同じ 2 です。
- 防げないものが 1 つあります。ライブラリが自分で始めた goroutine の中で、ライブラリ自身が起こす panic は、Go のランタイムがその値をそのまま書きます。

### 鍵

鍵は、ブロックした文章の保存と同じ元（`LITELLM_SALT_KEY`、なければ先頭の master key）から、用途を分けて作ります。どちらもないとき（master key なしで起動したとき）は、文章の代わりに `[left out: no key to encrypt it with]` と書き、起動時に警告します。

### 復号

`meteor-llm decrypt-log` は、標準入力のログを 1 行ずつ復号して標準出力に書きます。JSON の行は JSON のまま残り、ログを集める仕組みが行全体を JSON の文字列に包んでいても読めます。

```bash
meteor-llm decrypt-log --config config.yaml < proxy.log
LITELLM_SALT_KEY=... meteor-llm decrypt-log < proxy.log     # 設定ファイルなし
```

`LITELLM_SALT_KEY` と、設定（なければ `LITELLM_MASTER_KEY`）の master key をすべて試します。鍵を変える前のログは、`LITELLM_SALT_KEY` に古い鍵を入れて読みます。復号できない値はそのまま残し、その数を標準エラーに書きます。復号した結果には文章がそのまま出るので、出力先に注意してください。画面の表示を変える文字（制御文字、文字の向きを変える書式文字、行区切り）は `\u202e` のような形で書きます。

### 暗号の形式

暗号化した値は `enc:v1:<scrypt の salt>:<本体>` です。

- 方式は AES-256-GCM です。本体は salt（16 バイト）、nonce（12 バイトの乱数。値ごとに新しく作ります）、暗号文、認証タグ（16 バイト）をこの順につなぎ、パディングなしの base64url にしたものです。追加認証データ（AAD）は、本体の前までの文字列（`enc:v1:<scrypt の salt>:`）です。
- まず、鍵の元から scrypt（N=32768、r=8、p=3）で 32 バイトの値を作ります。scrypt の salt は、プロセスが起動するたびに作る 16 バイトの乱数で、値の 2 番目の部分にパディングなしの base64url で書きます。鍵は、その値から HKDF-SHA256（salt は本体の salt、info は `meteor-llm/stdout-log/v1/aes-256-gcm`）で作る 32 バイトです。本体の salt は、プロセスごとと、2^30 個の値ごとに変えます。
- どの鍵の元で暗号化したかは書いていないので、`decrypt-log` は手元の鍵を順に試します。

## 停止時

停止時にコールバックの送信先が応答しなくても、送信は停止の猶予時間で打ち切ります。

## LiteLLM との差分

- `otel` の `console` とプロキシ自身のログでは、文章が入りうる値を暗号化します（[標準出力と標準エラーの暗号化](#標準出力と標準エラーの暗号化)）。LiteLLM は暗号化しません。
- ガードレールがブロックした呼び出しのログには、入力も応答も載せず `[blocked by guardrail]` と書きます（[guardrails.md](guardrails.md#ブロックした呼び出しのログ)）。
- ログに載せるリクエストヘッダー（`metadata.requester_custom_headers` など）では、LiteLLM が伏せる認証ヘッダーに加えて、名前に `token`・`secret`・`password`・`passwd`・`credential`・`auth`・`apikey`・`api-key` の語を含むヘッダー（`X-Auth-Token`・`X-Access-Token` など。`x-pass-` 付きも）の値も `***REDACTED***` にします。LiteLLM はこれらをそのままログに出しますが、トークンをログに残さないためです。語は `-` か `_` で区切った単位で見るので、`X-Max-Tokens` のような件数は伏せません。

未移植の機能は各パッケージのドキュメントコメントに書いています。
