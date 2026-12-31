# ガードレール

## 実行のタイミングとブロック

`guardrails` の各エントリは LiteLLM と同じ書き方です。`mode` は必須で、`pre_call` / `during_call` / `post_call` / `logging_only`（リストで複数可）。`default_on: true` なら常に、そうでなければリクエストボディの `guardrails` に名前があるときだけ実行します（ボディに無ければ `metadata.guardrails` と `litellm_metadata.guardrails` を合わせて見ます）。`logging_only` だけは、`default_on` もリクエストの指定もなくても、成功したすべての呼び出しで実行します（LiteLLM と同じ）。

- **`pre_call`**: プロバイダに送る前に検査し、マスクはリクエストに書き戻します。ブロックは 400 です。
- **`during_call`**: プロバイダの呼び出しと並行して検査します。ブロックするだけで、マスクはしません。
- **`post_call`**: 応答を検査し、マスクした応答は書き換えて返します。
- **`logging_only`**: 成功した呼び出しの内容を、ログを出す前に検査して結果をログに載せます。呼び出しは止めず、クライアントへの応答も変えません。ブロックしたときは、ログにだけ文章を載せません（[ブロックした呼び出しのログ](#ブロックした呼び出しのログ)）。`logging_only_scope`（`input` / `output`、既定は両方）で検査する側を絞れます。リクエストの検査がブロックや失敗で終わると応答は検査しませんが、`logging_only_continue_on_input_failure: true` なら続けて検査します。

検査するのは、LiteLLM と同じく次のテキストです。

- **リクエスト**: メッセージ、システムプロンプト、`instructions`、ツールの結果、テキストの `document`（`title` と `context` も）、圧縮の要約（`compaction`）。
- **応答**: 本文、`refusal`、Responses API の reasoning の `summary` と `content`、`encrypted_content` や `provider_specific_fields` に入っている thinking、Messages API の Web 検索の検索語・題名・URL と MCP ツールの結果。
- ツールの呼び出し（名前と引数）と、Messages API の `thinking` ブロックは検査しません。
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

### ブロックした呼び出しのログ

ガードレールがブロックした呼び出しのログには、クライアントとモデルが書いた文章を載せません。これは LiteLLM との意図した違いです（LiteLLM はブロックした文章をそのままログに残します）。対象は `pre_call` / `during_call` / `post_call` / `logging_only` のブロックすべてで、`disable_exception_on_block` の応答、ストリーム、レスポンスキャッシュからの応答、`/guardrails/apply_guardrail` を含みます。どのコールバック（generic_api・datadog・otel・s3 など）にも同じ内容を渡します。

| 項目 | ログの内容 |
|---|---|
| `messages`（システムプロンプト・文書・ツールの結果を含む） | `[{"role": "user", "content": "[blocked by guardrail]"}]` |
| `response` | 応答の文章は `[blocked by guardrail]`。`id`・`model`・終わり方・`usage` は残します。ガードレールがモデルの代わりに返した応答は残しますが、呼び出しの文章を引用した部分は `[blocked by guardrail]` にします |
| `model_parameters` | 数値と真偽値（`max_tokens`・`temperature` など）は残します。文章を含みうるもの（`tools`・`stop`・`instructions` など）と、`seed`、8 文字を超える数は `[blocked by guardrail]`、知らない名前のものは載せません |
| `metadata.requester_metadata` | プロキシが書くヘッダーと経路だけ |
| リクエストヘッダー（`metadata.requester_custom_headers` など） | よく知られたヘッダー（`Content-Type`・`X-Forwarded-For` など）の値が、そのヘッダーの決まった形（決まった語・数・IP アドレスなど）のときだけ残します。それ以外の値と、知らない名前のヘッダーの名前は `[blocked by guardrail]` です |
| `Host` ヘッダー・タグ・`end_user`・`User-Agent` | 呼び出しの文章と同じか、それを含むときだけ `[blocked by guardrail]`（大文字と小文字、空白、エスケープの違いは無視します）。ほかのガードレールが伏せ字にした文章も、ここから取り除きます |
| 呼び出しの ID（`id`・`litellm_call_id`、`x-litellm-call-id` ヘッダー。OTel では `litellm.call_id`） | 下の「[クライアントが決めた ID](#クライアントが決めた-id)」のとおり、UUID でなければ置き換えます |
| セッション ID・トレース ID（`trace_id`・`session_id`、`x-litellm-session-id`・`x-litellm-trace-id`・`x-<vendor>-session-id`・`x-request-id`・`tracestate` などのヘッダー） | 同じです。`traceparent` と `x-amzn-trace-id` は、決まった形なら残します |
| `cost_breakdown.service_tier` | 知られた階層の名前だけ残します |
| `cache_key` | `null`（リクエストのハッシュのため） |
| `guardrail_information`・`status_fields`・エラー | どのガードレールがなぜ止めたかは残します。文面が呼び出しの文章を引用しているときは、その部分を `[blocked by guardrail]` にします。短い文章は単語として、長い文章の中の数字を含む語（暗証番号やパスワードなど）は語だけでも探します。文章の数が極端に多く、探しきれないときは、残りの文面をすべて `[blocked by guardrail]` にします。検出した箇所（`match`・`regex`）と、Bedrock の自動推論が文章から作った文（`naturalLanguage`・`logic`・`untranslatedPremises`・`untranslatedClaims`）は載せません |
| `applied_guardrails` | 設定にあるガードレールだけ（リクエストの `guardrails` に書かれた知らない名前は載せません） |

- 応答だけがブロックされたときも、入力を載せません。応答は入力の文章を繰り返すことが多いためです。
- ブロックより前に失敗した試行（リトライ・フォールバックの前）と、オートルーターの分類の呼び出しのログも同じ扱いです。`during_call`・`post_call`・`logging_only` のガードレールが付く呼び出しでは、これらのログを呼び出しが終わるまで待ってから送ります。
- `logging_only` のガードレールは呼び出しを止めないので、クライアントには応答がそのまま届き、ログは成功のままです。リクエストと応答のどちらをブロックしても、ログには両方とも載せません。伏せ字にした文章の数が元と合わず、元の場所に戻せないときも、ブロックと同じ扱いです。
- `logging_only` のガードレールが内部の不具合（panic）で止まったときは、そのガードレールだけの失敗として記録し、ほかのガードレールの検査は続けます。ログの検査そのものが途中で終わったときは、何が書いてあるか確かめられないので、ブロックした呼び出しと同じログにします。
- `logging_only` が検査するのは成功した呼び出しだけです。どの試行も失敗した呼び出しは検査しないので、ログには文章が残ります。
- 伏せ字にした（マスクした）だけの呼び出しは対象外で、伏せ字にした後の文章を載せます。

### クライアントが決めた ID

呼び出し・セッション・トレースの ID はクライアントが自由に決められるので、文章を符号化したり分けたりして書くことができます。そのため、ガードレールがブロックした呼び出しと伏せ字にした呼び出しのログでは、UUID でない ID と、呼び出しの文章と同じ ID を、プロキシが作った UUID に置き換えます。クライアントに返す `x-litellm-call-id` は変わりません。

- 置き換える場所は、上の表の項目のほか、伏せ字にした呼び出しのログに残るメタデータとパラメーター（`session_id`・`trace_id`・`litellm_session_id` のような名前の項目）と、その ID を含むタグ・`end_user`・`User-Agent` です。OTel などのコールバックにも同じものを渡します。
- セッション ID とトレース ID は、同じ ID なら同じ UUID になります（秘密の鍵による HMAC-SHA256 です）。元の ID は分かりませんが、ブロックされた呼び出しをセッションごとにまとめることはできます。鍵は環境変数 `LITELLM_SALT_KEY` から作ります（下の「[鍵](#鍵)」と同じく scrypt を使いますが、どのインスタンスでも同じ鍵になるように、salt は固定です）。未設定か空（空白だけのときも同じ）ならプロセスごとに乱数で作るので、再起動した後と、ほかのインスタンスでは別の UUID になります。master key からは作りません。
- 呼び出しの ID は、同じ ID の別の呼び出しでも別の UUID になります。
- [コスト集計のキュー](cost.md#集計のキュー)に送る ID とセッションも同じです。`logging_only` のガードレールが付く呼び出しは、検査が集計の後になるので、ブロックされなくても置き換えます。`during_call`・`post_call` のガードレールが付く呼び出しで、途中で切れてフォールバックが引き継いだストリームの分も同じです。

### ブロックした文章の保存

DB（`general_settings.database_url` か `DATABASE_URL`）があれば、ログに載せなかった文章を暗号化して DB のテーブル `blocked_texts` に保存します。保存するだけで、読み出す API もコマンドもありません。DB がなければ、ログに載せないだけで、どこにも残りません。LiteLLM にはない機能です。

ブロックした呼び出し 1 件が 1 行です。`logging_only` のガードレールがリクエストと応答の両方をブロックしたときは、それぞれ 1 行ずつになります。`sealed_text` 以外の列は平文で、呼び出しの文章は入りません。

| 列 | 内容 |
|---|---|
| `id` | 行の ID（UUID） |
| `call_id` | 呼び出しの ID（ログの `litellm_call_id` と同じ。`x-litellm-call-id` が UUID ならその値、それ以外ならプロキシが作った別の ID） |
| `created_at` | ブロックした時刻（UTC、マイクロ秒まで） |
| `key_hash`・`key_alias`・`user_id`・`team_id` | 仮想キーのハッシュ・別名と、その持ち主。master key のハッシュは保存せず、`litellm_proxy_master_key` と書きます |
| `guardrail_name`・`guardrail_mode` | 止めたガードレールと、そのとき（`pre_call` / `during_call` / `post_call` / `logging_only`） |
| `direction` | 入力を止めたら `input`、応答を止めたら `output` |
| `call_type`・`model` | 呼び出しの種類と、クライアントが指定したモデル |
| `expires_at` | 削除してよくなる時刻。下の「[保存期間](#保存期間)」 |
| `sealed_text` | 暗号化した文章 |

暗号化した中身は JSON です。`texts` はガードレールが止めた文章、`request` はリクエストの会話です（長い base64 は大きさに置き換えます）。前のガードレールが伏せ字にした部分は、伏せ字のまま入ります。1 件で保存する量は、暗号化する前の JSON で 1 MiB までで、超えた分は切り捨てて `"truncated": true` を付けます。

書き込みはバックグラウンドで行い、応答を待たせません。失敗すると 3 回まで試し、それでも書けなければ文章を含まないエラーをログに出して捨てます。書き込みを待てるのは 1000 件・64 MiB までで、超えた分も同じように捨てます。書けなくても、ブロックした呼び出しを通すことはありません。停止時は、待っている分を書いてから終わります。ほかの後始末（コールバックの送信など）に時間がかかっても、この書き込みには 10 秒以上を残します。

#### 保存期間

保存した文章は、**既定で 30 日**たつと消します。期間は LiteLLM の `maximum_spend_logs_retention_period` と同じ書き方で変えられます（どちらも meteor-llm だけの設定です）。

```yaml
general_settings:
  maximum_blocked_texts_retention_period: 30d    # 保存する期間（既定 30d）
  maximum_blocked_texts_retention_interval: 1d   # 古い行を消す間隔（既定 1d）
```

- 期間は `<数><単位>` を 1 つだけ書きます（`2w3d` のような組み合わせは起動時にエラーにします）。単位は `s`・`m`・`h`・`d`・`w`・`mo`（暦の月。1/31 の `1mo` 後は 2 月の末日）で、`daily`・`weekly`・`monthly` なども使えます。`maximum_blocked_texts_retention_period: 90` のような単位のない数は日数です（間隔には単位が必要です）。
- 読めない値、0、空の値は起動時にエラーにします。無期限に残す設定はありません。長く残すときは `3650d` のように書いてください。
- 削除してよくなる時刻は、書くときに行の `expires_at` に入れます。起動時と、そのあと間隔ごとに、`expires_at` を過ぎた行を、どのプロセスが書いたものでも、早い順に 1000 件ずつ消します。失敗したときは、次の間隔か 10 分後の早いほうでもう一度試します。プロキシを何台動かしても構いません（各プロセスが消しに行きますが、同じ行を消しても害はありません）。
- 期間は、行を書いたプロセスの設定で決まります。同じ DB を使うプロセスごとに期間が違っても、それぞれが書いた行の期間が守られます。設定を変えても、すでに保存した行の期間は変わりません（早く消すときは、DB で行を削除してください。`expires_at` を書き換えると復号できなくなります）。

#### 鍵

鍵は環境変数 `LITELLM_SALT_KEY` から作ります。未設定か空（空白だけのときも同じ）なら、master key（複数あるときは先頭のもの）から作ります。どちらも、推測されにくい長い乱数にしてください（例: `openssl rand -hex 32`）。

**鍵を変えると、それまでの行は新しい鍵では読めません。** 古い行を読む必要があるなら、古い `LITELLM_SALT_KEY`（または master key）を保管してください。どの鍵の行かは行に書いていないので、鍵を順に試します（違う鍵では復号に失敗します）。master key を入れ替える運用なら、`LITELLM_SALT_KEY` を設定しておくと影響を受けません。

#### 暗号の形式

`sealed_text` は `v1.<salt>.<本体>` です。

- 方式は AES-256-GCM です。本体は nonce（12 バイトの乱数）、暗号文、認証タグ（16 バイト）をこの順につなぎ、パディングなしの base64url にしたものです。
- salt は、プロセスが起動するたびに作る 16 バイトの乱数です（同じくパディングなしの base64url）。同じプロセスが書いた行では同じです。
- まず、鍵の元（`LITELLM_SALT_KEY` か master key）から scrypt（この salt、N=32768、r=8、p=3）で 32 バイトの値を作ります。DB を読める人が、認証タグを使って鍵の元を総当たりで推測するのを遅くするためです。salt が乱数なので、推測の表を先に作っておくこともできません。起動時に 1 回だけ計算します（メモリ 32 MiB、0.数秒）。
- 鍵は、その値から HKDF-SHA256（salt なし、info は `meteor-llm/blocked-texts/v1/aes-256-gcm`）で作る 32 バイトです。
- 追加認証データ（AAD）は、`v1`、salt（`sealed_text` にある文字列のまま）、`id`、`call_id`、`created_at`（1970 年からのマイクロ秒）、`key_hash`、`key_alias`、`user_id`、`team_id`、`guardrail_name`、`guardrail_mode`、`direction`、`call_type`、`model`、`expires_at`（`created_at` と同じ形。空の列は空文字列）を、それぞれ `<UTF-8 のバイト数>:<値>,` の形でつないだものです。そのため、列を 1 つでも書き換えたり、別の行の `sealed_text` と入れ替えたりすると復号に失敗します。

DB と鍵があれば、次の Python で復号できます（`cryptography` が必要です）。

```python
import base64
import hashlib
from datetime import datetime, timedelta, timezone

from cryptography.hazmat.primitives.ciphers.aead import AESGCM
from cryptography.hazmat.primitives.hashes import SHA256
from cryptography.hazmat.primitives.kdf.hkdf import HKDF


def decrypt(secret: str, row: dict) -> str:
    """row は blocked_texts の 1 行（列名: 値）。created_at と expires_at はタイムゾーン付きの datetime（expires_at は None も可）。"""
    version, salt, body = row["sealed_text"].split(".")
    unpadded = lambda s: base64.urlsafe_b64decode(s + "=" * (-len(s) % 4))
    root = hashlib.scrypt(secret.encode(), salt=unpadded(salt), n=32768, r=8, p=3, maxmem=64 << 20, dklen=32)
    key = HKDF(SHA256(), 32, None, b"meteor-llm/blocked-texts/v1/aes-256-gcm").derive(root)
    micros = lambda t: str((t - datetime(1970, 1, 1, tzinfo=timezone.utc)) // timedelta(microseconds=1)) if t else ""
    columns = ["key_hash", "key_alias", "user_id", "team_id", "guardrail_name", "guardrail_mode", "direction", "call_type", "model"]
    values = [version, salt, row["id"], row["call_id"], micros(row["created_at"])] + [row[c] for c in columns] + [micros(row["expires_at"])]
    aad = "".join(f"{len(v.encode())}:{v}," for v in values).encode()
    data = unpadded(body)
    return AESGCM(key).decrypt(data[:12], data[12:], aad).decode()
```

## Bedrock Guardrails

Bedrock（`guardrail: bedrock`）は AWS SDK v2 を使い、`guardrailIdentifier` / `guardrailVersion`、`aws_region_name`、`aws_access_key_id` / `aws_secret_access_key` / `aws_session_token`、`aws_profile_name`、`aws_role_name`、`aws_bedrock_runtime_endpoint`、`api_key`（Bedrock API キー）などを受け付けます。

- リクエストの画像は、テキストより先に Bedrock で検査します（20 枚ずつ）。Bedrock が検査できないもの（URL やファイル ID で渡した画像、PNG / JPEG でないもの、4 MB や 8000 px を超えるもの、`input_file` / `input_audio` などのファイルや音声、テキストでない `document`）が含まれるリクエストは、検査しないまま通さずにブロックします。アシスタントの `web_fetch_tool_result` に入った PDF も同じです。クライアントはそこにどんな PDF でも書けるためです。Web ページの取得で PDF を読んだ会話は、続きのリクエストもブロックされます（エラーに、どのブロックかが出ます）。`skip_unscannable_attachments: true` で、それらを検査せずに通せます。テキストの `document` は中身をテキストとして検査します（マスクも書き戻します）。
- Bedrock が画像を評価しなかったリクエスト（Image モダリティを有効にしたコンテンツフィルタが無いとき）も、同じ 400 でブロックします。LiteLLM は通します。`skip_unscannable_attachments: true` なら通し、ログの状態は `not_run` になります。
- `/guardrails/apply_guardrail` の `images`（base64 の PNG / JPEG の data URL）も検査します。画像を検査できないガードレールや、Bedrock が画像を評価しなかった場合（Image モダリティを有効にしたコンテンツフィルタが無いとき）は 422 にします。

### 対応していない設定

次の設定は、無視すると検査するはずのものを検査せずに通すため、起動時のエラーにします。

- `checks`（InvokeGuardrailChecks）
- `scan_tool_calls_as_text`、`scan_tool_descriptions_as_text`
- `contextual_grounding_from_messages`

検査する範囲を狭める設定（`skip_system_message_in_guardrail`、`skip_tool_message_in_guardrail`、`scan_only_tool_results`、`only_scan_new_messages`、`experimental_use_latest_role_message_only`、`stream_scope` など）は無視し、すべてを検査します。Bedrock の上限を超える大きな入力は分割せずに送るので、Bedrock が断れば呼び出しも失敗します。
