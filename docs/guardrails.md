# ガードレール

## 実行のタイミングとブロック

`guardrails` の各エントリは LiteLLM と同じ書き方です。`mode` は必須で、`pre_call` / `during_call` / `post_call` / `logging_only`（リストで複数可）。`default_on: true` なら常に、そうでなければリクエストボディの `guardrails` に名前があるときだけ実行します（ボディに無ければ `metadata.guardrails` と `litellm_metadata.guardrails` を合わせて見ます）。ブロックされたリクエストは 400、`post_call` でマスクされた応答は書き換えて返します。ストリーミングでは `post_call` ガードレールがある場合に応答を保留して検査します（ブロックのみ、マスクはしません）。途中で切れたストリーム（最後のイベントが来ないもの、上流のエラーで終わったもの）も、届いた分を検査します。フォールバック先が続きを書いたストリームは、クライアントに届くテキスト全体（切れる前の分を含む）を検査します。クライアントが切断したときは上流のストリームを最後まで読んでコストを集計し（[コスト集計と上限](cost.md#クライアントが途中で切断したとき)）、そのデプロイメントの失敗には数えません。

ガードレールが `disable_exception_on_block` で返すブロック（LiteLLM の ModifyResponseException）は、`pre_call` でも `during_call` でも 200 の応答として返します。このとき LiteLLM と同じく failure フック（`async_post_call_failure_hook`）を呼びます（フックが返すエラーでは応答を変えません）。LiteLLM はこの応答をどのコールバックにも記録しませんが、meteor-llm は成功として記録します（`status_fields.guardrail_status` が `guardrail_intervened` になります）。ブロックを監査ログから落とさないためです。

Responses API と Chat Completions のリクエストに `system` を書くと、LiteLLM と同じく変換先のプロバイダにそのまま渡します（Anthropic ではシステムプロンプトになります）。LiteLLM のガードレールはこの `system` を検査しませんが、meteor-llm は `instructions` や `messages` と同じように検査し、伏せ字にした結果を送ります。ログに残すのも伏せ字にした後のものです。 `context_management` の圧縮の指示（`instructions`）も、どの API のリクエストでも検査します（LiteLLM は検査しません）。

次の項目の文章も、どの API のリクエストでも検査し、伏せ字を書き戻します。プロバイダに送るとモデルに届くためです。LiteLLM は検査しません。

- `prediction`（予測した出力）
- 答えの形式のスキーマ（`response_format`、`text.format`、`output_format`、`output_config.format`）: `description`、`title`、`$comment`、`const`、`default`、`enum`、`examples` の値。型や項目名などは、英数字と記号だけの短い名前なら検査しません。項目名を伏せ字にすると、モデルの答えの項目名も変わります
- `web_search_options`（場所など）と、Messages API の `compaction` の `instructions`
- Responses API の `instructions` にメッセージのリストで書いた文章
- meteor-llm が知らない項目（プロバイダにそのまま渡します）。`api_key` や `*_token` のように名前が認証情報を表すものは、ガードレールに渡しません
- メッセージの `name`（短い英数字の名前は除きます）

次の項目は送りますが、検査しません。

- 識別子や設定で、モデルが読む文章ではないもの: `user`、`safety_identifier`、`prompt_cache_key`、`metadata`、`stop`、`logit_bias`、`service_tier`、`conversation`、`container`、`tool_choice` など
- ツールの定義（`tools`、`functions`、`mcp_servers`）

## ログ

ログ（StandardLoggingPayload の `guardrail_information`）には、LiteLLM と同じくガードレールに渡したテキストを載せません。ガードレールの応答も、一致した文字列（`match` / `regex`）を `[REDACTED]` にしてから載せます。

## Bedrock Guardrails

Bedrock（`guardrail: bedrock`）は AWS SDK v2 を使い、`guardrailIdentifier` / `guardrailVersion`、`aws_region_name`、`aws_access_key_id` / `aws_secret_access_key` / `aws_session_token`、`aws_profile_name`、`aws_role_name`、`aws_bedrock_runtime_endpoint`、`api_key`（Bedrock API キー）などを受け付けます。

- リクエストの画像は、テキストより先に Bedrock で検査します（20 枚ずつ）。Bedrock が検査できないもの（URL やファイル ID で渡した画像、PNG / JPEG でないもの、4 MB や 8000 px を超えるもの、`input_file` / `input_audio` などのファイルや音声、テキストでない `document`）が含まれるリクエストは、検査しないまま通さずにブロックします。`skip_unscannable_attachments: true` で、それらを検査せずに通せます。テキストの `document` は中身をテキストとして検査します（マスクも書き戻します）。
- `/guardrails/apply_guardrail` の `images`（base64 の PNG / JPEG の data URL）も検査します。画像を検査できないガードレールや、Bedrock が画像を評価しなかった場合（Image モダリティを有効にしたコンテンツフィルタが無いとき）は 422 にします。
