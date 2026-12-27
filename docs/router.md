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

回数は最初の失敗で決まります。`retry_policy`（`model_group_retry_policy` にグループの分があればそちら。`RateLimitErrorRetries` など例外クラスごと、404 は `NotFoundErrorRetries`、どれにも当たらなければ `DefaultRetries`）が失敗に当てはまればその回数、なければリクエスト・デプロイメント・`router_settings` の `num_retries`（既定 2）です。リクエストの `num_retries: 0` はポリシーより優先します。リクエストの `num_retries` は LiteLLM と同じく型を問わず受け付け、失敗してリトライするときに初めて読みます。`true`・`false` は 1 と 0、負の数は 0 回、`0.0` は 0 回です。それ以外の値（文字列・リスト・オブジェクト・`1.5` や `1.0` のような 0 より大きい小数）は、LiteLLM のリトライ処理と同じエラー（`'>' not supported between instances of 'str' and 'int'` など）の 500 で、その段をリトライせずに終えます。この場合もポリシーが当てはまればその回数でリトライし、`fallbacks` には送ります。すぐに応答できた呼び出しはそのまま成功します。リトライするのは 408・409・429・5xx・接続エラー、ほかのデプロイメントがある場合の 401・403 で、コンテキスト長超過や 404 などはリトライしません（ポリシーで回数を決めた場合はこの判定をしません）。リトライ先はグループから選び直し、リトライで解消しないステータスで失敗したデプロイメントだけを外します。待ち時間は LiteLLM と同じく、ほかに使えるデプロイメントがあればすぐ、なければプロバイダの `retry-after`（60 秒以内）か指数バックオフ（0.5 秒から最大 8 秒、`retry_after` 以上）で、最後のリトライが失敗した後にも 1 回待ちます（リトライ 0 回なら待ちません）。

## フォールバック

リトライしても失敗したら、`fallbacks` の先に順に送ります。リストは LiteLLM と同じ書き方で、`{"グループ": ["先", {"model": "先", "temperature": 0}]}` がそのグループの先、`"先"`（グループ名だけ）が全グループの先、`{"*": [...]}` がほかに当てはまらないときの先です（`default_fallbacks` は `"*"` を置き換えます）。先ごとにリトライし、先のグループ自身の `fallbacks` もたどります。一度試した先はもう試しません。`max_fallbacks`（既定 5）はたどる深さの上限で、同じ段の先はすべて試します。先に書いたパラメータ（`temperature` など）はその後の先にも引き継ぎます。コンテキスト長超過は `context_window_fallbacks`、コンテンツポリシー違反は `content_policy_fallbacks` を先に使います（`litellm_settings` に書いても読みます）。リクエストの `fallbacks`・`context_window_fallbacks`・`content_policy_fallbacks`・`num_retries`・`max_fallbacks`・`disable_fallbacks`・`cooldown_time` も LiteLLM と同じく受け付け、上流には送りません（`fallbacks` はグループ名か `{"model": ...}` の並び、またはグループごとのリスト）。すべて失敗したときは最初のグループのエラーを、`order` の段をたどった場合は最後のエラーを返します。`fallback_on_unsupported_params: false` なら、プロバイダの 400・413・422 と対応しないパラメータのエラーはフォールバックしません。ガードレールのブロックはリトライもフォールバックもしません。

## クールダウン

失敗したデプロイメントは LiteLLM の規則で `cooldown_time`（デプロイメントの `model_info`、リクエスト、デプロイメントの `litellm_params`、プロバイダの `retry-after`、`router_settings`（既定 5 秒）の順）の間外れます。`router_settings.allowed_fails`、`allowed_fails_policy`（`RateLimitErrorAllowedFails` など）、デプロイメントの `model_info.allowed_fails` / `allowed_fails_policy` があれば失敗回数で、なければ 1 分間の失敗率などで決めます（`litellm_settings.allowed_fails` は回数の値にだけ使い、LiteLLM と同じく失敗率の規則から切り替えません）。グループに 1 つしかなくフォールバック先もないデプロイメントは、失敗率の規則か、そのエラーを名指しするポリシーでしか外しません。クールダウンするのは 5xx と 429・401・402・404・408 で、接続エラーや、送る前に meteor-llm が断ったリクエスト（Bedrock が対応しないパラメータなど）では外しません。`disable_cooldowns: true` で無効にできます。グループのデプロイメントがすべて外れている間は、LiteLLM と同じく 429（`all_deployments_in_cooldown`）と `retry-after` を返します。

## 応答ヘッダとデプロイメント ID

- 応答ヘッダ: `x-litellm-model-id`（応答したデプロイメント）、`x-litellm-attempted-retries`、`x-litellm-attempted-fallbacks`、リトライしたときは `x-litellm-max-retries`。プロバイダのエラーの `Retry-After` は LiteLLM と同じくクライアントには返しません。
- 複数のデプロイメントがあるグループで `model_info.id` のないものには、モデル名とパラメータから ID を作ります（同じパラメータのデプロイメントにも別の ID）。

## Redis での状態の共有

`router_settings` に `redis_url`、または `redis_host` と `redis_port` を書くと、クールダウン、`allowed_fails` の失敗回数、振り分け方式の数を Redis に置きます。キーと値は LiteLLM と同じ（`deployment:{id}:cooldown` など）なので、同じ Redis を使う meteor-llm と LiteLLM のプロセスの間で共有できます。

### 接続の設定

`redis_password`・`redis_db` と、`cache_kwargs` に書いた redis-py（LiteLLM のイメージに入っている 5.3.1）の引数が使えます。値の読み方（数や真偽値を文字列で書いた場合、`null` の場合など）も LiteLLM と同じです。

| `cache_kwargs` | 意味 |
| --- | --- |
| `host`・`port`・`url`・`db`・`username`・`password` | 接続先。`redis_host` などより優先 |
| `namespace` | キーの接頭辞 |
| `max_connections` | 接続の上限（既定 50、`0` で無制限）。空きがなければ `REDIS_CONNECTION_POOL_TIMEOUT` 秒（既定 5）まで待つ |
| `socket_timeout`・`socket_connect_timeout` | 読み書きと接続のタイムアウト（秒）。`socket_timeout` の既定は 5、`socket_connect_timeout` の既定は `socket_timeout` と同じ |
| `socket_keepalive` | TCP keep-alive（既定は無効。間隔は OS の設定） |
| `health_check_interval` | この秒数より長く使っていない接続では、コマンドの前に `PING` を送り、返事がなければその呼び出しは失敗 |
| `retry_on_timeout` | タイムアウトのときと、`health_check_interval` の `PING` が失敗したとき、1 回だけすぐにやり直す |
| `protocol` | RESP のバージョン（`2` か `3`。既定 2） |
| `client_name`・`lib_name`・`lib_version` | `CLIENT LIST` に出る名前 |
| `ssl`・`ssl_cert_reqs`・`ssl_check_hostname`・`ssl_ca_certs`・`ssl_ca_data`・`ssl_certfile`・`ssl_keyfile`・`ssl_min_version` | TLS。証明書と、それが接続先のホスト名のものかを確かめる。`ssl_check_hostname: false` ならホスト名を確かめず、`ssl_cert_reqs: none` なら証明書もホスト名も確かめない |

- どの引数も、設定に書いていなければ `REDIS_` と大文字の名前の環境変数（`REDIS_PASSWORD`、`REDIS_MAX_CONNECTIONS` など）が埋めます。`REDIS_SOCKET_TIMEOUT` だけは、`socket_timeout: null` と書いたときに限ります。
- `redis_url` のときは、パスワードと DB は URL のものを使い、TLS は URL のスキーム（`rediss://`）だけで決まります。`cache_kwargs` の `ssl_*` や知らない引数は使いません（`namespace` は使います）。URL のクエリ（`?ssl_cert_reqs=none&max_connections=3` など）に書いた引数は使い、`cache_kwargs` より優先します。
- LiteLLM が起動できない設定（知らない引数、負の `max_connections`、`redis://`・`rediss://`・`unix://` で始まらない URL など）は、起動時のエラーです。空の環境変数を `os.environ/REDIS_URL` で指した空の URL も同じで、一緒に書いた `redis_host` は使いません。
- LiteLLM が起動はしても Redis の呼び出しがすべて失敗する設定（`protocol: 4`、`unix_socket_path`、`single_connection_client`、`ssl_ca_path` など）は、警告して、同じように呼び出しをすべて失敗させます（状態はプロセスごとになります）。
- TLS のホスト名は、LiteLLM の Docker イメージ（redis-py 5.3.1）では `ssl_check_hostname: true` と書いたときだけ確かめますが、meteor-llm は既定で確かめます（今の redis-py と同じ）。確かめないと、信頼された認証局の証明書を持つ別のサーバーでも通ってしまうためです。証明書のホスト名が接続先と違う Redis には `ssl_check_hostname: false` と書いてください。
- 次は対応していません。警告して使いません: クラウドの ID での認証（`gcp_service_account`・`azure_redis_ad_token`・`aws_iam_auth`）、`ssl_ciphers`、UTF-8 以外の `encoding`。

### 環境変数だけの場合

設定がなくても `REDIS_URL`、または `REDIS_HOST`（と `REDIS_PORT`）があればその Redis を使います（両方あれば URL）。ただし LiteLLM と同じく、起動時に 2 秒以内に応答した場合だけです。使えないとき（応答しない、値が読めない、`REDIS_CLUSTER_NODES` などでクラスタを指している）は、起動を止めず、警告してプロセスごとの状態で動きます。`general_settings.coordination_redis` があるときも同じです。LiteLLM はそちらを使いますが、meteor-llm は読まないため、環境変数の Redis を使うと共有できないからです。

`router_settings` に Redis がなく、`litellm_settings.cache` が Redis のときは、LiteLLM と同じくキャッシュの Redis を使います（[応答キャッシュ](cache.md)）。

### 共有の遅れと障害時

- ほかのプロセスが外したデプロイメントは、最大 1 秒遅れて外れます。プロセスは外れていないキーを 1 秒に 1 回しか読み直さないためで、LiteLLM と同じです。
- Redis が使えない間は、プロセスごとの状態で動きます。5 回続けて失敗すると、60 秒間 Redis を使いません。
- 失敗率の規則に使う 1 分間の成功・失敗数は、LiteLLM と同じくプロセスごとです。LiteLLM がルーター全体で数える `global_router:…` の使用量は書きません（meteor-llm はこの数を使わないため）。

### 振り分け方式の数の共有

振り分け方式の数の共有は、LiteLLM と同じ範囲と遅れです。`usage-based-routing-v2` と `latency-based-routing` の数を Redis に書くのは、LiteLLM と同じく、その方式が使われ始めてからです（`router_settings.routing_strategy` で指定したとき、またはリクエストの `routing_strategy` で初めて指定されたとき）。それ以降は、どの方式で選んだ呼び出しも数えます。

- `least-busy`: 処理中の呼び出しの数（`{group}_request_count:{id}`）を、選ぶたびに読みます。数えるのは `least-busy` が選んだ呼び出しだけです。
- `usage-based-routing-v2`: 1 分ごとのリクエスト数とトークン数（`{id}:{model}:rpm:{HH-MM}`、`…:tpm:…`、UTC）。リクエスト数はまずプロセスで数えて裏で Redis に足し、返ってきた全体の数でプロセスの数を置き換えます。このため、ほかのプロセスがまだ Redis に足していない分だけ、rpm の上限を超えることがあります（LiteLLM と同じ）。プロセスが数えていないデプロイメントの数は、選ぶときに読みます（1 つのキーを 10 秒に 1 回まで）。
- `latency-based-routing`: 応答時間の記録（`{group}_map`）。各プロセスは自分の記録をまるごと書き（後に書いたほうが残る）、そのグループの記録を持っていないときだけ Redis の記録から始めます。つまり、実際には各プロセスがおおむね自分の記録で選びます。

### 対応していないもの

- クラスタと Sentinel（`cache_kwargs.startup_nodes`、`REDIS_CLUSTER_NODES` など）。設定に Redis を書いている場合は、起動時にエラーになります。ただし `redis_url` と一緒に書いた `cache_kwargs.sentinel_nodes` は、LiteLLM と同じく URL の Redis につなぎ、警告を出します。
- `general_settings.coordination_redis`。起動時に警告して読みません。
- ヘルスチェックの状態。

## ストリームの途中の失敗

LiteLLM と同じく、ストリームが始まってから失敗した呼び出しもリトライ・フォールバックします。

### 出力の前

リトライかフォールバックの余地がある間は、最初の出力（Responses API はライフサイクル以外のイベント、Messages API は `content_block_delta`）までイベントを保留します。その前の失敗（上流のエラーイベントのうち 429・5xx・ステータス不明のもの、接続の切断）は、送る前に断られたのと同じくリトライ・フォールバックし、クライアントには引き継いだ先のストリームだけが届きます。Messages API の `ping` は、保留しているフレームがないとき（フォールバック先では常に）すぐ送ります。Bedrock のストリームの例外は、LiteLLM と同じく最初のイベントより後なら引き継ぎません。すべて失敗したときは、Responses API は保留していたイベントと `response.failed`、Messages API は JSON のエラー（529 など）を返します。引き継いだ先が HTTP のエラーで断ったときは、LiteLLM と同じく切れたストリームの失敗を返します（`x-litellm-attempted-fallbacks` は切れた試行のもの）。`ping` を送った後（応答はもう始まっています）に失敗したときは、保留していたフレームを捨てて `error` イベントで終えます。

### Responses API でテキストを出した後

上流のエラーイベント（429・5xx・ステータス不明。相互変換の経路では接続の切断とタイムアウトも）で切れたら、まだ試していないフォールバック先に「途中で切れた応答の続きを書く」よう頼みます。入力に、それまでのテキストを assistant のメッセージとして、続きを頼む文を user のメッセージとして足し（文面は LiteLLM と同じ。assistant の先頭を書かせられる Claude では頼む文を付けません）、`max_output_tokens` などの上限は出したトークン数だけ減らします。クライアントには 1 本のストリームとして続け（`sequence_number` は続きの番号、継ぎ目の空白の重なりは除き、最後の usage は切れた分を足します）、上流のエラーイベントは流しません。ツール呼び出しの後、`json_schema` などで出力の形を決めている、`tool_choice` で呼び出しを強いている、テキストを出していない、のどれかなら続けず、`response.failed`（上流のエラーに `code` があれば `provider_specific_fields` に入れます）で終えます。ネイティブの経路での接続の切断も同じです。続きを頼んだ先がストリームでなく応答したときは、続けられないので次のフォールバック先に移ります（どこも続けられなければ、その失敗の `response.failed` で終えます）。ログは[ログ](#ログ)のとおりです。

### Messages API で出力の後

続けず、上流の `error` イベントをそのまま流します。

## ログ

ルーターを通った呼び出しも、LiteLLM と同じ件数と形で記録します。

- Responses API: 呼び出しの最初の失敗だけを、失敗した時点で記録します。リトライかフォールバックで応答できたときはその成功も記録します（`model_group` は応答したグループ）。すべて失敗したときは最初の失敗の 1 件だけです。
- Messages API: ストリームが始まる前の失敗（エラー応答など）は最初の 1 件だけ、ストリームの失敗は試行ごとに記録します。
- ストリームの失敗のクラス: Responses API のストリームが上流のエラーで切れたときは `MidStreamFallbackError`（`error_code` は上流のエラーのステータス）、Messages API で本文の前に切れたときは `InternalServerError`（500）です。接続が切れたときは `ReadError`、止まったときは `ReadTimeout` で、`error_code` と `llm_provider` は空です。相互変換の経路で変換先が返したエラーは、そのエラーのクラスです。
- ストリームの失敗の usage: 上流のストリームの開始が報告した入力トークン数と、それまでに生成したテキストとツール引数のトークン数です。開始が入力を報告しない Responses API のストリームでは、LiteLLM と同じくリクエストから見積もります（何も生成していなければ usage はありません）。
- 続けたストリームは、最初に切れた分だけを失敗として記録します。続きを書いたフォールバック先の成功は、そのとき送ったリクエストのパラメータ（減らした `max_output_tokens` など）で記録します。
- 失敗の記録は `stream` を付けず、`model_parameters` にルーターの項目（`fallbacks`・`num_retries` など）を載せません。429 とコンテキスト長超過の `error_code` はステータスです。デプロイメントを選べなかった呼び出し（すべてクールダウン中など）は `RouterRateLimitError` で、`custom_llm_provider` と `api_base` は空です。

## まだ対応していないもの

`cost-based-routing`・`usage-based-routing`・`provider-budget-routing` などほかの `routing_strategy`（起動時にエラー）。
