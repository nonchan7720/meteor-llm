# ルーター

同じ `model_name` のデプロイメントは 1 つのモデルグループになり、LiteLLM の Router と同じ規則で振り分け・リトライ・フォールバック・クールダウンをします。設定は `router_settings`（LiteLLM と同じく `litellm_settings` の `num_retries` などより優先）と、デプロイメントの `litellm_params` / `model_info` に書きます。

```yaml
model_list:
  - model_name: gpt
    litellm_params: {model: openai/gpt-5-mini, weight: 3}
  - model_name: gpt
    litellm_params: {model: openai/gpt-5-mini, api_base: https://other.example.com/v1, weight: 1}
router_settings:
  num_retries: 2
  allowed_fails: 3
  cooldown_time: 30
  fallbacks: [{"gpt": ["claude"]}]
  context_window_fallbacks: [{"gpt": ["gpt-long"]}]
```

## 振り分け方式

`routing_strategy` は `simple-shuffle`（既定）・`least-busy`・`latency-based-routing`・`usage-based-routing-v2` です。`simple-shuffle` は `weight`、なければ `rpm`、なければ `tpm` の比で、どれもなければ等確率で選びます。`least-busy` はこのプロセスで処理中の呼び出しがいちばん少ないデプロイメントを選び、同数なら設定の順で先のものを選びます（ストリームでない応答は本文を受け取るまで、ストリームは終わるまで処理中に数えます。枠が埋まっていて断られたデプロイメントは、その呼び出しのリトライでは処理中として数えます）。リクエストの `routing_strategy` で LiteLLM と同じくリクエストごとに切り替えられます（`cost-based-routing` と `usage-based-routing` はまだ対応しておらず 400、LiteLLM が受け付けない名前は無視）。`order` を持つデプロイメントがあるグループでは最も小さい `order` だけから選び、それ以上の `order` は順にフォールバックとして使います。クールダウン中のデプロイメントは選びません。

処理中の数・応答時間・トークン数はどの方式で選んだ呼び出しでも記録するので、リクエストの `routing_strategy` で切り替えてもそれまでの呼び出しを使います（`usage-based-routing-v2` のリクエスト数はその方式で選んだ呼び出しだけを数えます）。

### `latency-based-routing`

応答を最後まで返した呼び出しの所要秒数を出力トークン数で割った値（出力トークン数がなければ秒数）を、モデルグループとデプロイメントごとに直近 `routing_strategy_args.max_latency_list_size`（既定 10）件覚え、その平均が最も小さいデプロイメントを選びます。`lowest_latency_buffer`（既定 0）を指定すると、最小値 ×（1 + buffer）以内からランダムに選びます。まだ測っていないデプロイメントは 0 とみなすので先に試します。ストリームの呼び出しは、最初のバイトまでの秒数を測ったデプロイメントではその平均（`ttft_percentile` を指定すればそのパーセンタイル）で比べます。タイムアウトした呼び出しは 1000 秒として記録します（1 リクエストで最初の失敗だけ）。デプロイメントの `rpm` / `tpm`（0 は上限なし）は、その分に応答した呼び出しの数とトークン数（`tpm` はリクエストの入力トークンの見積もりを足して）で判定し、どれも超えるなら 429（`rate_limit_error`、`retry-after` は `cooldown_time`）です。測定値は最初の記録から `ttl`（既定 3600 秒）で消えます。

### `usage-based-routing-v2`

デプロイメントごとに 1 分ごとのリクエスト数とトークン数（応答の `usage` の合計）を数え、トークン数が最も少ないもの（同数ならランダム）を選びます。`rpm` に達しているもの、そのトークン数とリクエストの入力トークンの見積もりの和が `tpm` を超えるもの（0 なら上限 0）は選びません。どれも選べなければ 429（`throttling_error`、`llm_provider-retry-after: 60`）で、ほかの 429 と同じくリトライします（クールダウンはしません。デプロイメントが 1 つならリトライの前に 60 秒待ちます）。リクエストだけでグループのどのデプロイメント（クールダウン中も含む）の `tpm` も超える場合は、リトライせずフォールバックだけします。リクエスト数は選んだ後に数え、`rpm` を超えた呼び出しは 429 で断ります。このときデプロイメントはほかの 429 と同じ規則で外し（グループに 1 つだけなら外しません）、外す長さはデプロイメントやリクエストの指定によらず `router_settings.cooldown_time` です。LiteLLM は `rpm` が N のデプロイメントを 1 分に N − 1 回しか選びませんが、meteor-llm は N 回選びます。カウンタは最初の記録から `routing_strategy_args.ttl`（既定 60 秒）で消えます。

### 入力トークンの見積もり

上の 2 方式の `tpm` の判定に使います。LiteLLM の `token_counter` と同じく cl100k_base で数えます。Responses API は `input` が文字列のときだけその文字列、Messages API は `messages` です（`system` と `tools` は数えません）。画像はインライン（base64 か data URL）の PNG・GIF・JPEG・WebP ならサイズからのタイル数、それ以外（URL・ファイル・読めない画像）は 85 です。ドキュメント、サーバーツールの呼び出しと結果、ツールの追加と削除、LiteLLM が数える chat completions 形式の `image_url` / `file` ブロックも LiteLLM と同じ欄を数えます。LiteLLM が数えられないブロック（未知の種類や `source` のない画像など）を含むリクエストは、LiteLLM と同じく全体を 0 とします。LiteLLM との違いは 3 つです。PDF のドキュメントは、LiteLLM はページを読んで数えますが、meteor-llm は読めない PDF と同じく画像 1 枚分（85）とします。`tool_addition` / `tool_removal` のツール定義（`tool_definition`）は、LiteLLM は関数定義として数えますが、meteor-llm は数えられないブロックとしてリクエスト全体を 0 とします。`detail: "high"` の `image_url` が http(s) の URL のとき、LiteLLM は画像を取得してサイズを読みますが、meteor-llm は取得せず 85 とします。

## 同時実行数

デプロイメントの `max_parallel_requests`、なければ `litellm_params` の `rpm`、なければ `tpm` / 1000 × 6（最低 1）、なければ `router_settings.default_max_parallel_requests` が、このプロセスで同時に処理できる呼び出しの数です（0 は上限なし）。埋まっていれば待たずに 429（`throttling_error`）で、リトライとフォールバックはほかの 429 と同じです。クールダウンはしません。ストリームでない応答は本文を受け取った時点で枠を返し（LiteLLM と同じ）、ストリームは終わるまで枠を使います（LiteLLM は Responses / Messages のストリームでは始まった時点で枠を返します）。

## リトライ

回数は最初の失敗で決まります。`retry_policy`（`model_group_retry_policy` にグループの分があればそちら。`RateLimitErrorRetries` など例外クラスごと、404 は `NotFoundErrorRetries`、どれにも当たらなければ `DefaultRetries`）が失敗に当てはまればその回数、なければリクエスト・デプロイメント・`router_settings` の `num_retries`（既定 2）です。リクエストの `num_retries: 0` はポリシーより優先します。リクエストの `num_retries` は LiteLLM と同じく型を問わず受け付け、失敗してリトライするときに初めて読みます。`true`・`false` は 1 と 0、負の数は 0 回、`0.0` は 0 回です。それ以外の値（文字列・リスト・オブジェクト・`1.5` や `1.0` のような 0 より大きい小数）は、LiteLLM のリトライ処理と同じエラー（`'>' not supported between instances of 'str' and 'int'` など）の 500 で、その段をリトライせずに終えます。この場合もポリシーが当てはまればその回数でリトライし、`fallbacks` には送ります。すぐに応答できた呼び出しはそのまま成功します。リトライするのは 408・409・429・5xx・接続エラー（ストリームでない応答の本文が途中で切れた、または `timeout` の間止まったときを含みます）、ほかのデプロイメントがある場合の 401・403 で、コンテキスト長超過や 404 などはリトライしません（ポリシーで回数を決めた場合はこの判定をしません）。リトライ先はグループから選び直し、リトライで解消しないステータスで失敗したデプロイメントだけを外します。待ち時間は LiteLLM と同じく、ほかに使えるデプロイメントがあればすぐ、なければプロバイダの `retry-after`（60 秒以内）か指数バックオフ（0.5 秒から最大 8 秒、`retry_after` 以上）で、最後のリトライが失敗した後にも 1 回待ちます（リトライ 0 回なら待ちません）。

## フォールバック

リトライしても失敗したら、`fallbacks` の先に順に送ります。リストは LiteLLM と同じ書き方で、`{"グループ": ["先", {"model": "先", "temperature": 0}]}` がそのグループの先、`"先"`（グループ名だけ）が全グループの先、`{"*": [...]}` がほかに当てはまらないときの先です（`default_fallbacks` は `"*"` を置き換えます）。先ごとにリトライし、先のグループ自身の `fallbacks` もたどります。一度試した先はもう試しません。`max_fallbacks`（既定 5）はたどる深さの上限で、同じ段の先はすべて試します。先に書いたパラメータ（`temperature` など）はその後の先にも引き継ぎます。コンテキスト長超過は `context_window_fallbacks`、コンテンツポリシー違反は `content_policy_fallbacks` を先に使います（`litellm_settings` に書いても読みます）。リクエストの `fallbacks`・`context_window_fallbacks`・`content_policy_fallbacks`・`num_retries`・`max_fallbacks`・`disable_fallbacks`・`cooldown_time` も LiteLLM と同じく受け付け、上流には送りません（`fallbacks` はグループ名か `{"model": ...}` の並び、またはグループごとのリスト）。すべて失敗したときは最初のグループのエラーを、`order` の段をたどった場合は最後のエラーを返します。`fallback_on_unsupported_params: false` なら、プロバイダの 400・413・422 と対応しないパラメータのエラーはフォールバックしません。ガードレールのブロックはリトライもフォールバックもしません。

## クールダウン

失敗したデプロイメントは LiteLLM の規則で `cooldown_time`（デプロイメントの `model_info`、リクエスト、デプロイメントの `litellm_params`、プロバイダの `retry-after`、`router_settings`（既定 5 秒）の順）の間外れます。`router_settings.allowed_fails`、`allowed_fails_policy`（`RateLimitErrorAllowedFails` など）、デプロイメントの `model_info.allowed_fails` / `allowed_fails_policy` があれば失敗回数で、なければ 1 分間の失敗率などで決めます（`litellm_settings.allowed_fails` は回数の値にだけ使い、LiteLLM と同じく失敗率の規則から切り替えません）。グループに 1 つしかなくフォールバック先もないデプロイメントは、失敗率の規則か、そのエラーを名指しするポリシーでしか外しません。クールダウンするのは 5xx と 429・401・402・404・408 で、接続エラーや、送る前に meteor-llm が断ったリクエスト（Bedrock が対応しないパラメータなど）では外しません（OpenAI・Anthropic と Bedrock の InvokeModel の応答の本文が途中で切れたときは、LiteLLM と同じく 5xx として扱います）。`disable_cooldowns: true` で無効にできます。グループのデプロイメントがすべて外れている間は、LiteLLM と同じく 429（`all_deployments_in_cooldown`）と `retry-after` を返します。

## 応答ヘッダとデプロイメント ID

- 応答ヘッダは LiteLLM と同じものを、同じ条件で返します。
  - 呼び出しの ID: `x-litellm-call-id`。クライアントが同じ名前のヘッダーで ID（256 文字まで）を送っていればそれを使い、ログの `litellm_call_id` にも残します（認証情報の形をした値は[ログに残しません](callbacks.md#litellm-との差分)）。
  - どこが答えたか: `x-litellm-model-id`（デプロイメント）、`x-litellm-model-group`、`x-litellm-model-name`（`litellm_params.model`）、`x-litellm-model-api-base`、`x-litellm-version`（meteor-llm のバージョン）。
  - `x-litellm-model-api-base` は設定に書いた `api_base`（`?` より前）で、OpenAI で省いたときは `https://api.openai.com` です。環境変数で渡したものは返しません。LiteLLM と同じく、社内のホスト名もクライアントに見えます。URL に書いた認証情報（`https://user:pass@…`）は、LiteLLM はそのまま返しますが、meteor-llm は除いて返します（意図的な違い）。
  - ルーター: `x-litellm-attempted-retries`、`x-litellm-attempted-fallbacks`、リトライしたときは `x-litellm-max-retries`。失敗した呼び出しには `x-litellm-timeout`（秒）が付きます。
  - 時間: `x-litellm-response-duration-ms`、`x-litellm-overhead-duration-ms`（プロバイダを待った時間を除いたもの）。
  - プロバイダのヘッダは、認証情報のものを除いてすべて `llm_provider-<名前>` で返し、そのままの名前で返すのは `x-ratelimit-{limit,remaining,reset}-{requests,tokens}` の一部と `request-id` だけです。`Retry-After` などはそのままの名前では返しません。
  - プロバイダの Cookie と認証のヘッダは、成功でもエラーでも返しません。`Set-Cookie`、`Set-Cookie2`、`Cookie`、`Authorization`、`Proxy-Authorization`、`WWW-Authenticate`、`Proxy-Authenticate` と、ログのリクエストヘッダと同じ規則で名前から秘密とわかるもの（`X-Auth-Token` や `X-Api-Key` など）です。名前に `count`・`limit`・`usage`・`remaining` があり、値がただの数のもの（`X-Amzn-Bedrock-Input-Token-Count` など）は返します。LiteLLM はこれらも `llm_provider-` を付けて返すので、`api_base` の認証情報と同じく、LiteLLM より厳しくした意図的な違いです。プロバイダの応答ヘッダはログにも残しません。
  - Messages API の応答（ストリームでないもの）や、Responses API に変換したストリームなど、LiteLLM が `x-litellm-model-api-base` やプロバイダのヘッダを返さない経路では、meteor-llm も返しません。
  - ストリームには `Cache-Control: no-cache` と `X-Accel-Buffering: no` が付きます。
  - すべての応答に `X-Frame-Options: DENY`、`Content-Security-Policy: frame-ancestors 'none'`、`X-Content-Type-Options: nosniff` が付きます。環境変数 `LITELLM_ENABLE_HSTS=true` で `Strict-Transport-Security` も付きます。
- `model_info.id` のないデプロイメントの ID は、LiteLLM と同じハッシュ（`model_name` と `litellm_params` のすべてのキーと値を書いた順につないだ SHA-256）です。同じ設定の LiteLLM と同じ ID になり、パラメータを変えると変わります。パラメータまで同じデプロイメントは ID も同じで、クールダウンや回数の状態を共有します。

## Redis での状態の共有

`router_settings` に `redis_url`、または `redis_host` と `redis_port` を書くと、クールダウン、`allowed_fails` の失敗回数、振り分け方式の数を Redis に置きます。キーと値は LiteLLM と同じ（`deployment:{id}:cooldown` など）なので、同じ Redis を使う meteor-llm と LiteLLM のプロセスの間で共有できます。

### 接続の設定

`redis_password`・`redis_db`、`cache_kwargs` の `namespace`・`username`・`password`・`db`・`ssl`・`socket_timeout` が使えます。それ以外の `cache_kwargs`（`max_connections` などの接続の調整）は、警告して使いません。`REDIS_PASSWORD`・`REDIS_USERNAME`・`REDIS_DB`・`REDIS_SSL` は、LiteLLM と同じく設定に書いていない分を埋めます。`redis_url` のときは、パスワードと DB は URL のものを使い、TLS は URL のスキーム（`rediss://`）だけで決まります。

### 環境変数だけの場合

設定がなくても `REDIS_URL`、または `REDIS_HOST`（と `REDIS_PORT`）があればその Redis を使います（両方あれば URL）。ただし LiteLLM と同じく、起動時に 2 秒以内に応答した場合だけです。使えないとき（応答しない、値が読めない、`REDIS_CLUSTER_NODES` などでクラスタを指している）は、起動を止めず、警告してプロセスごとの状態で動きます。`general_settings.coordination_redis` があるときも同じです。LiteLLM はそちらを使いますが、meteor-llm は読まないため、環境変数の Redis を使うと共有できないからです。

`router_settings` に Redis がなく、`litellm_settings.cache` が Redis のときは、LiteLLM と同じくキャッシュの Redis を使います（[応答キャッシュ](cache.md)）。

### 共有の遅れと障害時

- ほかのプロセスが外したデプロイメントは、最大 1 秒遅れて外れます。プロセスは外れていないキーを 1 秒に 1 回しか読み直さないためで、LiteLLM と同じです。
- Redis が使えない間は、プロセスごとの状態で動きます。5 回続けて失敗すると、60 秒間 Redis を使いません。
- 失敗率の規則に使う 1 分間の成功・失敗数は、LiteLLM と同じくプロセスごとで、成功と失敗のそれぞれを最初の 1 回から 60 秒間数えます（時計の分では区切りません）。LiteLLM がルーター全体で数える `global_router:…` の使用量は書きません（meteor-llm はこの数を使わないため）。

### 振り分け方式の数の共有

振り分け方式の数の共有は、LiteLLM と同じ範囲と遅れです。`usage-based-routing-v2` と `latency-based-routing` の数を Redis に書くのは、LiteLLM と同じく、その方式が使われ始めてからです（`router_settings.routing_strategy` で指定したとき、またはリクエストの `routing_strategy` で初めて指定されたとき）。それ以降は、どの方式で選んだ呼び出しも数えます。

- `least-busy`: 処理中の呼び出しの数（`{group}_request_count:{id}`）を、選ぶたびに読みます。数えるのは `least-busy` が選んだ呼び出しだけです。
- `usage-based-routing-v2`: 1 分ごとのリクエスト数とトークン数（`{id}:{model}:rpm:{HH-MM}`、`…:tpm:…`、UTC）。リクエスト数はまずプロセスで数えて裏で Redis に足し、返ってきた全体の数でプロセスの数を置き換えます。このため、ほかのプロセスがまだ Redis に足していない分だけ、rpm の上限を超えることがあります（LiteLLM と同じ）。プロセスが数えていないデプロイメントの数は、選ぶときに読みます（1 つのキーを 10 秒に 1 回まで）。
- `latency-based-routing`: 応答時間の記録（`{group}_map`）。各プロセスは自分の記録をまるごと書き（後に書いたほうが残る）、そのグループの記録を持っていないときだけ Redis の記録から始めます。つまり、実際には各プロセスがおおむね自分の記録で選びます。

### 対応していないもの

- クラスタと Sentinel（`cache_kwargs.startup_nodes`、`REDIS_CLUSTER_NODES` など）。設定に Redis を書いている場合は、起動時にエラーになります。
- `general_settings.coordination_redis`。起動時に警告して読みません。
- ヘルスチェックの状態。

## ストリームの途中の失敗

LiteLLM と同じく、ストリームが始まってから失敗した呼び出しもリトライ・フォールバックします。

### 出力の前

リトライかフォールバックの余地がある間は、最初の出力（Responses API はライフサイクル以外のイベント、Messages API は `content_block_delta`）までイベントを保留します。その前の失敗（上流のエラーイベントのうち 429・5xx・ステータス不明のもの、接続の切断）は、送る前に断られたのと同じくリトライ・フォールバックし、クライアントには引き継いだ先のストリームだけが届きます。Messages API の `ping` は、ほかのフレームと一緒でなく単独で届いたとき（さらにフォールバックできるフォールバック先と、変換したストリームでは常に）、保留しているフレームを追い越してすぐ送ります。リトライしかできない（フォールバック先がない）Messages API のストリームは、LiteLLM と同じく `message_start` もほかのフレームより先ならすぐ送り（`thread` を付けたリクエストは除く）、引き継いだリトライのストリームの `message_start` は捨てます。Bedrock InvokeModel のネイティブの Messages API のストリームの例外は、LiteLLM と同じく最初のイベントより後なら引き継ぎません（Converse の例外は、ほかの失敗と同じく出力の前なら引き継ぎます）。すべて失敗したときは、Responses API は保留していたイベントと `response.failed`、Messages API は JSON のエラー（529 など）を返します。ストリームで応答した試行は、その段（グループ）が応答したものとして扱います。その後の失敗は、その段のリトライとフォールバックだけで引き継ぎ、呼び出し元の段の次のフォールバック先には進みません。引き継いだ先が HTTP のエラーで断ったときは、LiteLLM と同じく切れたストリームの失敗を返します（`x-litellm-attempted-fallbacks` は切れた試行のもの）。`ping` を送った後（応答はもう始まっています）に失敗したときは、保留していたフレームを捨てて `error` イベントで終えます。Responses API の `response.failed` は、それまでにクライアントに届いたイベントのレスポンスの `id` と `created_at` を引き継ぎ、まだ届いていなければ LiteLLM と同じく新しい `resp_` の id と今の時刻で、`model` なしにします。

ほかのストリームが引き継いだときの `x-litellm-attempted-retries`・`x-litellm-attempted-fallbacks`・`x-litellm-max-retries` は、LiteLLM のストリームのラッパーが受け渡すとおりです。引き継いだラッパーは引き継いだ先のヘッダーを受け取り（Responses API は先のヘッダーそのものを共有し、Messages API は自分のヘッダーに重ねます）、リトライならそのリトライの回数（先のヘッダーの回数との大きいほう）と上限を書き込みます。クライアントに最初のイベントが届くとき、それがストリームのイベントなら、各ラッパーは下のラッパーがさらに引き継いでいればそのヘッダーを受け取り直します（Responses API はリトライのラッパーだけ）。たとえば Responses API で最初のイベントが失敗のまますべて失敗したときは、リトライの上限にかかわらず `x-litellm-attempted-retries` は 1 で、`x-litellm-attempted-fallbacks` はありません。リトライの後のフォールバックが応答したときは、`x-litellm-attempted-retries` は元のグループのリトライの回数です。Messages API でリトライが応答したときは、最初のストリームの `x-litellm-attempted-fallbacks`（0）が残ります。

### Responses API でテキストを出した後

上流のエラーイベント（429・5xx・ステータス不明。相互変換の経路では接続の切断とタイムアウトも）で切れたら、まだ試していないフォールバック先に「途中で切れた応答の続きを書く」よう頼みます。入力に、それまでのテキストを assistant のメッセージとして、続きを頼む文を user のメッセージとして足し（文面は LiteLLM と同じ。assistant の先頭を書かせられる Claude では頼む文を付けません）、`max_output_tokens` などの上限は出したトークン数だけ減らします。クライアントには 1 本のストリームとして続け（`sequence_number` は続きの番号、継ぎ目の空白の重なりは除き、最後の usage は切れた分を足します）、上流のエラーイベントは流しません。ツール呼び出しの後、`json_schema` などで出力の形を決めている、`tool_choice` で呼び出しを強いている、テキストを出していない、のどれかなら続けず、`response.failed`（上流のエラーに `code` があれば `provider_specific_fields` に入れます）で終えます。ネイティブの経路での接続の切断も同じです。続きを頼んだ先がストリームでなく応答したときは、続けられないので次のフォールバック先に移ります（どこも続けられなければ、その失敗の `response.failed` で終えます）。ログは[ログ](#ログ)のとおりです。

### Chat Completions API

LiteLLM のルーターは、ストリームの最初のチャンクを読んでから応答します。

- 最初のチャンクより前の失敗（エラーのチャンク、切断、イベントのない Bedrock Converse のストリームなど）は、送る前に断られたのと同じ普通の失敗です。リトライ・フォールバックし、すべて失敗したら JSON のエラーを返します。
- 最初のチャンクより後は、クライアントに届いたものは取り消しません。まだ何も生成していないうちに失敗したら（リクエストが原因の 4xx は除きます。コンテキスト長超過は含みます）、リトライはせずにフォールバックし、先の応答を最初から続けて流します。応答ヘッダは最初のストリームのままです。引き継ぐ先がなければ、エラーのイベントと `[DONE]` で終えます。
- 生成（テキスト・推論・ツール呼び出しなど）が始まった後の失敗は、引き継がずにエラーのイベントと `[DONE]` で終えます。
- クライアントに送らないチャンク（`include_usage` を頼まれていないときの Azure の `prompt_filter_results`）も最初のチャンクに数えます。何も送っていないうちに失敗し、引き継ぐ先もなければ JSON のエラーです。
- 最初のチャンクより後に引き継いだ先の応答は、LiteLLM と同じくログのコストを 0 にします。[コストの集計](cost.md)には、切れた分と引き継いだ先の応答の両方の実際のコストを数えます。

### Messages API で出力の後

続けず、上流の `error` イベントをそのまま流します。

### 上流のストリームの終わり方

上流のストリームが「最後まで届いた」とみなす条件は、LiteLLM と同じく上流の API で決まります（クライアントが呼んだ API は関係ありません）。

- Responses API: 終わりのイベント（`response.completed`・`response.incomplete`・`response.failed`）が来たら完了です。その後の切断は成功のままで、来る前に閉じたり切れたりしたら失敗です。`data: [DONE]` より後は読まず、JSON のオブジェクトでないデータは飛ばします。usage のない応答には見積もりを入れます。
- Chat Completions として読むもの（Chat Completions API の呼び出し、Responses API から変換した Claude、Bedrock Converse、Messages API から変換した Azure）: 終わりの理由（`finish_reason`）が来たら完了です。来る前に閉じたら `RemoteProtocolError`、切れたら `ReadError` の失敗です。中身が 1 つも来ないまま閉じたら空の応答として成功し、Responses API と Chat Completions API ではログを残しません。
  - 終わりの理由の後に接続が切れても成功です。止まったとき（タイムアウト）は、終わりの理由の後でも `ReadTimeout` の失敗です。
  - Bedrock Converse では、中身のないイベントは飛ばします。イベントが 1 つもないか、知っている種類のものが 1 つもないストリームは `BedrockError`（502）の失敗です。
  - Claude は、終わりの理由の次の行でストリームを終えます。それより後のイベントは読みません。
  - 上流が usage を送らなければ見積もります（ツール呼び出しは JSON にして、推論は別に数えます）。見積もった usage に入力の内訳（`input_tokens_details`）は付きません。
  - Chat Completions API のクライアントには、LiteLLM と同じ形のチャンクで返します。終わりの理由は、それだけのチャンクで 1 回だけ送ります（中身と一緒に届いたら分けます。上流が送らなければ `stop` を足し、ツールを呼んだ後の `stop` は `tool_calls` にします）。中身のないチャンクは送りません。
- これらの例外は LiteLLM がプロバイダーのエラーに直さないので、ログの `error_code` と `llm_provider` は空です。

## ログ

ルーターを通った呼び出しも、LiteLLM と同じ件数と形で記録します。

- Responses API: 呼び出しの最初の失敗だけを、失敗した時点で記録します。Chat Completions として読むストリームの失敗だけは、試行ごとに記録します。リトライかフォールバックで応答できたときはその成功も記録します（`model_group` は応答したグループ）。すべて失敗したときは最初の失敗の 1 件だけです。
- Chat Completions API: 断られた失敗は最初の 1 件だけ、最初のチャンクより前に失敗したストリームは試行ごとに、後で切れたストリームも 1 件ずつ記録します。ただし、断られた失敗を記録した後の失敗は記録しません。
- Messages API: ストリームが始まる前の失敗（エラー応答など）は最初の 1 件だけ、ストリームの失敗は試行ごとに記録します。
- ストリームの失敗のクラス: Responses API のストリームが上流のエラーで切れたときは `MidStreamFallbackError`（`error_code` は上流のエラーのステータス）、Messages API で本文の前に切れたときは `InternalServerError`（500）です。接続が切れたときは `ReadError`、止まったときは `ReadTimeout` で、`error_code` と `llm_provider` は空です（終わりの理由の前に閉じたときなどは[上流のストリームの終わり方](#上流のストリームの終わり方)）。相互変換の経路で変換先が返したエラーは、そのエラーのクラスです。
- ストリームの失敗の usage: 上流のストリームの開始が報告した入力トークン数と、それまでに生成したテキストとツール引数のトークン数です。開始が入力を報告しない Responses API のストリームでは、LiteLLM と同じくリクエストから見積もります（何も生成していなければ usage はありません）。
- 続けたストリームは、最初に切れた分だけを失敗として記録します。続きを書いたフォールバック先の成功は、そのとき送ったリクエストのパラメータ（減らした `max_output_tokens` など）で記録します。
- 失敗の記録は `stream` を付けず、`model_parameters` にルーターの項目（`fallbacks`・`num_retries` など）を載せません。429 とコンテキスト長超過の `error_code` はステータスです。デプロイメントを選べなかった呼び出し（すべてクールダウン中など）は `RouterRateLimitError` で、`custom_llm_provider` と `api_base` は空です。

## まだ対応していないもの

`cost-based-routing`・`usage-based-routing`・`provider-budget-routing` などほかの `routing_strategy`（起動時にエラー）。
