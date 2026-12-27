# ガードレール

## 実行のタイミングとブロック

`guardrails` の各エントリは LiteLLM と同じ書き方です。`mode` は必須で、`pre_call` / `during_call` / `post_call` / `logging_only`（リストで複数可）。`default_on: true` なら常に、そうでなければリクエストボディの `guardrails` に名前があるときだけ実行します（ボディに無ければ `metadata.guardrails` と `litellm_metadata.guardrails` を合わせて見ます）。ブロックされたリクエストは 400、`post_call` でマスクされた応答は書き換えて返します。ストリーミングでは `post_call` ガードレールがある場合に応答を保留して検査し、マスクは API ごとに次のとおり書き込みます。途中で切れたストリーム（最後のイベントが来ないもの、上流のエラーで終わったもの）も、届いた分を検査します。フォールバック先が続きを書いたストリームは、クライアントに届くテキスト全体（切れる前の分を含む）を検査します。クライアントが切断したときは上流のストリームを最後まで読んでコストを集計し（[コスト集計と上限](cost.md#クライアントが途中で切断したとき)）、そのデプロイメントの失敗には数えません。

ストリームのマスク（LiteLLM と同じ）:

- **Chat Completions**: マスク後の応答を 1 つのチャンクにまとめて返します。
- **Messages API**: `mask_response_content: true` のときだけマスクし、応答をストリームに組み立て直して返します。設定しなければマスクしません（ブロックはします）。
- **Responses API**: 最後のイベント（`response.completed` など）はいつもマスクします。その前のイベント（`response.output_text.delta` など）は `mask_response_content: true` のときだけマスクするので、設定しなければ元の文章がクライアントに届きます。

ガードレールが `disable_exception_on_block` で返すブロック（LiteLLM の ModifyResponseException）は、`pre_call` でも `during_call` でも 200 の応答として返します。このとき LiteLLM と同じく failure フック（`async_post_call_failure_hook`）を呼びます（フックが返すエラーでは応答を変えません）。LiteLLM はこの応答をどのコールバックにも記録しませんが、meteor-llm は成功として記録します（`status_fields.guardrail_status` が `guardrail_intervened` になります）。ブロックを監査ログから落とさないためです。

Responses API で Claude の思考（`encrypted_content` の thinking ブロック）を伏せ字にしたときは、そのブロックの署名を空にします。署名は元の文章のものなので、伏せ字のブロックを次のリクエストで送り返すと Anthropic が断るためです。meteor-llm は署名のないブロックを Anthropic に送りません。ツールの結果を返して同じターンを続けるときは、思考トークンの予算を指定するモデルに限り、そのリクエストの思考を切って送ります（ブロックなしでは断られるため）。

応答の文章を伏せ字にしたときは、その横の `logprobs` を消します（元のトークンが書かれているため）。
Responses API のストリームが途中で切れてフォールバック先が続けたときは、それまでに届いた文章・思考・refusal も検査し、伏せ字にするものだけをその場で書き換えます。

## ログ

ログ（StandardLoggingPayload の `guardrail_information`）には、LiteLLM と同じくガードレールに渡したテキストを載せません。ガードレールの応答も、一致した文字列（`match` / `regex`）を `[REDACTED]` にしてから載せます。

## Bedrock Guardrails

Bedrock（`guardrail: bedrock`）は AWS SDK v2 を使い、`guardrailIdentifier` / `guardrailVersion`、`aws_region_name`、`aws_access_key_id` / `aws_secret_access_key` / `aws_session_token`、`aws_profile_name`、`aws_role_name`、`aws_bedrock_runtime_endpoint`、`api_key`（Bedrock API キー）などを受け付けます。

- リクエストの画像は、テキストより先に Bedrock で検査します（20 枚ずつ）。Bedrock が検査できないもの（URL やファイル ID で渡した画像、PNG / JPEG でないもの、4 MB や 8000 px を超えるもの、`input_file` / `input_audio` などのファイルや音声、テキストでない `document`）が含まれるリクエストは、検査しないまま通さずにブロックします。`skip_unscannable_attachments: true` で、それらを検査せずに通せます。テキストの `document` は中身をテキストとして検査します（マスクも書き戻します）。
- `/guardrails/apply_guardrail` の `images`（base64 の PNG / JPEG の data URL）も検査します。画像を検査できないガードレールや、Bedrock が画像を評価しなかった場合（Image モダリティを有効にしたコンテンツフィルタが無いとき）は 422 にします。
