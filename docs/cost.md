# コスト集計と上限

呼び出しのコストを LiteLLM の `completion_cost` と同じ計算で求め、コールバックのログ（StandardLoggingPayload の `response_cost` と `hidden_params.response_cost`）に記録します。さらに、クライアントがヘッダで指定した「コストキー」の単位でコストを集計し、上限を超えた単位の呼び出しを止めます。

## 単価

LiteLLM のモデルコストマップを同梱しています（`pkg/domain/cost/model_prices_gen.json`。OpenAI / Anthropic / Bedrock / Azure の行のみ）。取り込むのは LiteLLM の main のコストマップで、どのコミットのものかは `pkg/domain/cost/testdata/gen/litellm.env` で固定しています。毎週（月曜）、GitHub Actions（`.github/workflows/cost-map.yml`）が main のコストマップから作り直し、同梱のものと違えば PR を作ります（[コストマップの更新](development.md#コストマップの更新)）。デプロイメントの `litellm_params` / `model_info` に `input_cost_per_token`・`output_cost_per_token`・`cache_read_input_token_cost` などを書くと、コストマップの代わりにその単価を使います（`litellm_params` 優先）。

## コストマップの上書き

`general_settings.cost_map` に、LiteLLM のコストマップと同じ形式の行を書くと、同梱のコストマップに重ねます。ファイルのパス（JSON。名前が `.yaml` / `.yml` なら YAML。相対パスは作業ディレクトリから）でも、行をそのまま書いても構いません。LiteLLM の `register_model` と同じく、既にある行は書いたフィールドだけを置き換え（ほかのフィールドは同梱のまま）、ない行は追加します。追加する行には `litellm_provider`（`openai` / `anthropic` / `bedrock` / `bedrock_converse` / `azure`）が必要です。契約価格や、まだコストマップに無いモデルに使います（デプロイメントの単価のほうが優先です）。書いた `max_output_tokens` は、complexity router の[出力の上限](auto-router.md#送り先の呼び出し)にも使います。

```yaml
general_settings:
  cost_map:
    gpt-4o:                      # 同梱の行の入力単価だけを置き換える
      input_cost_per_token: 0.000002
    my-finetuned-model:          # 同梱に無いモデルを追加する
      litellm_provider: openai
      input_cost_per_token: 0.000003
      output_cost_per_token: 0.000012
  # cost_map: ./prices.json      # ファイルにしてもよい
```

## 計算

モダリティ別のトークン単価（テキスト・音声・画像・動画の入力と出力、推論、モダリティ別のキャッシュ読み取りと明示キャッシュ（`cache_type: ephemeral`）、5 分 / 1 時間 / 30 分 / 12 時間のキャッシュ書き込み。単価の無いモダリティは LiteLLM と同じくテキストの単価で計算）、サービスティア（`priority` / `flex` など。応答が示したティアを優先）、プロンプト長の段階（`_above_200k_tokens` など）、Anthropic の `fast` と地域（`inference_geo`）、Bedrock の地域（`inference_geo`）とデプロイメントの `aws_region_name` のリージョン別単価（`bedrock/us-east-1/...` の行があればそれを使う）、OpenAI のデータレジデンシー（`eu.api.openai.com` など）の割増、Web 検索の回数課金に対応しています。プロバイダが usage に自分でコストを書いてきたとき（`usage.cost`。数値か `total_cost` を持つオブジェクト）は、LiteLLM と同じくその値を使います（デプロイメントが単価を設定しているときを除く）。モデル名はデプロイメントの `base_model`（`model_info` のもの。Chat Completions では `litellm_params` のものが先）、応答のモデル名（変換なしのとき）、上流のモデル名の順に探します。価格の分からないモデルのコストは 0 です。応答キャッシュのヒットのログの `saved_cache_cost` は、LiteLLM と同じく `litellm_params` の `base_model` を見ずに計算します（[ヒットの請求](cache.md#ヒットの請求)の額には使います）。

## 割引・マージン

LiteLLM と同じく `litellm_settings.cost_discount_config`（プロバイダ、または `プロバイダ/モデルのパターン` ごとの割引率）と `cost_margin_config`（プロバイダごと、または `global` のマージン。数値なら率、`{percentage, fixed_amount}` なら率と固定額）を、割引→マージンの順に適用します。集計・ログ・ヘッダのコストは適用後の値です。

```yaml
litellm_settings:
  cost_discount_config:
    openai: 0.05            # OpenAI は 5% 引き
    openai/gpt-5*: 0.1      # gpt-5 系は 10% 引き（完全一致 → 最も具体的なパターン → プロバイダの順）
  cost_margin_config:
    anthropic: 0.1          # Anthropic は 10% 上乗せ
    global: {percentage: 0.05, fixed_amount: 0.0001}
```

## 内訳

LiteLLM と同じく、価格の分かったストリーミングでない応答には `x-litellm-response-cost`（適用後のコスト）と `x-litellm-response-cost-{original,discount-amount,margin-amount,margin-percent,input,output,cache-read,cache-creation,reasoning,tool-usage}` ヘッダを付けます。ストリームはコストが決まる前にヘッダを送るため、LiteLLM と同じく内訳がすべて `0.0` のヘッダ（`x-litellm-response-cost` 自体は無し）を付け、Responses API では最後のイベント（`response.completed` など）の `usage.cost` にコストを書きます。失敗した呼び出しには `x-litellm-response-cost: 0` を付けます。ログには `cost_breakdown` を記録します（価格の分からない成功はすべて 0、失敗は `null`）。

## 検証

LiteLLM の `completion_cost` で計算したゴールデン（`pkg/domain/cost/testdata`、217 ケース）とビット単位で一致することをテストしています。生成方法は `pkg/domain/cost/testdata/gen/golden.py` の冒頭にあります。

## コストキーのヘッダ

クライアントは集計の単位を次のヘッダで指定します。

```http
x-meteor-cost-keys: project,session
x-meteor-cost-project: proj-a
x-meteor-cost-session: s-123
```

`x-meteor-cost-keys` にキーをカンマ区切りで並べ、各キーの値を `x-meteor-cost-<キー>` で送ります。呼び出しのコストは `(project, proj-a)` と `(session, s-123)` のそれぞれに加算されます。

- キーは英小文字・数字・`-`・`_`（大文字は小文字として扱います）、値は 255 文字までです。キーを並べたのに値のヘッダがなければ 400 にします（意図した上限をすり抜けないように）。
- ヘッダ名は `general_settings.cost_keys_header`（既定 `x-meteor-cost-keys`）と `general_settings.cost_header_prefix`（既定 `x-meteor-cost-`）で変えられます。

## 仮想キーへの紐付け

ヘッダはクライアントが自由に書けるので、上限を逃れられては困る単位は仮想キーの `metadata` に固定できます（`/key/generate`・`/key/update`）。

```json
{"metadata": {"cost_scopes": {"team": "t1"}, "cost_header_keys": ["session"]}}
```

- `cost_scopes`: そのキーの呼び出しは、ヘッダに何が書いてあっても必ずこの単位に加算し、上限を確かめます。ヘッダで同じキーに別の値を書いた呼び出しは 403（`auth_error`）で断ります（同じ値なら問題ありません）。
- `cost_header_keys`: ヘッダで指定してよいキーの一覧です。ほかのキーを書いた呼び出しは 403 です。省くとどのキーでも指定でき、`[]` なら何も指定できません。
- 読めない値（`cost_scopes` がオブジェクトでない、値が空文字列など）はキーの作成・更新時に 400（`param: metadata`）にします。

## 上限と集計の保存

上限は master key で `/cost/*` から設定します。`database_url` があれば DB（テーブル `cost_limits` / `cost_spends`）に、なければプロセスのメモリに保存します（再起動で消えます）。

- プロキシが集計に渡すのは、呼び出しごとの記録だけです。記録の中身は、API、デプロイメント（と、その単価の設定）、呼び先、レスポンスの usage・モデル名・サービスティア・Web 検索の回数で、プロンプトや応答の本文は含みません（`cost.Record`）。価格を計算するのは集計の側（キューを読むプロセス）で、`litellm_settings` の割引・マージンを使い、プロキシがヘッダとログに書くのと同じ計算をします。
- 集計の書き込みはレスポンスを待たせません。記録はそのままプロセスのメモリに積み、バックグラウンドで約 1 秒ごとにセッション（[集計のキュー](#集計のキュー)の「バッチとセッション」）ごとのバッチにまとめてキューに送ります。キューを読むプロセスが価格を計算して DB に加算します（`spend = spend + x` の加算なので、複数のプロセスから書いても失われません）。`general_settings.cost_queue` を設定しなければ、キューはプロセスの中のもので、同じプロセスの goroutine が読んで DB に書きます（このときはそのプロセスの分しか書かないので、外のキューのようにワーカーを分けて増やすことはできません）。設定すると Redis・SQS・SNS・Kafka に送ります（[集計のキュー](#集計のキュー)）。送れない（書けない）ときはバッチを残して次回に同じ ID で送り（書き）、シャットダウン時にも書き出します。
- 呼び出しの前に、各単位の DB の集計が `max_budget` に達していないか確かめます。上限と集計は単位ごとに 5 秒キャッシュします（上限の変更や、プロセスの中のキューからそのプロセスが書いた集計は、そのプロセスにはすぐ反映）。まだ DB に書いていない分は数えず、確かめる側は書き込みも待ちません。集計は非同期なので、上限は厳密ではなく、書き込みとキャッシュの読み直しまでの間（約 1 秒 + 最大 5 秒、外のキューではさらにキューを読むプロセスの遅れの分）に通った呼び出しの分だけ超えることがあります。DB が遅くても呼び出しは待たされません。DB を読めないときは呼び出しを止めずにエラーを記録します。
- メモリに持つのは、まだ送っていない記録と、単位ごとのキャッシュだけです（プロセスの中のキューでは、送ってまだ書いていない記録も）。キャッシュは切れたら捨てるので、セッション ID のように値が増え続けるキーでもメモリは増え続けません。まだ送っていない記録は 10 万件まで（プロセスの中のキューもそれとは別に 10 万件まで）で、キューや DB に長く書けずに超えたときは、古いものから捨ててエラーを記録します（捨てた分は集計から漏れます）。
- `POST /cost/spend/reset` は集計を 0 に戻し、その時刻を記録します（`cost_spends.cleared_at`）。リセットより前に作られたバッチは、キューから遅れて届いても加算しません。リセットの前に、そのプロセスがまだ送っていない記録をバッチにして送るので、その分も加算されません（ほかのプロセスがリセットの前に受けて、リセットの後にバッチにした分は加算されます）。
- 上限に達した単位の呼び出しは、LiteLLM の `BudgetExceededError` と同じく 400（Responses API では `type: budget_exceeded`、Messages API では `invalid_request_error`。メッセージは `Budget has been exceeded! ...`）で断り、失敗としてログに記録します。上流には送りません。
- `budget_duration`（`30d`、`1mo`、`daily` など）を付けると、その単位の最初の支出から期間ごとに集計を 0 に戻します。

| メソッドとパス | 内容 |
| --- | --- |
| `POST /cost/limit/set` | 上限を設定（`key`、`value`、`max_budget`（USD）、`budget_duration`）。`value` を省くとそのキーのすべての値の既定の上限（個別の上限がある値はそちらを優先） |
| `POST /cost/limit/delete` | 上限を削除（`key`、`value`） |
| `GET /cost/limit/list` | 上限の一覧（`key`、`value`、`page`、`size`） |
| `GET /cost/spend/info?key=...&value=...` | 単位の集計・適用される上限・残り（`remaining_budget`）・次のリセット時刻 |
| `GET /cost/spend/list` | 集計の一覧（`key`、`value`、`page`、`size`） |
| `POST /cost/spend/reset` | 単位の集計を 0 に戻す（`key`、`value`） |

```sh
curl -s localhost:4000/cost/limit/set -H "Authorization: Bearer $MASTER_KEY" \
  -d '{"key": "project", "value": "proj-a", "max_budget": 50, "budget_duration": "30d"}'
```

## 集計のキュー

`general_settings.cost_queue` を設定すると、プロキシは呼び出しの記録のバッチをキューに送り、キューを読むプロセスが価格を計算して DB に書きます。キューに載るのは記録だけで、金額は載りません（LocalJev 方式の System One の呼び出しは例外で、中の chat の金額を計算済みで載せます。[System One](systemone.md)）。DB の負荷や障害をプロキシから切り離し、多数のプロキシの書き込みを少数のワーカーにまとめられます。DB（`database_url`）が必要です。

```yaml
general_settings:
  master_key: os.environ/MASTER_KEYS
  database_url: os.environ/DATABASE_URL
  cost_queue:
    type: redis                 # redis / sqs / sns / kafka
    redis_url: os.environ/REDIS_URL
    # consume: false            # このプロキシはキューに送るだけにし、meteor-llm cost-worker が書く
```

| `type` | 送り方と読み方 | 設定 |
| --- | --- | --- |
| `redis` | Redis Stream に `XADD`（`MAXLEN ~ 1000000`）し、コンシューマグループで読む。書いたエントリは `XACK` して `XDEL` する。1 分以上 ACK されないエントリ（止まったプロセスが読んだもの）は `XAUTOCLAIM` で引き取る | `redis_url`（`redis://` / `rediss://`）、`stream`（既定 `meteor-llm-cost-spends`）、`group`（既定 `meteor-llm`） |
| `sqs` | SQS のメッセージ。書いたら削除し、書けなければ可視性タイムアウトの後にもう一度届く。メッセージグループ（`MessageGroupId`）はバッチのグループ（セッション、無ければバッチ ID）で、標準キューでも FIFO キュー（`.fifo`）でも公平キューとして働く。FIFO キューではバッチ ID を重複排除 ID にする | `queue_url`、`endpoint_url`、`aws_region_name`、`aws_access_key_id` / `aws_secret_access_key` / `aws_session_token`、`aws_profile_name`、`aws_role_name` / `aws_session_name` / `aws_external_id`（省略時は AWS SDK の既定の認証情報） |
| `sns` | SNS トピックに Publish し、トピックを購読した SQS キュー（`queue_url`）から読む。Raw message delivery の有無はどちらでもよい。メッセージグループ（`MessageGroupId`）は `sqs` と同じくバッチのグループで、標準トピックでは購読した SQS の公平キューに、FIFO トピック（`.fifo`）では順序と重複排除（バッチ ID）に使われる | `topic_arn`、`queue_url`（`consume: false` のプロキシでは不要。`meteor-llm cost-worker` には必要）、ほかは `sqs` と同じ |
| `kafka` | トピックにバッチのグループ（セッション、無ければバッチ ID）をキーにしたレコードを送り（`acks=all`。同じセッションのバッチは同じパーティションに入る）、コンシューマグループで読む。オフセットは DB に書いてからコミットする。書けないレコードがあると、そのパーティションだけを止めて少し待ってからやり直し（パーティションの中の順序は保つ）、ほかのパーティションはそのまま読み続ける | `brokers`（リストかカンマ区切り）、`topic`（既定 `meteor-llm-cost-spends`）、`group`（既定 `meteor-llm`）、`sasl_mechanism`（`PLAIN` / `SCRAM-SHA-256` / `SCRAM-SHA-512`）、`sasl_username` / `sasl_password`、`tls` |

- **読むプロセス**: `consume` を省くか `true` にすると、プロキシ自身もキューを読んで DB に書きます。`consume: false` のプロキシは送るだけです。そのときは `meteor-llm cost-worker` を同じ設定で動かします（プロキシと一緒に動かしても構いません）。ワーカーは設定の `litellm_settings`（割引・マージン）で価格を計算するので、プロキシと同じ設定にしてください。ワーカーは `--port` で `/health/liveliness` と `/health/readiness` を提供し、キューの読み取りがエラーで止まったときは、再起動されるように両方とも 503 を返します。
- **バッチとセッション**: バッチは 1 つのセッションの記録だけをまとめます。セッションは LiteLLM の `get_chain_id_from_headers` と同じ順にヘッダから読みます（`x-litellm-trace-id`、`x-litellm-session-id`、Claude Code の `x-claude-code-session-id` などの `x-<vendor>-session-id`、Codex の `session-id` / `thread-id`、`x-session-id`）。セッションの無い呼び出しは、それだけで 1 つのバッチにします。メッセージをグループに分けるキューでは、セッション（無ければバッチ ID）をグループにします（SQS・SNS の `MessageGroupId`、Kafka のレコードのキー。Redis Stream にはグループがありません）。1 つのバッチの記録は 128 KiB までで、超える分は別のバッチにします。
- **一度だけ数える**: どのキューも「少なくとも 1 回」届けるので、同じバッチが 2 回届くことがあります。DB にはバッチ ID を記録し（テーブル `cost_batches`）、加算と同じトランザクションで書くので、何回届いても 1 回だけ数えます。ID は 14 日（SQS がメッセージを保持する最長期間）残して消します。
- **上限の確認**: 上限の確認に数えるのは DB の集計だけです。キューに送ってまだ書かれていない分は、送ったプロセスでも数えません。反映されるのは DB に書かれ、キャッシュ（5 秒）が切れてからです。
- **リセット**: リセットの時刻より前に作られたバッチは、キューから遅れて届いても加算しません（[上限と集計の保存](#上限と集計の保存)の `POST /cost/spend/reset`）。
- 読めないメッセージ（バッチでないもの）はログに出して捨てます。
- **バッチの版**: バッチは、載せた記録を読める一番古い版で送ります。計算済みの金額（LocalJev 方式の呼び出しの chat の分）を載せたバッチだけが版 2 で、ほかは版 1 です。計算済みの金額を持つ呼び出しは、同じセッションでもほかの呼び出しとは別のバッチにします。版 2 を知らない古いワーカー・プロキシは、版 2 のバッチを読めないメッセージとしてログに出して捨てます（金額を落として数えることはしません）。捨てるのはその呼び出しの分だけで、ほかの呼び出しは版 1 のバッチで数えます。System One（TypeSafe・LocalJev 方式）を使い始める前に、キューを読むプロセス（`meteor-llm cost-worker` と `consume` のプロキシ）を先に新しくしてください。TypeSafe の呼び出しのバッチは版 1 ですが、古いプロセスの単価表には `typesafe/jev-*` の行がないため、`usage.cost` のない答えを 0 と数えます。捨てたバッチや 0 と数えたバッチは、あとで読む側を新しくしても数え直しません。読む側を古い版へ戻すときは、次の順に進めてください。(1) System One の呼び出しを止めます。(2) 処理中の呼び出しが終わり、どのプロキシも手元の記録を送り終えるのを待ちます（プロキシは記録を 1 秒ごとと、終了するときに送ります）。(3) キューに残るバッチを新しいプロセスで読み終えます。版 2 のバッチだけでなく、TypeSafe の呼び出しを載せた版 1 のバッチも含みます。(4) そのあとで古い版に戻します。

## 集計する呼び出し

- プロバイダが課金した応答は、ガードレールやコールバック（`async_post_call_success_hook`）が断ってクライアントに返さなかったときも集計します（ログは LiteLLM と同じく失敗として記録します）。
- Responses API のストリームが途中で切れてフォールバック先が続きを書いたとき（[ルーターのストリームの途中の失敗](router.md#ストリームの途中の失敗)）は、切れたデプロイメントが生成した分も、その usage（なければ受け取ったテキストのトークン数）から計算して集計します。`background: true` のレスポンスは切れてもプロバイダで生成が続くので、LiteLLM と同じく、切れたときには集計せず、あとの取得で完了したと分かったときに全体を 1 回だけ集計します。
- 応答キャッシュのヒットはプロバイダに払わないので、LiteLLM と同じくコスト 0 で集計しません。`general_settings.cache_hit_cost_ratio` を設定すると、プロバイダが答えた場合の額にその倍率を掛けた額を付けて集計します（[応答キャッシュのヒットの請求](cache.md#ヒットの請求)）。
- 保存したレスポンスの取得・削除・キャンセル・`input_items` は、LiteLLM と同じく課金しない呼び出しとして扱い、コストは 0 です。ただし `background: true` のレスポンスは、LiteLLM と同じく、終わったレスポンス（`status` が `completed` / `failed` / `cancelled` / `incomplete`）の取得の応答から価格を計算し、集計はレスポンスごとに 1 回だけにします（処理中の取得は、応答に使用量があってもコスト 0 です。重複の判定はプロセスごとなので、同じレスポンスを複数のプロセスから取得するとそれぞれで 1 回ずつ数えます）。集計の単位は取得のヘッダ（とキーの紐付け）で決まり、ヘッダが不正なら通常の呼び出しと同じく 400 / 403 で断ります。

## クライアントが途中で切断したとき

エージェントがリクエストを中断しても、プロバイダは応答を最後まで生成して課金します。そのため meteor-llm は、クライアントが切断しても上流への呼び出しを取り消さず、ストリームは誰にも送らずに最後まで読み、応答全体の usage からコストを計算して集計します（ログはクライアント起因の失敗として、そのコスト付きで記録します）。LiteLLM は切断で上流を閉じ、何も記録しません。
