# ガードレール

## 実行のタイミングとブロック

`guardrails` の各エントリは LiteLLM と同じ書き方です。`mode` は必須で、`pre_call` / `during_call` / `post_call` / `logging_only`（リストで複数可）。`default_on: true` なら常に、そうでなければリクエストボディの `guardrails` に名前があるときだけ実行します（ボディに無ければ `metadata.guardrails` と `litellm_metadata.guardrails` を合わせて見ます）。`logging_only` だけは、`default_on` もリクエストの指定もなくても、成功したすべての呼び出しで実行します（LiteLLM と同じ）。

- **`pre_call`**: プロバイダに送る前に検査し、マスクはリクエストに書き戻します。ブロックは 400 です。
- **`during_call`**: プロバイダの呼び出しと並行して検査します。ブロックするだけで、マスクはしません。
- **`post_call`**: 応答を検査し、マスクした応答は書き換えて返します。
- **`logging_only`**: 成功した呼び出しの内容を、ログを出す前に検査して結果をログに載せます。呼び出しは止めず、内容も変えません。`logging_only_scope`（`input` / `output`、既定は両方）で検査する側を絞れます。リクエストの検査がブロックや失敗で終わると応答は検査しませんが、`logging_only_continue_on_input_failure: true` なら続けて検査します。

検査するのは、LiteLLM と同じく次のテキストです。

- **リクエスト**（[狭める設定](#検査する範囲を狭める設定)があります）: メッセージ、システムプロンプト、`instructions`、ツールの結果、テキストの `document`（`title` と `context` も）、圧縮の要約（`compaction`）。
- **応答**: 本文、`refusal`、Responses API の reasoning の `summary` と `content`、`encrypted_content` や `provider_specific_fields` に入っている thinking、Messages API の Web 検索の検索語・題名・URL と MCP ツールの結果。
- ツールの呼び出し（名前と引数）とツールの説明は、[設定](#ツールの呼び出しと説明を検査する)したときだけ検査します。Messages API の `thinking` ブロックは検査しません。
- 空のテキストも LiteLLM と同じくガードレールに渡します（応答は、すべて空なら検査しません）。

### ガードレールに届かないとき

ガードレール自身が落ちていて判定できない呼び出しは、通さずに 500 で返します。Bedrock が 200 で例外（`ThrottlingException` など）や判定のない応答を返したときも、何も検査できていないので同じです（Responses API のストリームを `post_call` で検査できないときは、200 のストリームの `response.failed`）。ログは LiteLLM と同じです。

- `pre_call` / `during_call` で届かない呼び出しは、StandardLoggingPayload のログに残りません。
- ストリームの応答を `post_call` で検査できなかったときは、クライアントには返していない応答を、成功した呼び出しとして記録します。

### ストリーミング

`post_call` のガードレールがあるときは、応答を最後まで受け取って検査してから返します。

- **Responses API**: マスクは `response.completed` の応答と、途中の delta などすべてのイベントに書き戻します。
- **Messages API**: 本文・Web 検索の検索語と題名と URL・MCP ツールの結果を検査します。マスクしたときは、マスク後の応答をストリームに組み立て直して返します。
- **Chat Completions**: マスクした応答を 1 つのチャンクにまとめて返します。
- **ブロック**: Responses API は 200 のストリームで `response.failed` を 1 つ返します。Chat Completions と Messages API は 400 の `text/event-stream` です。`mask_response_content` を設定した Messages API は、200 のストリームの `error` イベントで返します。
- 途中で失敗したストリームや最後のイベントが来ないストリームは、届いた内容を返さずに失敗だけを返します。

フォールバック先が続きを書いたストリームは、クライアントに届くテキスト全体（切れる前の分を含む）を検査します。クライアントが切断したときは上流のストリームを最後まで読んでコストを集計し（[コスト集計と上限](cost.md#クライアントが途中で切断したとき)）、そのデプロイメントの失敗には数えません。

ガードレールが `disable_exception_on_block` で返すブロック（LiteLLM の ModifyResponseException）は、`pre_call` でも `during_call` でも 200 の応答として返します。このとき LiteLLM と同じく failure フック（`async_post_call_failure_hook`）を呼びます（フックが返すエラーでは応答を変えません）。LiteLLM はこの応答をどのコールバックにも記録しませんが、meteor-llm は成功として記録します（`status_fields.guardrail_status` が `guardrail_intervened` になります）。ブロックを監査ログから落とさないためです。

Responses API で Claude の思考（`encrypted_content` の thinking ブロック）を伏せ字にしたときは、そのブロックの署名を空にします。署名は元の文章のものなので、伏せ字のブロックを次のリクエストで送り返すと Anthropic が断るためです。meteor-llm は署名のないブロックを Anthropic に送りません。ツールの結果を返して同じターンを続けるときは、思考トークンの予算を指定するモデルに限り、そのリクエストの思考を切って送ります（ブロックなしでは断られるため）。

応答の文章を伏せ字にしたときは、その横の `logprobs` を消します（元のトークンが書かれているため）。
Responses API のストリームが途中で切れてフォールバック先が続けたときは、それまでに届いた文章・思考・refusal も検査し、伏せ字にするものだけをその場で書き換えます。

### 応答キャッシュのヒット

ヒットにも `pre_call`・`during_call`・`post_call` のガードレールを実行します（LiteLLM と同じ）。

次の応答はキャッシュに保存しません（LiteLLM はマスクする前の応答を保存します）。保存すると、同じリクエストをガードレールなしで送った呼び出しに元の文章が返るためです。

- `post_call` のガードレールがマスクした応答、ブロックした応答
- `during_call` のガードレールがリクエストをマスクした呼び出しの応答（プロバイダには元の文章が届いているので、応答がそれを繰り返すことがあります）

### ヘッダとコスト

- `x-litellm-applied-guardrails` に、実行したガードレールと、リクエストが名前で指定したガードレールを返します。
- Bedrock が検査に使ったユニット（`usage`）から検査のコストを計算し、呼び出しのコスト（`response_cost`、`x-litellm-response-cost`、内訳の `guardrail_cost`）に足して、仮想キーなどの予算にも集計します。ブロックした呼び出しも、検査の分は集計します。`/guardrails/apply_guardrail` の検査も同じように集計し、予算を超えたキーの呼び出しは検査の前に断ります。

### System One

System One の呼び出しは、LiteLLM と同じく検査しません（[System One](systemone.md#ガードレールとフック)）。`x-litellm-applied-guardrails` には名前が載るので注意してください。

## LiteLLM と意図して変えているところ

- **伏せ字にした文章は、どこでも伏せ字のまま**: LiteLLM は、ガードレールが伏せ字にした元の文章を残すことがあります。meteor-llm は次のどこにも残しません。
  - **ログ**: `messages` と応答には伏せ字にした後の文章を載せます。`logging_only` のガードレールが伏せ字にした文章も同じです。伏せ字にした語がほかの場所（ツールの引数、モデルの考え、`user`・`metadata`・タグ、`User-Agent` などのヘッダ）に出てきたときは、その語を `[REDACTED]` にします。
  - **応答の引用**: `post_call` で応答を伏せ字にしたら、ガードレールが読まない引用（`citations`・`annotations`・検索やツールの結果）の中の同じ語も `[REDACTED]` にします。単語ごとの確率（`logprobs`）は元の文章が分かるため、空にします。モデルの考えは、クライアントには元のまま返します。
  - **ツールの引数**: `post_call` で応答を伏せ字にしたら、同じ応答のツールの引数（関数の `arguments`、Messages の `input`、コード、シェルのコマンド、検索の語など）にある同じ語も `[REDACTED]` にします。語が複数の差分に分かれたストリームでも同じです。引数は JSON のまま返します。項目の名前にある語も伏せ字にしますが、リクエストのツールの定義（`properties`）にある名前は変えません。伏せ字にした名前が重なるときは、2 つ目から番号を付けます（`[REDACTED] 2`）。応答の文章に伏せ字がなければ、引数は変えません。
  - **エラー**: `during_call` では、プロバイダがエラーの中で元の文章を引用することがあります。その語を `[REDACTED]` にしてからクライアントに返し、ログに載せます。
  - **ストリーム**: `mask_response_content` を設定しなくても、途中のイベントまで伏せ字にします（LiteLLM は設定したときだけ）。
  - **応答キャッシュ**: 伏せ字にした応答は保存しません（[応答キャッシュのヒット](#応答キャッシュのヒット)）。

  同じ語は、次の違いがあっても見つけます。

  - 大文字と小文字、全角と半角、濁点やアクセントの付け方（1 文字か、記号を後ろに足すか）
  - 語の間の空白や記号。`John Smith` は `John.Smith`・`John/Smith`・`JohnSmith` も見つけます。漢字やかなの語は、間に空白があってもなくても見つけます。
  - 7 桁以上の数字の区切り方（`+1 555 123 4567` と `1-555-123-4567`）
  - JSON・URL・HTML のエスケープ

  メールアドレスの記号は区切りとみなしません（`a.b@example.com` と `ab@example.com` は別の宛先のため）。8 文字より短い語は、別の単語の一部（`Zoe` と `Zoey`）なら残します。

  クライアントに返す応答とエラーでは、普通の単語まで消さないように、次の点だけ狭くします。ログは広いままです。

  - 1 語で 8 文字より短い語は、大文字と小文字も同じときだけ消します（名前の `Will` を伏せ字にしても、`will` は残します）。
  - 漢字やかな 1 文字の語は、ほかの漢字やかなと並んでいるときは残します。
  - ラテン文字のアクセントの有無は区別します（`José García` を伏せ字にしても、`Jose Garcia` は残します）。
  - ID、種類、`encrypted_content`・`encrypted_index`・`signature`、base64 の `data` は変えません。クライアントが次のリクエストで送り返すためです。

  伏せ字にした結果、同じ名前になった項目には番号を付けます（`[REDACTED]`、`[REDACTED] 2`）。引用の位置（`start_index` など）は、LiteLLM と同じく元の文章のままで、直しません。
- **保存済みプロンプトの変数も検査する**: リクエストの `prompt` の `variables` は、文章・画像・ファイルのどれも `input` と同じように検査します（マスクは書き戻し、検査できないファイルはブロックします）。
- **検査の範囲は LiteLLM より広い**: 途中で切れて続きを書いたストリームの全文のほか、リクエストの中でモデルに届く次の文章も検査し、マスクは書き戻します。
  - **検索や Web ページの結果**: `search_result` の `title`・`source`・`content`、Web 検索と Web ページ取得の結果、Chat Completions の `search_results`、Responses API の `file_search_call` と `web_search_call`
  - **コマンドやツールの出力**: コード実行・シェル・パッチ・コンピュータ操作（`computer_call_output`）・MCP の出力とエラー
  - **ふつうと違う形の `content`**: 文字列のリスト、リストではない 1 つのブロック、文章を取り出せないオブジェクト（JSON の文字列として検査）
  - **そのほか**: アシスタントの `refusal`、Chat Completions の `prediction`、`mcp_approval_response` の `reason`
- **評価されなかった画像は通さない**: Bedrock が画像を評価しなかったリクエストは、`skip_unscannable_attachments: true` を設定していなければブロックします。
- **判定のない応答は失敗にする**: Bedrock が 200 で例外や判定のない応答を返したら、その呼び出しを 500 にします（[ガードレールに届かないとき](#ガードレールに届かないとき)）。

## ログ

ログ（StandardLoggingPayload の `guardrail_information`）には、LiteLLM と同じくガードレールに渡したテキストを載せません。ガードレールの応答も、一致した文字列（`match` / `regex`）と、自動推論のチェックが引用した文章（`naturalLanguage` など）を `[REDACTED]` にしてから載せます。

`/guardrails/apply_guardrail` の呼び出しは、検査した文章と画像を 1 件のユーザーのメッセージとして `messages` に載せます（リクエストに `messages` があればそれを載せます）。伏せ字にしたときは、リクエストの `messages` に元の文章が残っていることがあるため、伏せ字にした後の文章だけを載せます。ブロックした文章は載せず、`[blocked by guardrail]` に置き換えます。

成功した `/guardrails/apply_guardrail` の呼び出しは、`logging_only` のガードレールも検査します。LiteLLM と同じく、ログに載せるリクエストと応答をそれぞれ JSON の文字列にして渡します。違いは次のとおりです。

- ガードレールが伏せ字にした文章やブロックした文章は、ログでも伏せ字や `[blocked by guardrail]` にします。クライアントへの応答は変えません。
- JSON の中の日本語などを `\uXXXX` に変えずに渡すので、名前なども検査できます。

`messages` に含まれる base64 のデータ（画像の data URL など）は、LiteLLM と同じく、64 文字を超えるとデータの大きさ（`[base64_data truncated: 12.3KB]`）に置き換えます。64 文字は固定で、LiteLLM の環境変数 `MAX_BASE64_LENGTH_FOR_LOGGING` には対応していません。

## Bedrock Guardrails

Bedrock（`guardrail: bedrock`）は AWS SDK v2 を使い、`guardrailIdentifier` / `guardrailVersion`、`aws_region_name`、`aws_access_key_id` / `aws_secret_access_key` / `aws_session_token`、`aws_profile_name`、`aws_role_name`、`aws_bedrock_runtime_endpoint`、`api_key`（Bedrock API キー）などを受け付けます。

- リクエストの画像は、テキストより先に Bedrock で検査します（20 枚ずつ）。Bedrock が検査できないもの（URL やファイル ID で渡した画像、PNG / JPEG でないもの、4 MB や 8000 px を超えるもの、`input_file` / `input_audio` などのファイルや音声、テキストでない `document`）が含まれるリクエストは、検査しないまま通さずにブロックします。アシスタントの `web_fetch_tool_result` に入った PDF も同じです。クライアントはそこにどんな PDF でも書けるためです。Web ページの取得で PDF を読んだ会話は、続きのリクエストもブロックされます（エラーに、どのブロックかが出ます）。`skip_unscannable_attachments: true` で、それらを検査せずに通せます。テキストの `document` は中身をテキストとして検査します（マスクも書き戻します）。
- Bedrock が画像を評価しなかったリクエスト（Image モダリティを有効にしたコンテンツフィルタが無いとき）も、同じ 400 でブロックします。LiteLLM は通します。`skip_unscannable_attachments: true` なら通し、ログの状態は `not_run` になります。
- `/guardrails/apply_guardrail` の `images`（base64 の PNG / JPEG の data URL）も検査します。画像を検査できないガードレールや、Bedrock が画像を評価しなかった場合（Image モダリティを有効にしたコンテンツフィルタが無いとき）は 422 にします。

### 検査する範囲を狭める設定

何も設定しなければ、リクエストのすべてを検査します。次の設定は、リクエストの検査から一部を外します。応答と `/guardrails/apply_guardrail` は、どの設定でもすべて検査します。**外したものは、ブロックもマスクもされずにモデルへ届きます。**

| 設定（`litellm_params`） | 検査しないもの |
| --- | --- |
| `skip_system_message_in_guardrail: true` | `system` のメッセージ、`instructions`、Messages API の `system`。`developer` と、Messages API の会話の途中の `system` は検査します |
| `skip_tool_message_in_guardrail: true` | ツールの結果: `tool` のメッセージ、`tool_result`、`function_call_output` などの出力、Web 検索やコード実行の結果と、その中の画像とファイル |
| `scan_only_tool_results: true` | ツールの結果のほかのすべて（ユーザーの文章、システムプロンプト、画像、ファイル） |
| `experimental_use_latest_role_message_only: true` | ユーザーの最後のメッセージのほかのすべて（前の発言、システムプロンプト、ツールの結果） |

- 上の 2 つは `litellm_settings` に書くと、自分の設定がないすべてのガードレールの既定になります。
- `during_call` では、LiteLLM と同じく Chat Completions と Responses API の文章に最初の 3 つが効かず、文章をすべて検査します（画像とファイルには効きます）。Messages API では、`skip_system_message_in_guardrail` と `scan_only_tool_results` が `system` だけを、`skip_tool_message_in_guardrail` がツールの結果だけを外します。
- `experimental_use_latest_role_message_only` で最後のメッセージがツールの結果だけのとき、`pre_call` は Messages API ではその前のユーザーの文章を検査し、`during_call` は何も検査しません。ユーザーのメッセージが 1 つもなければ検査しません。
- `scan_only_tool_results` は、`skip_tool_message_in_guardrail` か `experimental_use_latest_role_message_only` と一緒に使うと何も検査しなくなるため、起動時のエラーにします。
- 検査するものが残らなかった Chat Completions の呼び出しは、`pre_call` と `logging_only` のログに `not_run` と載ります。

#### 新しい文章だけを検査する（`only_scan_new_messages`）

`only_scan_new_messages: true` のガードレールは、同じセッションで前に検査を通った文章をもう一度検査しません。会話が続くたびに全文を検査する費用と時間を省けます。

- **覚えるもの**: 検査を通った文章の SHA-256 を、ガードレール・仮想キー・セッションごとに 24 時間覚えます。セッションの ID はクライアントが決めるため、別のキーと同じ ID を送っても、そのキーで検査した文章は検査し直します。覚えるのは 1 つのセッションにつき 5,000 件までで、それを超えた文章は毎回検査します。Bedrock が何かを見つけた文章は、伏せ字もブロックもしなかったときでも覚えません。環境変数 `GUARDRAIL_SCANNED_MESSAGES_CACHE_TTL_SECONDS` で秒数を変えられます（0 以下なら覚えません）。Redis を設定していればプロキシの間で共有し、なければプロセスのメモリに置きます。
- **セッション**: `x-litellm-trace-id` などのヘッダ、`metadata.user_id`（Claude Code の形式）、`litellm_session_id`、`baggage` ヘッダの `session.id`、`metadata.session_id` の順に探します。`logging_only` は `litellm_session_id` を使いません。
- **すべて検査するとき**: セッションがわからないとき、保存先が応答しないとき、`mask_request_content` か `mask_response_content` が true のとき。新しい文章に伏せ字にするものがあったときも、リクエスト全体を検査し直します。
- ブロックした文章と伏せ字にした文章は覚えないので、毎回検査します。
- **設定を変えたとき**: ガードレールの設定（識別子、版、検査する範囲など、認証情報のほか）を変えると、前に通った文章も検査し直します。
- **検査しないもの**: Bedrock の側で中身だけを変えたとき（`DRAFT` 版のポリシーをその場で直したときなど）は、前に通った文章を期限が切れるまで検査しません。新しい文章は前の文章と一緒に渡さないため、2 つを合わせて初めて問題になる内容は見つかりません。
- 画像、ファイル、応答は毎回検査します。

LiteLLM がツールの結果として扱わない文章は、`skip_tool_message_in_guardrail` でも検査します。例は、ツールの結果のブロックに `content` と並んで書かれた `text` です。

### ツールの呼び出しと説明を検査する

どちらも既定は `false` で、`pre_call`・`post_call`・`logging_only` で使えます。`during_call` や `experimental_use_latest_role_message_only` と一緒に設定すると、LiteLLM と同じく起動時のエラーです。

- **`scan_tool_calls_as_text: true`**: ツールの呼び出しを、リクエストの履歴と応答の両方で検査します。本文とは別の 1 回の呼び出しで、ツールの名前と、引数の値を 1 つずつ `項目: 値` の形で Bedrock に渡します。
  - リクエストの引数の値にあるマスクは、引数に書き戻します。
  - 名前や引数の項目名にマスクするものがあるときと、応答の呼び出しにマスクするものがあるときは、ブロックします。モデルが作った引数を書き換えて実行させないためです。このとき、クライアントへのエラーとログの `guardrail_information` では、呼び出しの文章を `[blocked by guardrail]` に置き換えます。
  - 引数の入れ子が 100 段を超えるときは、検査できないため 400 でブロックします。
- **`scan_tool_descriptions_as_text: true`**: リクエストのツールの定義にある、すべての `description`（引数の説明も）を検査します。ツールごとに 1 回 Bedrock を呼び（同時に 8 つまで）、マスクは書き戻します。入れ子が 100 段を超える定義はブロックします。リクエストを検査しないガードレール（`post_call` だけなど）に設定すると、起動時にログにエラーを出して無視します。

[検査する範囲を狭める設定](#検査する範囲を狭める設定)を使っていても、ツールの呼び出しと説明は検査します。例外は、`skip_system_message_in_guardrail` と `skip_tool_message_in_guardrail` が外すメッセージの中の呼び出しです。`only_scan_new_messages` は、ツールの呼び出しと説明にも効きます。

**設定しても検査しないもの**は次のとおりです。

- プロバイダが実行するツールの呼び出し: 履歴の `server_tool_use`（検索語も含む）、`tool_search_call`・`mcp_call`・`shell_call`・`computer_call` など。応答では `mcp_call`・`shell_call`・`computer_call`・コード実行など
- ツールの定義のうち `description` でないもの: 名前、引数の項目名、`enum` の値、`title` など
- `logging_only` での、古い形のツールの定義（`functions`）

### 応答が根拠に沿っているかを検査する（コンテキストグラウンディング）

Bedrock の側でコンテキストグラウンディングを設定したガードレールは、応答を根拠（grounding source）と質問（query）に照らして採点します。根拠と質問は、LiteLLM と同じく、Chat Completions と Messages API の `messages`（`/guardrails/apply_guardrail` で応答を検査するときは、一緒に送った `messages`）から取ります。

- **クライアントが印を付けたとき**: `system` か `developer` のメッセージの `{"type": "grounding_source", "text": …}` を根拠に、`{"type": "query", "text": …}` を質問にします。設定は要りません。`user` や `tool` のメッセージの `grounding_source` は、クライアントやツールが根拠を作れてしまうため使いません。
- **`contextual_grounding_from_messages: true`**: 印がなければ、`system` と `developer` のメッセージの文章を根拠に、最後の `user` のメッセージの文章を質問にします。どちらかがなければ採点しません。

**採点しないもの**は次のとおりです。文章としての検査は、どれも変わらず行います。

- Responses API の応答（`logging_only` では、`input` がメッセージの一覧なら採点します）
- Messages API の、`messages` の外に書いた `system`（根拠になりません）
- 応答のツールの呼び出し（`scan_tool_calls_as_text` の検査）
- リクエストの文章

根拠と質問の費用は、応答の検査に加わります。

### 対応していない設定

次の設定は、無視すると検査するはずのものを検査せずに通すため、起動時のエラーにします。

- `checks`（InvokeGuardrailChecks）

`stream_scope` は無視し、すべてを検査します。Bedrock の上限を超える大きな入力は分割せずに送るので、Bedrock が断れば呼び出しも失敗します。
