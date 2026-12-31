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
- `messages` のない呼び出しは上流に送らず 400（`ProxyMissingRequiredParamError`）にします。OpenAI・Azure のエラーは、LiteLLM の proxy と同じくステータスを `code` に、上流の `param` と `code`（`provider_specific_fields`）を付けた OpenAI のエラーで返します。

まだ対応していないもの: Anthropic（`anthropic/...`）のデプロイメントと Bedrock の `invoke/` 経路への Chat Completions は 400 です。OpenAI で LiteLLM が Responses API に回すモデル（コストマップで `mode: responses` の `o1-pro`・`gpt-5-pro`・codex 系、関数ツールと推論を併用する gpt-5.4 以降など）も、meteor-llm は Chat Completions に送ります。そのほかの違いは `pkg/domain/translate/openaichat` のパッケージ文書にあります。

Anthropic に変換したリクエストが beta 機能（構造化出力の `output_format`、web fetch・memory ツールなど）を使うときは、LiteLLM と同じく必要な `anthropic-beta` を付けます。

## ストリーミングとエラー

ストリーミングもイベントごとに変換します。Chat Completions を経由する Responses API のストリーム（Anthropic・Bedrock Converse）では、LiteLLM と同じく最後の `response.completed` に、ストリームのチャンクが持っていた `provider_specific_fields`（thinking のブロックや Web 検索の結果、Converse のガードレールの `trace` など。キーごとに最後のチャンクの値）を付けます。ガードレール・コールバック・ログはクライアントの形式で動きます。上流のエラーはステータスとメッセージをクライアントの形式で返します（変換しない呼び出しでは、上流のエラー応答をステータス・ヘッダ・ボディともそのまま返します）。OpenAI 形式（Responses API・Chat Completions）の `error.type` は、LiteLLM と同じく LiteLLM が上流のエラーから作る例外の型です。429 の `RateLimitError` は `throttling_error`、`InternalServerError` は `internal_server_error` で、変換しない呼び出しでもこの 2 つは上流の型を置き換えます。ほかの例外では、上流が OpenAI か Azure OpenAI なら上流のエラーの型を使います。型がないときと、ほかの上流（Anthropic・Bedrock。例外が上流の型を持たない）では、ステータスで決めます（401 は `authentication_error`、403 は `permission_error`、429 は `rate_limit_error`、ほかの 4xx は `invalid_request_error`、5xx は `internal_server_error`）。変換できないリクエストの 400 は、原因の項目が 1 つに決まるとき OpenAI 形式の `param` にその名前を入れます（LiteLLM は `null`）。変換した呼び出しでは次のものを 400 にします。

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

レスポンス ID には、作ったデプロイメントと持ち主を入れ、LiteLLM と同じ形式で暗号化して返します。`/v1/responses/{id}` は元のデプロイメントへ届きます。`previous_response_id` は、LiteLLM と同じく `router_settings.optional_pre_call_checks` に `responses_api_deployment_check` を書いたとき（グループごとには `router_settings.model_group_affinity_config`）だけ、元のデプロイメントへ送ります。元のデプロイメントが要求されたモデルグループにないときや、クールダウン中のときは、グループのほかのデプロイメントへ送ります。チェックがないときは、ほかの呼び出しと同じようにグループの中から選びます（前のレスポンスを持たないデプロイメントに当たることがあります）。どちらの場合も、上流には元のレスポンス ID に戻して送ります。`optional_pre_call_checks` のほかのチェックは読まず、起動時に警告します。

### 持ち主の確認

保存されたレスポンスを使えるのは、その持ち主だけです（LiteLLM の `ResponsesIDSecurity`）。取得・削除・キャンセル・入力項目の一覧・`previous_response_id` での継続・`prompt_cache_options.comparison_response_id` での比較のどれも、他人の ID なら上流へ送らずに 403 を返します。

| 作ったキー | 使えるキー |
| --- | --- |
| `user_id` だけがある | 同じ `user_id` のキー |
| `user_id` と `team_id` がある | 両方が同じキー |
| `team_id` だけがある | 同じ `team_id` のキー（`user_id` は問わない） |
| どちらもない | そのキーだけ |

- master key はすべてのレスポンスを使えます。
- ID は返すたびに暗号化し直すので、同じレスポンスでも呼び出しごとに違う文字列になります。ただし、レスポンスを取得・キャンセル・削除した応答には、送られてきた ID をそのまま返します。1 つのストリームの中では同じ ID です。ログには、呼び出したキーのために暗号化した ID を残します。
- このプロキシが暗号化していない ID（プロバイダの ID、改ざんした ID、この機能がなかった版の meteor-llm が返した ID）は、持ち主が分からないので、master key 以外には 403 を返します。
- 暗号化には環境変数 `LITELLM_SALT_KEY`、なければ `master_key` を使います。同じ鍵とデプロイメントの ID を使う LiteLLM とは、互いの ID を読めます。鍵を変えると、それまでの ID は使えなくなります。`master_key` を複数書いたときは、先頭の鍵で暗号化し、どの鍵の ID も読みます。先頭に新しい鍵を足せば、古い ID を使えるまま鍵を替えられます。
- `LITELLM_SALT_KEY` も `master_key` もないとき（ローカルでの開発用の設定）は、暗号化も確認もしません。
- `LITELLM_SALT_KEY` だけがあって `master_key` がないときは、LiteLLM と同じく確認します。呼び出しは master key の扱いにならないので、キーを付けて作ったレスポンスはそのキーだけが使え、キーを付けずに作ったレスポンスは持ち主がないので誰も使えません（403）。
- `/`・`\`・`?`・`#`・`%`・制御文字を含む ID と、`.`・`..` は、プロバイダの別の API に届くことがあるので、送らずに 400 を返します。LiteLLM は符号化して送り、`.`・`..` だけを断ります。

`general_settings` の設定（どれも LiteLLM と同じ名前）:

| 設定 | 既定 | 内容 |
| --- | --- | --- |
| `disable_responses_id_security` | `false` | `true` で ID を暗号化せず、持ち主も確かめません。**どのキーでも他人のレスポンスを読み、消せるようになります** |
| `allow_unmanaged_response_ids` | `false` | `true` で、このプロキシが暗号化していない ID（と、記録がない[項目](#前の応答の発言などを-id-で指定する)・[コンテナ](#コンテナと呼び出しが作ったファイルの-id)）を誰にでも許します。**プロバイダの ID を知っていれば他人のレスポンスも使えます**。暗号化した ID の持ち主は確かめます |
| `encryption_algorithm` | `xsalsa20-poly1305` | 新しい ID の暗号方式。`aes-256-gcm` も使えます。どちらの ID も読めます |

LiteLLM との違い:

- LiteLLM は、復号できない ID をそのままの文字列として読むので、持ち主を自分にした平文の ID を書けば他人のレスポンスに届きます。meteor-llm は復号できた ID の持ち主だけを信じ、それ以外は暗号化していない ID として扱います。
- `LITELLM_SALT_KEY` が空のとき、LiteLLM は空の鍵で暗号化します。meteor-llm は起動時に警告し、`master_key` を使います。
- 文字列の `"false"` を、LiteLLM は有効と読みます。meteor-llm は無効と読みます。
- `user_id`・`team_id` に `;`・`user_id:`・`team_id:` のどれかが入っていると（例: `red;west`）、LiteLLM は途中で切って読むので、本人が使えず、別の人（`red`）が使えることがあります。meteor-llm は本人だけに許します。このような `user_id`・`team_id` と、`key:` で始まる `user_id` のキーが作ったレスポンスの ID は、署名の鍵から作った meteor-llm だけの鍵で暗号化するので、LiteLLM では使えません。
- `extra_body` の中の `previous_response_id` と、リクエストの `fallbacks` などが上書きする `previous_response_id`・`prompt_cache_options` を、LiteLLM は確かめずにプロバイダへ送ります。meteor-llm は本文の `previous_response_id` と同じように確かめます。`extra_body` の中の `conversation` は持ち主が分からないので、暗号化していない ID と同じ扱いです。`extra_body` の中の `extra_body` は送りません。

### 前の応答の発言などを ID で指定する

Responses API の `input` には、保存されたレスポンスの発言・推論・生成した画像などを、中身を書かずに ID だけで指定できます。meteor-llm は、その ID を返した相手だけに許します。持ち主の決め方と比べ方は上の表と同じで、master key はすべて使えます。

`input` の項目に付いた ID はすべて調べます（`extra_body` と、リクエストの `fallbacks` などが上書きする `input` の中も）。次の項目は中身を ID だけで指定するので、他人に返した記録がある ID も、記録がない ID も 403 です。

- `type` が `item_reference` のもの。`type` がないか `null` で、`id` だけのもの。
- 中身がなく `id` だけのもの。OpenAI は `{"type": "image_generation_call", "id": "ig_..."}` だけで元の画像を使います。
- `encrypted_content` がない `reasoning`。要約（`summary`）だけでは、OpenAI が保存した推論を使います。

中身を付けて送り返す発言・推論・ツール呼び出しは、記録がない ID でも使えます。他人に返した記録しかない ID は、項目から消して送るので、プロバイダは保存した中身を探せません。ID が必須の種類（`mcp_call`・`code_interpreter_call`・`file_search_call`・`web_search_call`・`image_generation_call` など）では、消す代わりに meteor-llm が作った ID に替えます。ユーザーやチームが変わったキー、作り直したキー（`user_id` なし）でも、中身の付いた履歴をそのまま送り返して会話を続けられます。`encrypted_content` などの中身はそのまま送ります。

MCP の承認（`mcp_approval_response`）は、同じ `input` に承認の依頼（`mcp_approval_request`）があれば送ります。依頼の ID が他人の記録にあるときは、両方の ID を meteor-llm が作った同じ ID に替えます。依頼がなければ、依頼を ID だけで指定することになるので、他人の記録にある ID も、記録がない ID も 403 です。

- 仮想キーの DB（`database_url`）の表 `response_items` に、返した項目の記録を残します。残すのは、署名の鍵から作った鍵による ID のハッシュ（HMAC-SHA256）、持ち主（`user_id` かキーのハッシュ、と `team_id`）、時刻だけです。ID も本文も残しません。
- `POST /v1/messages` を OpenAI・Azure のデプロイメントに送るときも、変換した `input` を同じように確かめます（MCP の呼び出し `mcp_tool_use` の ID が項目の ID になります）。応答の `mcp_tool_use` の ID も記録します。
- 記録するのは OpenAI・Azure の Responses API のデプロイメントの応答（ストリームも）、レスポンスの取得とキャンセル、キャッシュから返した応答です。応答ごとに 1 回、クライアントが応答を受け取り終わる前に書きます。`store: false` の応答は、送り返すと中身を ID だけで指定することになるものだけを記録します。
- `GET /v1/responses/{id}/input_items` が返す項目は記録しません。クライアントが好きな ID を付けて送った項目も含まれるので、記録すると他人の ID を自分のものにできてしまいます。
- `allow_unmanaged_response_ids: true` で、記録がない ID も許せますが、他人の記録がある ID は許しません。`disable_responses_id_security: true` では、記録も確認もしません。
- 記録は 30 日で使えなくなり、1 時間ごとに消します。この機能がなかった版の meteor-llm や LiteLLM が返した項目、30 日より前の項目は、中身を付けて送ってください。
- 記録に失敗しても応答は返し、エラーをログに残します。その項目はあとで 403 になります。持ち主を調べられないとき（DB の停止など）は、ID の付いた項目を含むリクエストに 503 を返し、プロバイダには送りません。
- ほかの API のデプロイメント（Anthropic など）は項目を保存しないので、確かめません。
- LiteLLM は、これらの ID を確かめずにプロバイダへ送ります。

### コンテナと、呼び出しが作ったファイルの ID

OpenAI・Azure の `code_interpreter`・`shell` と、Anthropic のコード実行は、プロバイダのコンテナの中で動きます。プロバイダは ID だけでコンテナを選び、プロキシのどのキーの呼び出しかを知りません。コンテナには前の呼び出しのファイルが残っているので、meteor-llm は、その ID を応答で受け取った相手だけに許します。持ち主の決め方と比べ方は上の表と同じで、master key はすべて使えます。

| リクエストの中の ID | 自分の記録がある | 他人の記録がある | 記録がない |
| --- | --- | --- | --- |
| 使うコンテナ（`tools[].container`、`tools[].environment.container_id`、Messages API の `container`・`container.id`） | 送る | 403 | 403 |
| `input` の中の過去の呼び出しのコンテナ（`code_interpreter_call.container_id`、`shell_call.environment.container_id`） | 送る | 別の ID に替えて送る | 別の ID に替えて送る |
| Anthropic のコード実行が作ったファイル（`source.file_id`、`container_upload.file_id`、`input_file.file_id` など） | 送る | 403 | 送る |

- `extra_body` の中と、リクエストの `fallbacks` などが上書きする値も同じように調べます。すべての API の呼び出し（トークン数を数える `POST /v1/messages/count_tokens` も）が対象です。`POST /v1/systemone` だけは、`state` も `questions` もクライアントのデータでしかないので調べません。
- 運用者が `router_settings.fallbacks` などや、オートルーターの `tiers` の `litellm_params` に書いたコンテナは調べません。その呼び出しをした人の記録にもしません。そこに書いた `previous_response_id` を続けた呼び出しのコンテナも記録しません。
- 過去の呼び出しのコンテナは、OpenAI が次の `container: {"type": "auto"}` で使い回すことがあります。替えた ID は meteor-llm が作ったもので、プロバイダには該当するコンテナがありません。キーを作り直しても、履歴を送り返して会話を続けられます。
- 応答の `code_interpreter_call`・`shell_call`・引用（`container_file_citation`）のコンテナと、Messages API の `container`、コード実行の結果にあるファイルを、応答の項目と同じ表 `response_items` に同じ形（ID のハッシュ、持ち主、時刻）で記録します。書き込みは、項目の分と合わせて応答ごとに 1 回です。応答の `tools` がそのまま返す ID と、記録がないままリクエストが指定した ID は記録しません。
- 応答の取得（`GET`）とキャンセルでは、応答の `tools` が ID で指すコンテナを記録しません。記録するのは、プロバイダが選んだコンテナ（`{"type": "auto"}`・`{"type": "container_auto"}`）か、バックグラウンドの応答のコンテナだけです。応答の項目もコンテナも、読んだ人ではなく、その応答を作った人のものとして記録します（チームの別の人や管理者が先に読んでも同じです）。作った人が分からない応答（暗号化していない ID）からは何も記録しません。
- 呼び出した人のものか分からないもの（記録のないコンテナや項目、暗号化していない応答の ID、`conversation`）を指定した呼び出しでは、プロバイダが他人のコンテナを `auto` で使い回すことがあります。指定できるのは `allow_unmanaged_response_ids: true` のときと管理者だけです。このとき、記録のないコンテナを呼び出した人のものとして記録しません。応答に返す ID（暗号化した中身）にもそのことを書くので、その応答の取得や、そこから続けた応答でも同じです。署名の鍵がない相手には見えません。同じ鍵の LiteLLM はこの印を読み飛ばし、同じように持ち主を確かめます。コンテナを作った人の記録は、これに影響されません。
- コンテナの記録は 30 日で使えなくなります。ファイルは消すまでプロバイダに残るので、その記録は消しません。
- 記録がないファイル（プロバイダに直接アップロードしたものなど）はそのまま送ります。`general_settings.file_deny_by_default` で断れます（[使えるファイル](virtual-keys.md#使えるファイル)）。
- 応答キャッシュは、自分が使えないコンテナや他人のファイルの ID が入った応答を返しません。その呼び出しはプロバイダに送り、自分のコンテナで動いた応答を返します。
- 引用、ツールの引数、`metadata`、`client_metadata`、JSON Schema の中の文字列は、プロバイダがコンテナやファイルとして使わないので調べません。履歴（`messages`）の中のコード実行の結果に書かれた、作ったファイルの ID も同じです。
- `allow_unmanaged_response_ids: true` で、記録がないコンテナも許せますが、他人の記録があるものは許しません。`disable_responses_id_security: true` では、記録も確認もしません。
- プロキシの外で作ったコンテナと、この機能がなかった版が返したコンテナは記録がないので 403 です。
- 持ち主を調べられないとき（DB の停止など）は、コンテナかファイルの ID を含むリクエストに 503 を返し、プロバイダには送りません。
- LiteLLM は、これらの ID を確かめずにプロバイダへ送ります。
