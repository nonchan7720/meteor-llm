# AWS Bedrock

`bedrock/<モデル ID>` へは、LiteLLM と同じ経路で送ります。AWS SDK v2 で SigV4 署名し、Bedrock のイベントストリームはクライアントの API の SSE にして返します。

| クライアントの API | Claude のモデル（ID に `claude` を含むもの） | それ以外のモデル（Nova・Llama・Mistral など）と `converse/` 経路 |
| --- | --- | --- |
| Messages API（`/v1/messages`） | InvokeModel / InvokeModelWithResponseStream（LiteLLM の `AmazonAnthropicClaudeMessagesConfig`） | Converse / ConverseStream（LiteLLM の Messages → Chat Completions アダプタ → `AmazonConverseConfig`） |
| Responses API（`/v1/responses`） | Converse / ConverseStream（LiteLLM の Responses → Chat Completions ブリッジ → `AmazonConverseConfig`） | 同左 |
| Chat Completions API（`/v1/chat/completions`） | Converse / ConverseStream（LiteLLM の `AmazonConverseConfig`。`invoke/` 経路は未対応で 400） | 同左 |

```yaml
model_list:
  - model_name: claude-bedrock
    litellm_params:
      model: bedrock/us.anthropic.claude-sonnet-4-5-20250929-v1:0
      aws_region_name: us-east-1
      # 省略時は SDK の既定（環境変数・共有設定・インスタンスロール）
      aws_access_key_id: os.environ/AWS_ACCESS_KEY_ID
      aws_secret_access_key: os.environ/AWS_SECRET_ACCESS_KEY
```

## 認証・リージョン・送り先

- 認証: `aws_access_key_id` / `aws_secret_access_key` / `aws_session_token`、`aws_profile_name`、`aws_role_name`（`aws_session_name`、`aws_external_id`）。`api_key` は Bedrock API キーとして Bearer で送ります。送り先が HTTPS でなければ送らずにエラーにします（SDK の Bearer 認証と同じ。LiteLLM は http の送り先にも送ります）。
- リージョン: `aws_region_name` → ARN やモデルのパス（`bedrock/eu-west-1/anthropic.claude-...`）のリージョン → `AWS_REGION_NAME` → `AWS_REGION` → 共有設定（プロファイルのリージョン、`AWS_DEFAULT_REGION`）→ `us-west-2`。
- 送り先: LiteLLM と同じく、InvokeModel は `api_base` → `aws_bedrock_runtime_endpoint` → 環境変数 `AWS_BEDROCK_RUNTIME_ENDPOINT` → リージョンの既定、Converse は `aws_bedrock_runtime_endpoint` → `AWS_BEDROCK_RUNTIME_ENDPOINT` → `api_base` → リージョンの既定。Converse の送り先が OpenAI の経路（`/openai/v1`・`/v1/chat/completions`・`/v1/responses` など）で終わる場合は、LiteLLM と同じくその経路を外してから `/model/<ID>/converse` を付けます。
- `extra_headers` は LiteLLM と同じく Bedrock への要求に付けます。AWS のヘッダ（`x-amz-*`・`x-amzn-*` など）は SigV4 の署名に含め、それ以外は署名の後に付けます。SigV4 でない `Authorization` は署名の代わりに送ります（Bedrock API キーのときは API キーが優先）。
- `invoke/`・`converse/`・`nova/` などの経路とリージョンのパスはモデル ID から外します。ARN（推論プロファイル）も使えます。

## InvokeModel（Claude）

InvokeModel のボディは LiteLLM の `AmazonAnthropicClaudeMessagesConfig` と同じく変換します（`pkg/domain/translate/bedrockinvoke`。期待値は LiteLLM の公式イメージ内で LiteLLM 自身を動かして生成）。`anthropic_version: bedrock-2023-05-31` を入れ、`model` と `stream` を外し、`reasoning_effort` や `thinking` をモデルが受け付ける形（adaptive thinking と `output_config.effort`、thinking の予算、モデルごとの effort 上限）に直し、structured output はモデルに応じて `output_config.format` か最後の user ターンへの埋め込みにし、`context_management` は Bedrock が受け付ける edit だけを残します。`anthropic_beta` はクライアントの `anthropic-beta` と使っている機能から作り、Bedrock の名前に変換します（クライアントの beta のうち Bedrock が受け付けるものは、LiteLLM と同じく `anthropic-beta` ヘッダでも送ります）。`cache_control` からは Bedrock が拒否する `scope` を外し、LiteLLM が拒否するリクエスト（`speed`、サンプリングパラメータを持たないモデルへの `temperature` など）は LiteLLM と同じステータスとメッセージで返します。

InvokeModel のストリームは LiteLLM と同じく、`amazon-bedrock-invocationMetrics` をそのチャンクの `usage` に移し、`message_delta` の usage を `message_stop` の時点で補い、`message_stop` なしで終わったストリームは LiteLLM の incomplete-stream エラーで閉じます。

## Converse

Converse のボディは LiteLLM と同じく、クライアントの要求を Chat Completions に変換してから Converse の要求にします（メッセージ・システム・ツール・tool_choice・thinking と reasoning_effort・構造化出力・stop・推論パラメータ・キャッシュポイント・画像と文書）。モデルが受け付けないパラメータは LiteLLM と同じく 400 にし、OpenAI のパラメータでないフィールド（`top_k` など）はそのまま `additionalModelRequestFields` に入れます（LiteLLM が自分で使うキーワード、`tags`・`num_retries`・`fallbacks` などは送りません）。Responses API では、LiteLLM と同じく `litellm.responses()` が引数として受けないフィールドも Chat Completions の呼び出しに渡します。Chat Completions に変換できない Responses のフィールド（`max_tool_calls`・`partial_images` など）は 400 にし、`client_metadata` は送りません。応答・ストリームも LiteLLM と同じくクライアントの API の形にします。

## エラー

Bedrock のエラーはクライアントの API のエラー形式で返します。InvokeModel ではステータスをそのまま返し（`error.type` は LiteLLM の対応表どおりで、503 は `api_error`）、ストリームの途中の例外は LiteLLM と同じステータスの `error` イベント（例外の payload を文面に引用）で、最初のチャンクより前の例外はそのステータスの JSON エラーで返します。InvokeModel のストリームで JSON として読めないチャンク（構文エラー、オブジェクトでない値）は、LiteLLM と同じく `api_error` でストリームを終え、最初のチャンクなら 500 の JSON エラーで返します。

Converse では LiteLLM の例外の対応付けと同じく、500 を 503、タイムアウトを 408、スロットリングを 429 にします。文面は `Bedrock: rate limited: <Bedrock の文面>` のように Bedrock の文面を含めます。ストリームの途中で Bedrock が例外（`throttlingException` など）を返したときは、LiteLLM の例外の対応付けと同じステータスで、Messages API は `error` イベント、Responses API は `response.failed` にして終えます。イベントストリームの `error` メッセージは、botocore と同じくステータス 400、payload を文面にします。

ストリームの本文が途中で壊れた場合（イベントの途中で終わる・チェックサムが合わない・イベントが 1 つもない）は LiteLLM と同じ 502（`BadGatewayError`）、接続が途中で切れた場合は 500（`APIConnectionError`）、`timeout` を超えて何も届かない場合は 408（`Timeout`）で、同じく `error` イベント／`response.failed` にして終えます。JSON として読めないイベントは、LiteLLM と同じく 500（`APIConnectionError`）で終えます。

ログの `error_class` と `normalized_error` は、これらの LiteLLM の例外クラスで記録します。ただし接続が切れた・止まった場合は、LiteLLM と同じく httpx の `ReadError` / `ReadTimeout`（`error_code` と `llm_provider` は空）で、そこまでの usage を付けて記録します（InvokeModel は `message_start` の入力トークンと生成した分、Converse は送った chat メッセージから見積もったプロンプトと生成した分）。ストリームの途中で Bedrock が例外を返した場合と、Converse の本文を読めなかった場合は、LiteLLM と同じく `BedrockError`（`error_code` はステータス、`llm_provider` は空）として、同じくそこまでの usage を付けて記録します（生成トークンは `message_delta` の `output_tokens`、届いていなければ生成した分の見積もり）。JSON として読めないチャンク・イベントは、LiteLLM は Python の例外（`JSONDecodeError` / `AttributeError` など）のまま記録しますが、meteor-llm はプロバイダの失敗として記録します。

Converse の応答を Messages API に変換した呼び出しは、LiteLLM と同じく Bedrock が返した `totalTokens` を `total_tokens` に記録します。

Bedrock でも `timeout` は他のプロバイダと同じく、応答ヘッダまでと本文の読み取り 1 回ごとの上限です。InvokeModel のストリームが途中で切れたり止まったりしたときも、`error` イベントで終えます。Bedrock の応答ヘッダ（`x-amzn-requestid` など）は他のプロバイダと同じく `llm_provider-` を付けて返します。STS などで認証情報を得られなかった場合は Bedrock のエラーではないので 500 になります。SDK のリトライはしません（LiteLLM も botocore のリトライを使いません）。

## 未対応のものと LiteLLM との違い

### まだ対応していないもの

400 を返します。`count_tokens`、`invoke/` 経路の Claude 以外のモデル（Titan・Llama など。LiteLLM はモデルごとの InvokeModel 形式に変換します。どのプロバイダの形式か分からないモデル、たとえば `invoke/` に付けたアプリケーション推論プロファイルの ARN は、LiteLLM と同じく 404 です）と `invoke/` 経路への Responses API、Bedrock の OpenAI 互換の Responses API（`openai.gpt-oss` など、LiteLLM が bedrock-runtime の `/openai/v1/responses` に送るモデル）、Claude Platform（`claude_platform/`）と bedrock-mantle（`mantle/`）、Converse の `guardrailConfig`、URL で渡した画像・文書・動画（`http(s)://` は LiteLLM がダウンロードして埋め込みますが、meteor-llm は外部へ取りに行きません。base64 で渡してください。`s3://` も未対応です）。

`invoke/` に推論プロファイルの ARN を付けたデプロイメントは、Messages API では使えますが、Chat Completions API で呼ぶと 404 になり、LiteLLM と同じくデプロイメント全体がクールダウンします。その間は Messages API の呼び出しも 429 になります。同じモデルグループを両方の API で使う場合は、Converse の経路（`invoke/` を付けない）にするか、そのデプロイメントに `cooldown_time: 0` を設定してください。

### Converse での LiteLLM との違い

ストリームに対応しないモデルで LiteLLM が行う疑似ストリーム（fake stream）はせず、ConverseStream を呼びます。`/v1/models` のコンテキスト長は LiteLLM のモデル情報を移植していないため返しません。Messages API では `context_management` のポリフィル、`message_start` の入力トークンの見積もり、advisor ツールと MCP ゲートウェイのツールを移植していません。一覧は `pkg/domain/translate/converse/doc.go`・`pkg/domain/translate/messageschat/doc.go`・`test/compat/known_test.go` にあります。

### InvokeModel での LiteLLM との違い

`cache_control.ttl` はモデルを問わずクライアントの指定どおり送ります（LiteLLM は Claude 4.5 より前のモデルでは外します）。ほかの違いは `pkg/domain/translate/bedrockinvoke` のパッケージ文書にあります。
