# API 形式の相互変換

どちらの API からもすべてのデプロイメントを呼べます。形式が違うときは LiteLLM と同じく変換します。

## 変換の向き

- Messages API（`/v1/messages`）で `openai/...` を呼ぶと、OpenAI Responses API に変換して送ります（LiteLLM の `LiteLLMMessagesToResponsesAPIHandler`）。`pkg/domain/translate/messagesbridge`。
- Responses API（`/v1/responses`）で `anthropic/...` を呼ぶと、Chat Completions 形式を経由して Anthropic Messages API に変換します（LiteLLM の Responses → Chat Completions ブリッジと Anthropic の変換）。`pkg/domain/translate/responsesbridge`。

Anthropic に変換したリクエストが beta 機能（構造化出力の `output_format`、web fetch・memory ツールなど）を使うときは、LiteLLM と同じく必要な `anthropic-beta` を付けます。

## ストリーミングとエラー

ストリーミングもイベントごとに変換します。ガードレール・コールバック・ログはクライアントの形式で動きます。上流のエラーはステータスとメッセージをクライアントの形式で返します（変換しない呼び出しでは、上流のエラー応答をステータス・ヘッダ・ボディともそのまま返します）。変換できないリクエストの 400 は、原因の項目が 1 つに決まるとき OpenAI 形式の `param` にその名前を入れます（LiteLLM は `null`）。変換した呼び出しでは次のものを 400 にします。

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
