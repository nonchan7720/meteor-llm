# API 形式の相互変換

Responses API と Messages API のどちらからもすべてのデプロイメントを呼べます。形式が違うときは LiteLLM と同じく変換します。

## 変換の向き

- Messages API（`/v1/messages`）で `openai/...` を呼ぶと、OpenAI Responses API に変換して送ります（LiteLLM の `LiteLLMMessagesToResponsesAPIHandler`）。`pkg/domain/translate/messagesbridge`。
- Responses API（`/v1/responses`）で `anthropic/...` を呼ぶと、Chat Completions 形式を経由して Anthropic Messages API に変換します（LiteLLM の Responses → Chat Completions ブリッジと Anthropic の変換）。`pkg/domain/translate/responsesbridge`。

## Chat Completions API

Chat Completions API（`/v1/chat/completions`）は、LiteLLM と同じく `litellm.completion` の経路で各プロバイダの変換を通して送ります。

| デプロイメント | 送り先と変換 |
| --- | --- |
| `openai/...` | OpenAI の Chat Completions（LiteLLM の OpenAI の変換。`pkg/domain/translate/openaichat`）。モデル名から o シリーズ・GPT-5・それ以外（コストマップにないモデルを含む）を判定してパラメータを変換します |
| `azure/...` | Azure の Chat Completions（LiteLLM の Azure の変換。`pkg/domain/translate/azurechat`） |
| `bedrock/...`（Converse で呼ぶモデル。Claude も含む） | Converse / ConverseStream（`AmazonConverseConfig`。`pkg/domain/translate/converse`） |

LiteLLM の proxy と同じく次のように扱います。

- 応答とストリームのチャンクの `model` は、クライアントが指定したモデル名に書き換えます。ストリームは `data: [DONE]` で終わり、途中で失敗したときは `data: {"error": ...}` の後に `[DONE]` を送ります。
- ストリームでは上流に `stream_options.include_usage: true` を付けて usage を受け取ります。クライアントが `include_usage` を求めていなければ usage のチャンクは返しません（ログには記録します）。求めていれば、最後にコスト（`usage.cost`）入りの usage のチャンクを返します。各チャンクの `finish_reason` は終わるまで `null`、`role` は最初のチャンクだけです。
- ボディの `metadata` は LiteLLM と同じくプロキシのメタデータとして扱い、上流には送りません。ログの `requester_metadata` には、リクエストヘッダ（キーのヘッダを除き、認証情報は伏せたもの）と `metadata` の内容を記録します。
- `messages` のない呼び出しは上流に送らず 400（`ProxyMissingRequiredParamError`）にします。上流のエラーの形は「ストリーミングとエラー」にあります。

まだ対応していないもの: Anthropic（`anthropic/...`）のデプロイメントと Bedrock の `invoke/` 経路への Chat Completions は 400 です。OpenAI で LiteLLM が Responses API に回すモデル（コストマップで `mode: responses` の `o1-pro`・`gpt-5-pro`・codex 系、関数ツールと推論を併用する gpt-5.4 以降など）も、meteor-llm は Chat Completions に送ります。そのほかの違いは `pkg/domain/translate/openaichat` のパッケージ文書にあります。

Anthropic に変換したリクエストが beta 機能（構造化出力の `output_format`、web fetch・memory ツールなど）を使うときは、LiteLLM と同じく必要な `anthropic-beta` を付けます。

## ストリーミングとエラー

ストリーミングもイベントごとに変換します。Chat Completions を経由する Responses API のストリーム（Anthropic・Bedrock Converse）では、LiteLLM と同じく最後の `response.completed` に、ストリームのチャンクが持っていた `provider_specific_fields`（thinking のブロックや Web 検索の結果、Converse のガードレールの `trace` など。キーごとに最後のチャンクの値）を付けます。ガードレール・コールバック・ログはクライアントの形式で動きます。上流のエラーはステータスとメッセージをクライアントの形式で返します。ただし、LiteLLM と同じくエラーの文面で決まるものは、先に例外の型とステータスを変えます。OpenAI では、文面に「rate limit」や「Request too large」があれば 429、「A timeout occurred」なら 408、「The server had an error processing your request.」なら 500 です。`invalid_request_error` を含むエラーは 5xx でも `BadRequestError` で、ステータスは変わりません。Anthropic では、413 が 400 に、ステータスが 5xx の `overloaded_error` が 529 になります。リトライ・フォールバック・ログにも、変えた後の型とステータスを使います。OpenAI と Azure OpenAI のエラーは、LiteLLM の proxy と同じくステータスを `error.code` に、上流の `param` を `error.param` にし、上流のそのほかの項目（上流の `code` など）を `error.provider_specific_fields` に入れます。Messages API のクライアントにも同じ `provider_specific_fields` を付けます。Anthropic のデプロイメントへの Messages API の呼び出しのエラーも作り直し、`error.type` はステータスから決め、`error.details` は残し、`request_id` は付けません。グループのデプロイメントがすべてクールダウン中のときの `retry-after` は、Messages API では付けません。過負荷の 529 は、OpenAI 形式では OpenAI と同じ 503（`type` は `service_unavailable_error`、`code` は `server_is_overloaded`）です。OpenAI 形式（Responses API・Chat Completions）の `error.type` は、LiteLLM と同じく LiteLLM が上流のエラーから作る例外の型です。429 の `RateLimitError` は `throttling_error`、`InternalServerError` は `internal_server_error` で、この 2 つは上流の型を置き換えます。ほかの例外では、上流が OpenAI か Azure OpenAI で、LiteLLM の例外が上流のボディを持つとき（400 など）は、上流のエラーの型を使います（`invalid_request_error` を含む 401・403・404 も同じです）。型がないときと、ほかの上流（Anthropic・Bedrock。例外が上流の型を持たない）では、ステータスで決めます（401 は `authentication_error`、403 は `permission_error`、429 は `rate_limit_error`、ほかの 4xx は `invalid_request_error`、5xx は `internal_server_error`）。変換した呼び出しでは次のものを 400 にします。

- Responses → Anthropic の `previous_response_id`。変換したレスポンスはどこにも保存されないので、`/v1/responses/{id}` への操作も 404 です。
- Messages → OpenAI の `stop_sequences`。Responses API に対応するものがないためです（LiteLLM はこの場合 Chat Completions に回します）。
- OpenAI モデルへの `/v1/messages/count_tokens`。

## 対応しないパラメータ（`drop_params`）

上流の API やモデルに対応するものがないパラメータ（Messages → OpenAI の `top_k`、Responses → Anthropic の `text.verbosity`、サンプリングを廃止したモデルの `temperature` など）は、既定では 400 にします。`drop_params` を有効にすると、LiteLLM と同じくそれらを外して送ります（強制の `tool_choice` に応じられないモデルでは `auto` に下げます）。有効になるのは次のどれかです（上が優先）。

1. `litellm_settings.drop_params: true`、または環境変数 `LITELLM_DROP_PARAMS=true`。すべての呼び出しで外します。
2. リクエストの `drop_params`（`true` / `false`）。上流には送りません。
3. Claude Code（User-Agent が `claude-cli/` / `claude-code/`）、Codex（`codex_cli_rs/` など）、GitHub Copilot Chat（`GitHubCopilotChat/`）からの呼び出し。これらは自分の API のパラメータを付けてくるため、既定で外します。`litellm_settings.drop_params: false` と書くとこの既定はなくなります。
4. デプロイメントの `litellm_params.drop_params`。

`drop_params` を有効にしても、続きを要求する `thread`（`type: continue`）は会話が失われるので 404、Messages → OpenAI の `stop_sequences` は外すと応答が変わる（LiteLLM は Chat Completions に回して効かせる）ので 400 のままです。

## レスポンス ID

レスポンス ID は LiteLLM と同じ形式（`resp_` + base64 のデプロイメント情報）に書き換えるので、`/v1/responses/{id}` は元のデプロイメントへ届きます。`previous_response_id` は、元のデプロイメントが要求されたモデルグループにあればそこへ送り、なければ要求されたグループのデプロイメントへ送ります。LiteLLM では `router_settings.optional_pre_call_checks` に `responses_api_deployment_check` を書いたときの動きで、meteor-llm は常にこうします（LiteLLM の既定はグループ内でランダムに選ぶため、前のレスポンスを持たないデプロイメントに当たることがあります）。
