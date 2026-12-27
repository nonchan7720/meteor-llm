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

- 応答とストリームのチャンクの `model` は、クライアントが指定したモデル名に書き換えます（フォールバックしたときは[応答のモデル名](usage.md#応答のモデル名)）。ストリームは `data: [DONE]` で終わり、途中で失敗したときは `data: {"error": ...}` の後に `[DONE]` を送ります。
- ストリームでは上流に `stream_options.include_usage: true` を付けて usage を受け取ります。クライアントが `include_usage` を求めていなければ usage のチャンクは返しません（ログには記録します）。求めていれば、最後にコスト（`usage.cost`）入りの usage のチャンクを返します。各チャンクの `finish_reason` は終わるまで `null`、`role` は最初のチャンクだけです。
- ボディの `metadata` は LiteLLM と同じくプロキシのメタデータとして扱い、上流には送りません。ログの `requester_metadata` には、リクエストヘッダ（キーのヘッダを除き、認証情報は伏せたもの）と `metadata` の内容を記録します。
- `messages` のない呼び出しは上流に送らず 400（`ProxyMissingRequiredParamError`）にします。OpenAI・Azure のエラーは、LiteLLM の proxy と同じくステータスを `code` に、上流の `param` と `code`（`provider_specific_fields`）を付けた OpenAI のエラーで返します。

まだ対応していないもの: Anthropic（`anthropic/...`）のデプロイメントと Bedrock の `invoke/` 経路への Chat Completions は 400 です。OpenAI で LiteLLM が Responses API に回すモデル（コストマップで `mode: responses` の `o1-pro`・`gpt-5-pro`・codex 系、関数ツールと推論を併用する gpt-5.4 以降など）も、meteor-llm は Chat Completions に送ります。そのほかの違いは `pkg/domain/translate/openaichat` のパッケージ文書にあります。

Anthropic に変換したリクエストが beta 機能（構造化出力の `output_format`、`context_management`、web fetch・memory ツールなど）を使うときは、LiteLLM と同じく必要な `anthropic-beta` を付けます。

Responses API と Chat Completions API の `context_management` は、OpenAI の書き方（`[{"type":"compaction"}]`）でも、Anthropic の `edits` に直して Claude に送ります。Bedrock の Claude には、受け付ける圧縮の edit（`compact_20260112`）だけを送ります。ほかのモデルでは 400 で、`drop_params` なら外します。`max_tool_calls` のように Chat Completions に対応するものがない Responses API の項目も、`drop_params` なら外して送ります。 Responses API の `web_search` ツールは、ウェブ検索を持たない Bedrock のモデル（Claude など）には、外して送ります。

## `anthropic-beta` ヘッダ

`anthropic-beta` は、LiteLLM と同じく次のものを 1 つにまとめ、重複を除いて名前順に `,` でつないで送ります。

- Messages API のまま Anthropic に送る呼び出し: クライアントのヘッダ、デプロイメントの `extra_headers`、リクエストが使う機能（`thread`・`compaction`・`context_management`・`output_config.format`・`safeguards`・一部のツールなど）に必要なもの。知らない名前もそのまま送ります。
- Responses から Anthropic に変換した呼び出し: クライアントのヘッダ（なければ `extra_headers`）と、必要なもの。LiteLLM が Anthropic 用に知らない名前は外します。
- Bedrock: Bedrock が受け付けるものだけを、Bedrock の名前で送ります（InvokeModel と、Converse の Claude ではボディの `anthropic_beta` にも入れます）。
- OpenAI・Azure: 送りません（スレッドの続きの場合を除く）。

## ストリーミングとエラー

ストリーミングもイベントごとに変換します。Chat Completions を経由する Responses API のストリーム（Anthropic・Bedrock Converse）では、LiteLLM と同じく最後の `response.completed` に、ストリームのチャンクが持っていた `provider_specific_fields`（thinking のブロックや Web 検索の結果、Converse のガードレールの `trace` など。キーごとに最後のチャンクの値）を付けます。ガードレール・コールバック・ログはクライアントの形式で動きます。上流のエラーはステータスとメッセージをクライアントの形式で返します（変換しない呼び出しでは、上流のエラー応答をステータス・ヘッダ・ボディともそのまま返します）。OpenAI 形式（Responses API・Chat Completions）の `error.type` は、LiteLLM と同じく LiteLLM が上流のエラーから作る例外の型です。429 の `RateLimitError` は `throttling_error`、`InternalServerError` は `internal_server_error` で、変換しない呼び出しでもこの 2 つは上流の型を置き換えます。ほかの例外では、上流が OpenAI か Azure OpenAI なら上流のエラーの型を使います。型がないときと、ほかの上流（Anthropic・Bedrock。例外が上流の型を持たない）では、ステータスで決めます（401 は `authentication_error`、403 は `permission_error`、429 は `rate_limit_error`、ほかの 4xx は `invalid_request_error`、5xx は `internal_server_error`）。変換できないリクエストの 400 は、原因の項目が 1 つに決まるとき OpenAI 形式の `param` にその名前を入れます（LiteLLM は `null`）。変換した呼び出しでは次のものを 400 にします。

- Responses → Anthropic の `previous_response_id`。変換したレスポンスはどこにも保存されないので、`/v1/responses/{id}` への操作も 404 です。
- Messages → OpenAI の `stop_sequences`。Responses API に対応するものがないためです（LiteLLM はこの場合 Chat Completions に回します）。
- OpenAI モデルへの `/v1/messages/count_tokens`。

変換した呼び出しのログは、LiteLLM と同じ内容で残します。`messages` はクライアントが送ったもの（Messages API の `system` は含めません）、`model_parameters` は変換後のパラメーターです。Responses API に変換した呼び出しでは上流に送ったパラメーター、Chat Completions の形を経由する呼び出し（Anthropic・Bedrock Converse・Azure の Chat Completions への変換）では、上流の形式にする前の Chat Completions のパラメーター（`max_tokens`・`response_format`・`reasoning_effort` など）になります。`drop_params` で外したパラメーターも、後者では LiteLLM と同じく残ります。

## メッセージのスレッド（`thread` と `diagnostics`）

Anthropic は上流のキーごとにメッセージを覚えるため、そのままでは、同じデプロイメントを使う別の仮想キーのスレッドを続けられます。meteor-llm は LiteLLM の `MessageThreadOwnership` と同じく、メッセージの持ち主を覚えて防ぎます（`pkg/domain/threads`）。

- `thread` か `diagnostics` のある Messages API の呼び出し（`extra_body` の中でも同じ）が返したメッセージ ID を、呼び出したキーのものとして 1 時間覚えます。先に覚えた持ち主が優先です。キーのない呼び出しは、エンドユーザー（`x-litellm-customer-id`・`x-litellm-end-user-id` ヘッダ、`user`、`litellm_metadata.user`、`metadata.user_id`、`safety_identifier`）で見分けます。master key はいくつあっても同じ持ち主です。
- `thread: {"type": "continue", "previous_message_id": ...}` が自分のものでない（または誰のものか分からない）メッセージなら 404（`error.details.error_code: thread_not_found`）、`diagnostics.previous_message_id` が他人のものなら 403 です。誰のものか分からないメッセージとの比較は、`previous_message_id` を `null` にして送ります。
- この確認は、モデルの API によらず Messages・Responses・Chat Completions・System One と `/v1/responses/{id}` の操作のすべてで、ガードレールの後、モデル名の確認と応答キャッシュの前にします。LiteLLM は `count_tokens` ではこの確認をしませんが、meteor-llm はします。他人のスレッドの長さ（トークン数）が分かってしまうためです。
- スレッドを続ける呼び出しには、続けるメッセージを作ったときの `anthropic-beta` を足します。このとき LiteLLM と同じく、デプロイメントの `extra_headers` は送りません。
- 持ち主はプロセスごとに 2 万件まで覚えます。`litellm_settings.cache` の Redis か、環境変数 `REDIS_URL`・`REDIS_HOST` の Redis があれば、そこで共有します（LiteLLM のプロセスとも共有できます）。`router_settings` の `redis_*` は使いません。プロセスが複数あるのに Redis がないと、別のプロセスが始めたスレッドは 404 になります。Redis が読めないときも 404 です。

スレッドを持たないプロバイダー（Bedrock・Azure・OpenAI）では、Messages API の新しい `thread` は 400（`thread_unsupported_request`、`drop_params` で外せます）、続きの `thread` は 404 です。

## 対応しないパラメータ（`drop_params`）

上流の API やモデルに対応するものがないパラメータ（Messages → OpenAI の `top_k`、Responses → Anthropic の `text.verbosity`、サンプリングを廃止したモデルの `temperature` など）は、既定では 400 にします。`drop_params` を有効にすると、LiteLLM と同じくそれらを外して送ります（強制の `tool_choice` に応じられないモデルでは `auto` に下げます）。有効になるのは次のどれかです（上が優先）。

1. `litellm_settings.drop_params: true`、または環境変数 `LITELLM_DROP_PARAMS=true`。すべての呼び出しで外します。
2. リクエストの `drop_params`（`true` / `false`）。上流には送りません。
3. Claude Code（User-Agent が `claude-cli/` / `claude-code/`）、Codex（`codex_cli_rs/` など）、GitHub Copilot Chat（`GitHubCopilotChat/`）からの呼び出し。これらは自分の API のパラメータを付けてくるため、既定で外します。`litellm_settings.drop_params: false` と書くとこの既定はなくなります。
4. デプロイメントの `litellm_params.drop_params`。

`drop_params` を有効にしても、続きを要求する `thread`（`type: continue`）は会話が失われるので 404、Messages → OpenAI の `stop_sequences` は外すと応答が変わる（LiteLLM は Chat Completions に回して効かせる）ので 400 のままです。

### OpenAI・Azure の Responses API のパラメータ

Responses API に送る呼び出し（Messages API から変換したものも）は、LiteLLM の `map_openai_params_for_deployment` と同じく、モデルが受け付ける形にそろえてから送り、ログの `model_parameters` にも同じものを残します。モデルが何を受け付けるかは、同梱のコストマップ（`fallback_generalizations` の規則を含む）に、デプロイメントの `model_info` を重ねて判断します。「400」は `UnsupportedParamsError` で、`drop_params` が有効なら外して送ります。

- **`reasoning.effort`（OpenAI）**: 推論すると分かっていないモデルでは 400 です（外すときは `reasoning` ごと）。コストマップにないモデルで使うには、`model_info` に `supports_reasoning: true` を書きます。LiteLLM と同じく、同じモデルのほかのデプロイメントにも効きます。
- **GPT-5 以降のモデル**（Azure では `gpt5_series/` も）: コストマップで無効になっている `reasoning.effort` は 400 です（外すのは `effort` だけ）。1 以外の `temperature` と `top_p` は、推論しないとき（`effort: none`、または既定が `none` のモデルで `effort` なし）を除いて 400 です。
- **o シリーズの `temperature`**: OpenAI ではそのまま送り（`drop_params` なら外す）、Azure では 400 です。
- **`context_management`（Azure）**: 400 です。LiteLLM と同じく、`drop_params` では外さずに送ります。
- **`max_output_tokens`**: 1〜15 は、OpenAI の下限の 16 にします。
- **`model_info.reasoning_effort_levels`**: デプロイメントが受け付ける強さの一覧です。一覧にない強さは、近い強いほうに丸めます。`reasoning_effort_rounding: down`（`model_info` か `litellm_settings`）なら弱いほうです。`default` は送りません。 OpenAI・Azure の Chat Completions API に送る呼び出し（Messages API から変換した Azure への呼び出しも）でも、`reasoning_effort` と `output_config.effort` を同じように丸めます。`reasoning_effort` がなければ `thinking` の予算から強さを決め、`thinking` は送りません。一覧を書いたデプロイメントには、モデルが推論しなくても `reasoning_effort` を送ります。ログの `model_parameters` には丸めた後の値を残します。 Bedrock の Converse に送る呼び出しと、Responses API から Anthropic に送る呼び出しでも同じです。ただし `thinking` を読むモデルには `thinking` も送り、強さを指定していなければ `thinking` をモデルの受け付ける形に直して送ります。
- **Messages API の推論の強さ（OpenAI）**: `thinking` と `output_config.effort` を `reasoning.effort` に直すとき、モデルが受け付ける強さに下げます（`max` → `xhigh` → `high`、`minimal` → `low`）。`thinking` の予算と `output_config.effort` を両方書いたときは、弱いほうを使います。`thinking: adaptive` だけなら `medium` です。`thinking` を書かずに `output_config.effort` だけを書いた場合は、モデルが既定で推論するときだけ送ります（`gpt-5.1` のように既定で推論しないモデルと、推論しないモデルには送りません）。`thinking: disabled` は、推論を止められないモデルでは一番弱い強さにします。`drop_params` を有効にすると、モデルが受け付けないとコストマップで分かる強さは外します。モデルが受け付ける強さは、コストマップと `model_info`（`base_model` も）から決めます。どちらもなければ、リクエストの `reasoning` か `reasoning_effort` を送ります。
- **`allowed_openai_params`**: リクエストに書いた名前のパラメータは、モデルが受け付けなくても 400 にせず、`drop_params` でも外さずに、そのまま送ります。書き方は名前の配列・文字列（単語に分けます）・オブジェクト（キーを使います）です。OpenAI・Azure の Chat Completions API に送る呼び出しにも効きます。LiteLLM と同じく、Azure の Chat Completions API（o シリーズ以外）に `thinking`・`context_management`・`include_server_side_tool_invocations` を許可すると、上流へ送らずに 500 にします。 Bedrock の Converse に送る呼び出しと、Responses API から Anthropic に送る呼び出しでは、対応する項目に変換したうえで、元の名前のままでも送ります（Converse では `additionalModelRequestFields` に入ります）。`max_tool_calls` のような、変換できない Responses API の項目も、許可すれば 400 にせずに送ります。デプロイメントの `litellm_params.allowed_openai_params` にも書けます。リクエストに `allowed_openai_params` があれば（`null` でも）、リクエストのほうを使います。

`extra_body` の項目は、この処理を通さずに送り、ログにも残しません（次の節）。

## `extra_body`

Responses API の `extra_body` の項目は、LiteLLM と同じく、上流へのリクエストに最後に重ねます。ただし次の項目は重ねません。

- OpenAI・Azure OpenAI: `model` と `stream`（書いても無視します）。キーが使えるモデルかどうかは、リクエストの `model` だけで確かめているためです。LiteLLM はそのまま送ります。オブジェクトでない `extra_body` は、LiteLLM と同じく、上流へ送らずに失敗（`APIConnectionError`、ログでは 500）にします。クライアントに返すステータスも LiteLLM と同じで、ストリームでない Responses API の呼び出しは 400、ほかは 500 です。Responses API に変換して送る Messages API の呼び出しも同じです。空の値（`""`・`[]`・`0`・`false`）は、書いていないものとして扱います。
- Anthropic: `model`・`messages`・`system`・`tools`・`stream`。LiteLLM と同じく 400 にします。リクエストの上限を超える `max_tokens` と、オブジェクトでない `extra_body` も 400 です。`drop_params` を有効にすると、これらの項目を外し、`max_tokens` はリクエストの上限まで下げて送ります（オブジェクトでない `extra_body` は 400 のままです）。

## レスポンス ID

レスポンス ID は LiteLLM と同じ形式（`resp_` + base64 のデプロイメント情報）に書き換えるので、`/v1/responses/{id}` は元のデプロイメントへ届きます。`previous_response_id` は、元のデプロイメントが要求されたモデルグループにあればそこへ送り、なければ要求されたグループのデプロイメントへ送ります。LiteLLM では `router_settings.optional_pre_call_checks` に `responses_api_deployment_check` を書いたときの動きで、meteor-llm は常にこうします（LiteLLM の既定はグループ内でランダムに選ぶため、前のレスポンスを持たないデプロイメントに当たることがあります）。
