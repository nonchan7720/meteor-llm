# meteor-llm

軽量 LLM proxy。[LiteLLM Proxy](https://github.com/BerriAI/litellm) の **LLM proxy・ガードレール・コールバック** を Go に移植したもので、LiteLLM の `config.yaml` をそのまま（対応範囲内で）読めます。

- **LLM proxy**: OpenAI Responses API と Anthropic Messages API をプロバイダ（OpenAI・Anthropic・AWS Bedrock・Azure OpenAI）へ転送します。
- **ガードレール**: LiteLLM のガードレール I/F（`pre_call` / `during_call` / `post_call`、`default_on`、リクエストごとの `guardrails`）と、AWS Bedrock Guardrails。
- **コールバック**: LiteLLM の CustomLogger と StandardLoggingPayload、`generic_api` / `datadog` / `s3`（`s3_v2`）/ `otel`。

## インストール

[GitHub Releases](https://github.com/nonchan7720/meteor-llm/releases) に Linux / macOS / Windows（amd64・arm64）のバイナリがあります。コンテナイメージは `ghcr.io/nonchan7720/meteor-llm`（linux/amd64・linux/arm64）です。

```bash
docker run --rm -p 4000:4000 -v "$PWD/config.yaml:/config.yaml:ro" \
  ghcr.io/nonchan7720/meteor-llm:latest proxy -c /config.yaml
```

- **イメージ:** [distroless](https://github.com/GoogleContainerTools/distroless) の static をベースにしています。シェルはなく、nonroot ユーザーで動きます。既定のコマンドは `proxy` です。
- **タグ:**
  - リリースごとに `X.Y.Z`・`X.Y`・`latest` を付けます。
  - `main` への push ごとに開発版 `X.Y.Z-dev.g<commit>` も出します（`latest` は付けません）。
- **ライセンス表記:** アーカイブとイメージ（`/usr/share/doc/meteor-llm/`）には、`LICENSE` と、同梱する Go モジュールのライセンスをまとめた `THIRD_PARTY_NOTICES.md` を入れています。
- **バージョン:** `meteor-llm version`（または `--version`）で表示します。

## 使い方

```bash
mise run build
CONFIG_FILE_PATH=config.example.yaml ./bin/meteor-llm proxy            # LLM proxy（:4000）
./bin/meteor-llm guardrail serve -c config.example.yaml --port 4001     # ガードレール専用サーバー
./bin/meteor-llm cost-worker -c config.example.yaml --port 4002         # 集計のキューを DB に書くワーカー
```

| コマンド | 内容 |
| --- | --- |
| `meteor-llm proxy` | LLM proxy。ガードレール・コールバック・`/guardrails/apply_guardrail` を含む |
| `meteor-llm guardrail serve` | 設定したガードレールだけを `/guardrails/apply_guardrail` で提供（モデルの転送はしない） |
| `meteor-llm cost-worker` | `general_settings.cost_queue` のキューからコストの集計を読み、DB に書く（提供するのはヘルスチェックだけ）。「集計のキュー」を参照 |

共通フラグ: `--config` / `-c`（省略時は `CONFIG_FILE_PATH`）、`--host`（既定 `0.0.0.0`）、`--port`（既定 `4000`）、`--log-level`（`debug` / `info` / `warn` / `error`）。ログは標準エラーに JSON で出力します。SIGINT / SIGTERM でグレースフルに停止し、処理中のリクエストを最大 30 秒待ってから（終わらないストリームはそこで切ります）、別に最大 30 秒かけてコールバックのキューを送り切ります。2 回目のシグナルですぐに終了します。DB の障害などプロキシ自身が説明しないエラーは、クライアントには `Internal Server Error` だけを返し、詳細はログに出します。

### エンドポイント

| メソッドとパス | 内容 |
| --- | --- |
| `POST /v1/responses`（`/responses` も可） | OpenAI Responses API。ストリーミング対応 |
| `GET` / `DELETE /v1/responses/{id}`、`POST /v1/responses/{id}/cancel`、`GET /v1/responses/{id}/input_items` | レスポンス ID を作ったデプロイメントへ転送 |
| `GET /v1/models` | 設定したモデル名の一覧 |
| `POST /v1/messages` | Anthropic Messages API。ストリーミング対応 |
| `POST /v1/messages/count_tokens` | Anthropic のトークン数計測 |
| `POST /guardrails/apply_guardrail`（`/apply_guardrail` も可） | ガードレールを単体で適用 |
| `GET /health/liveliness`、`GET /health/readiness` | ヘルスチェック |
| `/key/*` | 仮想キーの管理（下記） |
| `/cost/*` | コスト上限の設定と集計の参照（下記） |

認証は LiteLLM と同じく `x-litellm-api-key`、`Authorization`（`Bearer` / `Basic` / AWS SigV4 の `Credential=`）、`API-Key`、`x-api-key`、`x-goog-api-key`、`Ocp-Apim-Subscription-Key` の順にキーを読みます。空のヘッダはないものとして扱います。キーがない・形式が違う・見つからない・期限切れ・停止中の 401 は、メッセージ・`type`・`param` とも LiteLLM と同じです。`master_key` が未設定ならすべてのリクエストを通します（起動時に警告）。

### 仮想キー

`general_settings.database_url`（または環境変数 `DATABASE_URL`）を設定すると、master key に加えて DB に保存した仮想キーで認証できます。DB は ent で SQLite（`sqlite://path` / `file:path`）、MySQL（`mysql://user:pass@host:3306/db`）、PostgreSQL（`postgresql://user:pass@host:5432/db`）に対応し、起動時にスキーマを作成・移行します。

- SQLite は WAL・書き込みロックの先取り（`_txlock=immediate`）・`busy_timeout` 5 秒で開くため、同時に書き込んでも `SQLITE_BUSY` になりません。`sqlite://:memory:` は 1 接続で開きます（接続ごとに別の DB になるため）。
- LiteLLM が Prisma に渡す PostgreSQL の URL をそのまま使えます。`schema=` は `search_path` にして、スキーマがなければ作成します。`connection_limit=` は接続数の上限、`pgbouncer=true` はプリペアドステートメントを使わない設定、`sslcert=`（Prisma ではサーバーの CA 証明書）は `sslrootcert` に読み替えます。`pool_timeout` / `socket_timeout` / `statement_cache_size` / `sslaccept` は無視します。PKCS#12 の `sslidentity` には対応していません。
- MySQL では時刻をマイクロ秒まで、`key_alias` / `user_id` / `team_id` を大文字と小文字を区別して保存します（LiteLLM の PostgreSQL と同じ）。
- URL として読めない値（`user:pass@tcp(host:3306)/db` のような Go の DSN など）はパスワードを含む可能性があるため、エラーに表示しません。

`master_key` なしで `database_url` を設定すると起動時にエラーになります。

- キーそのものは保存せず、LiteLLM と同じ SHA-256（hex）だけを保存します（テーブル `api_keys`）。
- キーの `key_alias` / `user_id` / `team_id` は、ログ（StandardLoggingPayload の `metadata.user_api_key_alias` など）に記録されます。master key の呼び出しは `user_id` が `default_user_id` です。
- モデル制限・予算・レート制限・チームは持ちません。これらの項目を指定したリクエストは 400 にします（`rpm_limit: 0` や `max_budget: 0` も「上限なし」ではなく上限なので同じく 400。既定が 0 の `spend: 0` だけは受け付けます）。LiteLLM は存在しないチームの `team_id` を持つキーを拒否しますが、ここではチームを確かめません。
- `key_alias` / `user_id` / `team_id` は 255 文字までです（超えると 400）。master key と同じ値のキーは作れません（400）。
- 削除したキーの記録は残しません（`GET /key/list?status=deleted` は常に空です）。

キーは master key で LiteLLM と同じエンドポイントから管理します。仮想キーは自分の `/key/info` だけを読めます（ほかは LiteLLM と同じ 401 / 403）。`key` 引数はキーそのもの（`sk-...`）でもそのハッシュでも構いません。応答の形（項目・時刻の書式・`null`）とエラー（FastAPI と同じ 422 の `detail` を含む）は LiteLLM に合わせ、LiteLLM の Docker イメージとの差分テスト（`test/compat`）で確かめています。

| メソッドとパス | 内容 |
| --- | --- |
| `POST /key/generate` | キーを発行。`key_alias`、`user_id`、`team_id`、`metadata`、`duration`（`30s` / `10m` / `2h` / `30d` / `1w` / `1mo` / `daily` など。省略で無期限）、`blocked`、`key`（`sk-` で始まる 16 文字以上の任意のキー。省略で生成）。キーそのものは応答の `key` でこのときだけ返します。すでにあるキーを指定すると 400 です（LiteLLM は上書きします） |
| `POST /key/update` | `key`（または `key_alias`）で指定したキーの上記の項目を変更。`duration` は今からの期間で、`null` か `"-1"` で無期限、`""` で変更なし |
| `POST /key/delete` | `keys`（なければ `key_aliases`）のキーを削除。ひとつも見つからなければ 404 |
| `GET /key/info?key=...` | キーの情報と `status`（`active` / `expired` / `revoked`）。`key` を省くと呼び出したキー自身 |
| `GET /key/list` | キーの一覧（`page`、`size`、`user_id`、`team_id`、`key_alias`、`substring_matching`、`key_hash`、`search`、`status`、`expires`、`sort_by`、`sort_order`、`return_full_object`） |
| `POST /key/block`、`POST /key/unblock` | キーの停止と再開 |

`models`・`max_budget`・`tpm_limit` など、ここで扱わない制限を指定したリクエストは 400 にします（指定が黙って無視されないように）。

```sh
curl -s localhost:4000/key/generate -H "Authorization: Bearer $MASTER_KEY" \
  -d '{"key_alias": "ci-bot", "user_id": "alice", "duration": "30d"}'
```

### コスト集計と上限

呼び出しのコストを LiteLLM の `completion_cost` と同じ計算で求め、コールバックのログ（StandardLoggingPayload の `response_cost` と `hidden_params.response_cost`）に記録します。さらに、クライアントがヘッダで指定した「コストキー」の単位でコストを集計し、上限を超えた単位の呼び出しを止めます。

- **単価**: LiteLLM のモデルコストマップを同梱しています（`pkg/domain/cost/model_prices_gen.json`。OpenAI / Anthropic / Bedrock / Azure の行のみ）。取り込むのは LiteLLM の main のコストマップで、どのコミットのものかは `pkg/domain/cost/testdata/gen/litellm.env` で固定しています。毎週（月曜）、GitHub Actions（`.github/workflows/cost-map.yml`）が main のコストマップから作り直し、同梱のものと違えば PR を作ります（「開発環境」の「コストマップの更新」）。デプロイメントの `litellm_params` / `model_info` に `input_cost_per_token`・`output_cost_per_token`・`cache_read_input_token_cost` などを書くと、コストマップの代わりにその単価を使います（`litellm_params` 優先）。
- **コストマップの上書き**: `general_settings.cost_map` に、LiteLLM のコストマップと同じ形式の行を書くと、同梱のコストマップに重ねます。ファイルのパス（JSON。名前が `.yaml` / `.yml` なら YAML。相対パスは作業ディレクトリから）でも、行をそのまま書いても構いません。LiteLLM の `register_model` と同じく、既にある行は書いたフィールドだけを置き換え（ほかのフィールドは同梱のまま）、ない行は追加します。追加する行には `litellm_provider`（`openai` / `anthropic` / `bedrock` / `bedrock_converse` / `azure`）が必要です。契約価格や、まだコストマップに無いモデルに使います（デプロイメントの単価のほうが優先です）。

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
- **計算**: モダリティ別のトークン単価（テキスト・音声・画像・動画の入力と出力、推論、モダリティ別のキャッシュ読み取りと明示キャッシュ（`cache_type: ephemeral`）、5 分 / 1 時間 / 30 分 / 12 時間のキャッシュ書き込み。単価の無いモダリティは LiteLLM と同じくテキストの単価で計算）、サービスティア（`priority` / `flex` など。応答が示したティアを優先）、プロンプト長の段階（`_above_200k_tokens` など）、Anthropic の `fast` と地域（`inference_geo`）、Bedrock の地域（`inference_geo`）とデプロイメントの `aws_region_name` のリージョン別単価（`bedrock/us-east-1/...` の行があればそれを使う）、OpenAI のデータレジデンシー（`eu.api.openai.com` など）の割増、Web 検索の回数課金に対応しています。プロバイダが usage に自分でコストを書いてきたとき（`usage.cost`。数値か `total_cost` を持つオブジェクト）は、LiteLLM と同じくその値を使います（デプロイメントが単価を設定しているときを除く）。モデル名はデプロイメントの `base_model`、応答のモデル名（変換なしのとき）、上流のモデル名の順に探します。価格の分からないモデルのコストは 0 です。
- **割引・マージン**: LiteLLM と同じく `litellm_settings.cost_discount_config`（プロバイダ、または `プロバイダ/モデルのパターン` ごとの割引率）と `cost_margin_config`（プロバイダごと、または `global` のマージン。数値なら率、`{percentage, fixed_amount}` なら率と固定額）を、割引→マージンの順に適用します。集計・ログ・ヘッダのコストは適用後の値です。

  ```yaml
  litellm_settings:
    cost_discount_config:
      openai: 0.05            # OpenAI は 5% 引き
      openai/gpt-5*: 0.1      # gpt-5 系は 10% 引き（完全一致 → 最も具体的なパターン → プロバイダの順）
    cost_margin_config:
      anthropic: 0.1          # Anthropic は 10% 上乗せ
      global: {percentage: 0.05, fixed_amount: 0.0001}
  ```

- **内訳**: LiteLLM と同じく、価格の分かったストリーミングでない応答には `x-litellm-response-cost`（適用後のコスト）と `x-litellm-response-cost-{original,discount-amount,margin-amount,margin-percent,input,output,cache-read,cache-creation,reasoning,tool-usage}` ヘッダを付けます。ストリームはコストが決まる前にヘッダを送るため、LiteLLM と同じく内訳がすべて `0.0` のヘッダ（`x-litellm-response-cost` 自体は無し）を付け、Responses API では最後のイベント（`response.completed` など）の `usage.cost` にコストを書きます。失敗した呼び出しには `x-litellm-response-cost: 0` を付けます。ログには `cost_breakdown` を記録します（価格の分からない成功はすべて 0、失敗は `null`）。
- **検証**: LiteLLM の `completion_cost` で計算したゴールデン（`pkg/domain/cost/testdata`、217 ケース）とビット単位で一致することをテストしています。生成方法は `pkg/domain/cost/testdata/gen/golden.py` の冒頭にあります。

#### コストキーのヘッダ

クライアントは集計の単位を次のヘッダで指定します。

```http
x-meteor-cost-keys: project,session
x-meteor-cost-project: proj-a
x-meteor-cost-session: s-123
```

`x-meteor-cost-keys` にキーをカンマ区切りで並べ、各キーの値を `x-meteor-cost-<キー>` で送ります。呼び出しのコストは `(project, proj-a)` と `(session, s-123)` のそれぞれに加算されます。

- キーは英小文字・数字・`-`・`_`（大文字は小文字として扱います）、値は 255 文字までです。キーを並べたのに値のヘッダがなければ 400 にします（意図した上限をすり抜けないように）。
- ヘッダ名は `general_settings.cost_keys_header`（既定 `x-meteor-cost-keys`）と `general_settings.cost_header_prefix`（既定 `x-meteor-cost-`）で変えられます。

#### 仮想キーへの紐付け

ヘッダはクライアントが自由に書けるので、上限を逃れられては困る単位は仮想キーの `metadata` に固定できます（`/key/generate`・`/key/update`）。

```json
{"metadata": {"cost_scopes": {"team": "t1"}, "cost_header_keys": ["session"]}}
```

- `cost_scopes`: そのキーの呼び出しは、ヘッダに何が書いてあっても必ずこの単位に加算し、上限を確かめます。ヘッダで同じキーに別の値を書いた呼び出しは 403（`auth_error`）で断ります（同じ値なら問題ありません）。
- `cost_header_keys`: ヘッダで指定してよいキーの一覧です。ほかのキーを書いた呼び出しは 403 です。省くとどのキーでも指定でき、`[]` なら何も指定できません。
- 読めない値（`cost_scopes` がオブジェクトでない、値が空文字列など）はキーの作成・更新時に 400（`param: metadata`）にします。

#### 上限と集計の保存

上限は master key で `/cost/*` から設定します。`database_url` があれば DB（テーブル `cost_limits` / `cost_spends`）に、なければプロセスのメモリに保存します（再起動で消えます）。

- プロキシが集計に渡すのは、呼び出しごとの記録だけです。記録の中身は、API、デプロイメント（と、その単価の設定）、呼び先、レスポンスの usage・モデル名・サービスティア・Web 検索の回数で、プロンプトや応答の本文は含みません（`cost.Record`）。価格を計算するのは集計の側（キューを読むプロセス）で、`litellm_settings` の割引・マージンを使い、プロキシがヘッダとログに書くのと同じ計算をします。
- 集計の書き込みはレスポンスを待たせません。記録はそのままプロセスのメモリに積み、バックグラウンドで約 1 秒ごとにセッション（下記）ごとのバッチにまとめてキューに送ります。キューを読むプロセスが価格を計算して DB に加算します（`spend = spend + x` の加算なので、複数のプロセスから書いても失われません）。`general_settings.cost_queue` を設定しなければ、キューはプロセスの中のもので、同じプロセスの goroutine が読んで DB に書きます（このときはそのプロセスの分しか書かないので、外のキューのようにワーカーを分けて増やすことはできません）。設定すると Redis・SQS・SNS・Kafka に送ります（「集計のキュー」）。送れない（書けない）ときはバッチを残して次回に同じ ID で送り（書き）、シャットダウン時にも書き出します。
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

#### 集計のキュー

`general_settings.cost_queue` を設定すると、プロキシは呼び出しの記録のバッチをキューに送り、キューを読むプロセスが価格を計算して DB に書きます。キューに載るのは記録だけで、金額は載りません。DB の負荷や障害をプロキシから切り離し、多数のプロキシの書き込みを少数のワーカーにまとめられます。DB（`database_url`）が必要です。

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
- **リセット**: リセットの時刻より前に作られたバッチは、キューから遅れて届いても加算しません（上の `POST /cost/spend/reset`）。
- 読めないメッセージ（バッチでないもの）はログに出して捨てます。

#### 集計する呼び出し

- プロバイダが課金した応答は、ガードレールやコールバック（`async_post_call_success_hook`）が断ってクライアントに返さなかったときも集計します（ログは LiteLLM と同じく失敗として記録します）。
- Responses API のストリームが途中で切れてフォールバック先が続きを書いたとき（「フォールバック」）は、切れたデプロイメントが生成した分も、その usage（なければ受け取ったテキストのトークン数）から計算して集計します。
- 保存したレスポンスの取得・削除・キャンセル・`input_items` は、LiteLLM と同じく課金しない呼び出しとして扱い、コストは 0 です。ただし `background: true` のレスポンスは、LiteLLM と同じくその取得の応答から価格を計算し、集計はレスポンスごとに 1 回だけにします（重複の判定はプロセスごとなので、同じレスポンスを複数のプロセスから取得するとそれぞれで 1 回ずつ数えます）。集計の単位は取得のヘッダ（とキーの紐付け）で決まり、ヘッダが不正なら通常の呼び出しと同じく 400 / 403 で断ります。

#### クライアントが途中で切断したとき

エージェントがリクエストを中断しても、プロバイダは応答を最後まで生成して課金します。そのため meteor-llm は、クライアントが切断しても上流への呼び出しを取り消さず、ストリームは誰にも送らずに最後まで読み、応答全体の usage からコストを計算して集計します（ログはクライアント起因の失敗として、そのコスト付きで記録します）。LiteLLM は切断で上流を閉じ、何も記録しません。

### API 形式の相互変換

どちらの API からもすべてのデプロイメントを呼べます。形式が違うときは LiteLLM と同じく変換します。

- Messages API（`/v1/messages`）で `openai/...` を呼ぶと、OpenAI Responses API に変換して送ります（LiteLLM の `LiteLLMMessagesToResponsesAPIHandler`）。`pkg/domain/translate/messagesbridge`。
- Responses API（`/v1/responses`）で `anthropic/...` を呼ぶと、Chat Completions 形式を経由して Anthropic Messages API に変換します（LiteLLM の Responses → Chat Completions ブリッジと Anthropic の変換）。`pkg/domain/translate/responsesbridge`。

Anthropic に変換したリクエストが beta 機能（構造化出力の `output_format`、web fetch・memory ツールなど）を使うときは、LiteLLM と同じく必要な `anthropic-beta` を付けます。

ストリーミングもイベントごとに変換します。ガードレール・コールバック・ログはクライアントの形式で動きます。上流のエラーはステータスとメッセージをクライアントの形式で返します（変換しない呼び出しでは、上流のエラー応答をステータス・ヘッダ・ボディともそのまま返します）。変換できないリクエストの 400 は、原因の項目が 1 つに決まるとき OpenAI 形式の `param` にその名前を入れます（LiteLLM は `null`）。変換した呼び出しでは次のものを 400 にします。

- Responses → Anthropic の `previous_response_id`。変換したレスポンスはどこにも保存されないので、`/v1/responses/{id}` への操作も 404 です。
- Messages → OpenAI の `stop_sequences`。Responses API に対応するものがないためです（LiteLLM はこの場合 Chat Completions に回します）。
- OpenAI モデルへの `/v1/messages/count_tokens`。

上流の API やモデルに対応するものがないパラメータ（Messages → OpenAI の `top_k`、Responses → Anthropic の `text.verbosity`、サンプリングを廃止したモデルの `temperature` など）は、既定では 400 にします。`drop_params` を有効にすると、LiteLLM と同じくそれらを外して送ります（強制の `tool_choice` に応じられないモデルでは `auto` に下げます）。有効になるのは次のどれかです（上が優先）。

1. `litellm_settings.drop_params: true`、または環境変数 `LITELLM_DROP_PARAMS=true`。すべての呼び出しで外します。
2. リクエストの `drop_params`（`true` / `false`）。上流には送りません。
3. Claude Code（User-Agent が `claude-cli/` / `claude-code/`）、Codex（`codex_cli_rs/` など）、GitHub Copilot Chat（`GitHubCopilotChat/`）からの呼び出し。これらは自分の API のパラメータを付けてくるため、既定で外します。`litellm_settings.drop_params: false` と書くとこの既定はなくなります。
4. デプロイメントの `litellm_params.drop_params`。

`drop_params` を有効にしても、続きを要求する `thread`（`type: continue`）は会話が失われるので 404、Messages → OpenAI の `stop_sequences` は外すと応答が変わる（LiteLLM は Chat Completions に回して効かせる）ので 400 のままです。

レスポンス ID は LiteLLM と同じ形式（`resp_` + base64 のデプロイメント情報）に書き換えるので、`/v1/responses/{id}` は元のデプロイメントへ届きます。`previous_response_id` は、元のデプロイメントが要求されたモデルグループにあればそこへ送り、なければ要求されたグループのデプロイメントへ送ります。LiteLLM では `router_settings.optional_pre_call_checks` に `responses_api_deployment_check` を書いたときの動きで、meteor-llm は常にこうします（LiteLLM の既定はグループ内でランダムに選ぶため、前のレスポンスを持たないデプロイメントに当たることがあります）。

## 設定

[`config.example.yaml`](config.example.yaml) が一通りの例です（テストで読み込みを検証しています）。

- `os.environ/NAME` は環境変数 NAME の値に置き換わります（未設定はエラー）。数値（`timeout` など）や真偽値（`default_on` など）の項目にも書けます。置き換えるのは値だけで、マッピングのキーは置き換えません。
- リスト項目（`master_key`、`callbacks`、`success_callback`、`failure_callback`）はカンマ区切りの文字列も受け付けるので、`master_key: os.environ/MASTER_KEYS`（`MASTER_KEYS=sk-a,sk-b`）のように 1 つの環境変数で複数の値を渡せます。
- `master_key` がなければ `LITELLM_MASTER_KEY`（カンマ区切り可）を使います。`master_key` や `LITELLM_MASTER_KEY` を書いたのに中身が空（空の環境変数など）のときは、全員を通す「master key なし」として扱わず起動時にエラーにします。
- 対応していない設定は起動時に警告します。ただし、アクセスを制限する `general_settings`（`allowed_ips`、`custom_auth`、`enable_jwt_auth`、`litellm_jwtauth`、`enable_oauth2_auth`、`allowed_routes`、`admin_only_routes`、`role_permissions`）は、無視すると締め出すはずの呼び出しを通してしまうため起動時にエラーにします。`model_list` と `guardrails` の各項目の知らないキー（`model_nme` のような綴り間違い）もエラーです。`model_list` は `openai/...`、`anthropic/...`、`bedrock/...`（下記）、`azure/<デプロイメント名>`（下記）です。
- `timeout`（秒）は LiteLLM と同じく、応答ヘッダが届くまでと、本文の読み取り 1 回ごとの上限です。呼び出し全体の上限ではないため、少しずつ届く長いストリームは途中で切れません。`stream_timeout` を書くと、ストリームではそちらを使います。`timeout` のないデプロイメントは `litellm_settings.request_timeout`、なければ環境変数 `REQUEST_TIMEOUT`、なければ 600 秒です。
- ストリームの途中で上流の接続が切れたり、`timeout` を超えて何も届かなくなったりしたときは、LiteLLM と同じく、クライアントの API のエラーイベントでストリームを終えます（Messages API は `error` イベント、Responses API は `response.failed`。タイムアウトは `request_timeout`、それ以外は `server_error` / `api_error`）。
- 上流がストリームの中でエラーを返したとき（Messages API の `error` イベント、Responses API の `response.failed` / `error`）は、クライアントの形式で流したうえで、コールバックには失敗として記録します。LiteLLM は Anthropic のストリームをそのまま流すときだけ成功として記録しますが、meteor-llm はどの経路でも失敗にそろえます。
- `api_key` のないデプロイメントは、LiteLLM と同じく環境変数 `OPENAI_API_KEY`（`openai/...`）/ `ANTHROPIC_API_KEY`（`anthropic/...`）/ `AZURE_OPENAI_API_KEY`・`AZURE_API_KEY`（`azure/...`）のキーを使います。空白だけのキーは未設定として扱います。

### ルーター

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

- 選択: `routing_strategy` は `simple-shuffle`（既定）・`least-busy`・`latency-based-routing`・`usage-based-routing-v2` です。`simple-shuffle` は `weight`、なければ `rpm`、なければ `tpm` の比で、どれもなければ等確率で選びます。`least-busy` はこのプロセスで処理中の呼び出しがいちばん少ないデプロイメントを選び、同数なら設定の順で先のものを選びます（ストリームでない応答は本文を受け取るまで、ストリームは終わるまで処理中に数えます。枠が埋まっていて断られたデプロイメントは、その呼び出しのリトライでは処理中として数えます）。リクエストの `routing_strategy` で LiteLLM と同じくリクエストごとに切り替えられます（`cost-based-routing` と `usage-based-routing` はまだ対応しておらず 400、LiteLLM が受け付けない名前は無視）。`order` を持つデプロイメントがあるグループでは最も小さい `order` だけから選び、それ以上の `order` は順にフォールバックとして使います。クールダウン中のデプロイメントは選びません。
- `latency-based-routing`: 応答を最後まで返した呼び出しの所要秒数を出力トークン数で割った値（出力トークン数がなければ秒数）を、モデルグループとデプロイメントごとに直近 `routing_strategy_args.max_latency_list_size`（既定 10）件覚え、その平均が最も小さいデプロイメントを選びます。`lowest_latency_buffer`（既定 0）を指定すると、最小値 ×（1 + buffer）以内からランダムに選びます。まだ測っていないデプロイメントは 0 とみなすので先に試します。ストリームの呼び出しは、最初のバイトまでの秒数を測ったデプロイメントではその平均（`ttft_percentile` を指定すればそのパーセンタイル）で比べます。タイムアウトした呼び出しは 1000 秒として記録します（1 リクエストで最初の失敗だけ）。デプロイメントの `rpm` / `tpm`（0 は上限なし）は、その分に応答した呼び出しの数とトークン数（`tpm` はリクエストの入力トークンの見積もりを足して）で判定し、どれも超えるなら 429（`rate_limit_error`、`retry-after` は `cooldown_time`）です。測定値は最初の記録から `ttl`（既定 3600 秒）で消えます。
- `usage-based-routing-v2`: デプロイメントごとに 1 分ごとのリクエスト数とトークン数（応答の `usage` の合計）を数え、トークン数が最も少ないもの（同数ならランダム）を選びます。`rpm` に達しているもの、そのトークン数とリクエストの入力トークンの見積もりの和が `tpm` を超えるもの（0 なら上限 0）は選びません。どれも選べなければ 429（`throttling_error`、`llm_provider-retry-after: 60`）で、ほかの 429 と同じくリトライします（クールダウンはしません。デプロイメントが 1 つならリトライの前に 60 秒待ちます）。リクエストだけでグループのどのデプロイメント（クールダウン中も含む）の `tpm` も超える場合は、リトライせずフォールバックだけします。リクエスト数は選んだ後に数え、`rpm` を超えた呼び出しは 429 で断ります。このときデプロイメントはほかの 429 と同じ規則で外し（グループに 1 つだけなら外しません）、外す長さはデプロイメントやリクエストの指定によらず `router_settings.cooldown_time` です。LiteLLM は `rpm` が N のデプロイメントを 1 分に N − 1 回しか選びませんが、meteor-llm は N 回選びます。カウンタは最初の記録から `routing_strategy_args.ttl`（既定 60 秒）で消えます。
- 入力トークンの見積もり（上の 2 方式の `tpm`）: LiteLLM の `token_counter` と同じく cl100k_base で数えます。Responses API は `input` が文字列のときだけその文字列、Messages API は `messages` です（`system` と `tools` は数えません）。画像はインライン（base64 か data URL）の PNG・GIF・JPEG・WebP ならサイズからのタイル数、それ以外（URL・ファイル・読めない画像）は 85 です。ドキュメント、サーバーツールの呼び出しと結果、ツールの追加と削除、LiteLLM が数える chat completions 形式の `image_url` / `file` ブロックも LiteLLM と同じ欄を数えます。LiteLLM が数えられないブロック（未知の種類や `source` のない画像など）を含むリクエストは、LiteLLM と同じく全体を 0 とします。LiteLLM との違いは 3 つです。PDF のドキュメントは、LiteLLM はページを読んで数えますが、meteor-llm は読めない PDF と同じく画像 1 枚分（85）とします。`tool_addition` / `tool_removal` のツール定義（`tool_definition`）は、LiteLLM は関数定義として数えますが、meteor-llm は数えられないブロックとしてリクエスト全体を 0 とします。`detail: "high"` の `image_url` が http(s) の URL のとき、LiteLLM は画像を取得してサイズを読みますが、meteor-llm は取得せず 85 とします。
- 処理中の数・応答時間・トークン数はどの方式で選んだ呼び出しでも記録するので、リクエストの `routing_strategy` で切り替えてもそれまでの呼び出しを使います（`usage-based-routing-v2` のリクエスト数はその方式で選んだ呼び出しだけを数えます）。
- 同時実行数: デプロイメントの `max_parallel_requests`、なければ `litellm_params` の `rpm`、なければ `tpm` / 1000 × 6（最低 1）、なければ `router_settings.default_max_parallel_requests` が、このプロセスで同時に処理できる呼び出しの数です（0 は上限なし）。埋まっていれば待たずに 429（`throttling_error`）で、リトライとフォールバックはほかの 429 と同じです。クールダウンはしません。ストリームでない応答は本文を受け取った時点で枠を返し（LiteLLM と同じ）、ストリームは終わるまで枠を使います（LiteLLM は Responses / Messages のストリームでは始まった時点で枠を返します）。
- リトライ: 回数は最初の失敗で決まります。`retry_policy`（`model_group_retry_policy` にグループの分があればそちら。`RateLimitErrorRetries` など例外クラスごと、404 は `NotFoundErrorRetries`、どれにも当たらなければ `DefaultRetries`）が失敗に当てはまればその回数、なければリクエスト・デプロイメント・`router_settings` の `num_retries`（既定 2）です。リクエストの `num_retries: 0` はポリシーより優先します。リトライするのは 408・409・429・5xx・接続エラー、ほかのデプロイメントがある場合の 401・403 で、コンテキスト長超過や 404 などはリトライしません（ポリシーで回数を決めた場合はこの判定をしません）。リトライ先はグループから選び直し、リトライで解消しないステータスで失敗したデプロイメントだけを外します。待ち時間は LiteLLM と同じく、ほかに使えるデプロイメントがあればすぐ、なければプロバイダの `retry-after`（60 秒以内）か指数バックオフ（0.5 秒から最大 8 秒、`retry_after` 以上）で、最後のリトライが失敗した後にも 1 回待ちます（リトライ 0 回なら待ちません）。
- フォールバック: リトライしても失敗したら、`fallbacks` の先に順に送ります。リストは LiteLLM と同じ書き方で、`{"グループ": ["先", {"model": "先", "temperature": 0}]}` がそのグループの先、`"先"`（グループ名だけ）が全グループの先、`{"*": [...]}` がほかに当てはまらないときの先です（`default_fallbacks` は `"*"` を置き換えます）。先ごとにリトライし、先のグループ自身の `fallbacks` もたどります。一度試した先はもう試しません。`max_fallbacks`（既定 5）はたどる深さの上限で、同じ段の先はすべて試します。先に書いたパラメータ（`temperature` など）はその後の先にも引き継ぎます。コンテキスト長超過は `context_window_fallbacks`、コンテンツポリシー違反は `content_policy_fallbacks` を先に使います（`litellm_settings` に書いても読みます）。リクエストの `fallbacks`・`context_window_fallbacks`・`content_policy_fallbacks`・`num_retries`・`max_fallbacks`・`disable_fallbacks`・`cooldown_time` も LiteLLM と同じく受け付け、上流には送りません（`fallbacks` はグループ名か `{"model": ...}` の並び、またはグループごとのリスト）。すべて失敗したときは最初のグループのエラーを、`order` の段をたどった場合は最後のエラーを返します。`fallback_on_unsupported_params: false` なら、プロバイダの 400・413・422 と対応しないパラメータのエラーはフォールバックしません。ガードレールのブロックはリトライもフォールバックもしません。
- クールダウン: 失敗したデプロイメントは LiteLLM の規則で `cooldown_time`（デプロイメントの `model_info`、リクエスト、デプロイメントの `litellm_params`、プロバイダの `retry-after`、`router_settings`（既定 5 秒）の順）の間外れます。`router_settings.allowed_fails`、`allowed_fails_policy`（`RateLimitErrorAllowedFails` など）、デプロイメントの `model_info.allowed_fails` / `allowed_fails_policy` があれば失敗回数で、なければ 1 分間の失敗率などで決めます（`litellm_settings.allowed_fails` は回数の値にだけ使い、LiteLLM と同じく失敗率の規則から切り替えません）。グループに 1 つしかなくフォールバック先もないデプロイメントは、失敗率の規則か、そのエラーを名指しするポリシーでしか外しません。クールダウンするのは 5xx と 429・401・402・404・408 で、接続エラーや、送る前に meteor-llm が断ったリクエスト（Bedrock が対応しないパラメータなど）では外しません。`disable_cooldowns: true` で無効にできます。グループのデプロイメントがすべて外れている間は、LiteLLM と同じく 429（`all_deployments_in_cooldown`）と `retry-after` を返します。
- 応答ヘッダ: `x-litellm-model-id`（応答したデプロイメント）、`x-litellm-attempted-retries`、`x-litellm-attempted-fallbacks`、リトライしたときは `x-litellm-max-retries`。プロバイダのエラーの `Retry-After` は LiteLLM と同じくクライアントには返しません。
- 複数のデプロイメントがあるグループで `model_info.id` のないものには、モデル名とパラメータから ID を作ります（同じパラメータのデプロイメントにも別の ID）。
- Redis: `router_settings` に `redis_url`、または `redis_host` と `redis_port` を書くと、クールダウン、`allowed_fails` の失敗回数、振り分け方式の数を Redis に置きます。キーと値は LiteLLM と同じ（`deployment:{id}:cooldown` など）なので、同じ Redis を使う meteor-llm と LiteLLM のプロセスの間で共有できます。
  - 接続の設定: `redis_password`・`redis_db`、`cache_kwargs` の `namespace`・`username`・`password`・`db`・`ssl`・`socket_timeout` が使えます。それ以外の `cache_kwargs`（`max_connections` などの接続の調整）は、警告して使いません。`REDIS_PASSWORD`・`REDIS_USERNAME`・`REDIS_DB`・`REDIS_SSL` は、LiteLLM と同じく設定に書いていない分を埋めます。`redis_url` のときは、パスワードと DB は URL のものを使い、TLS は URL のスキーム（`rediss://`）だけで決まります。
  - 環境変数だけの場合: 設定がなくても `REDIS_URL`、または `REDIS_HOST`（と `REDIS_PORT`）があればその Redis を使います（両方あれば URL）。ただし LiteLLM と同じく、起動時に 2 秒以内に応答した場合だけです。使えないとき（応答しない、値が読めない、`REDIS_CLUSTER_NODES` などでクラスタを指している）は、起動を止めず、警告してプロセスごとの状態で動きます。`general_settings.coordination_redis` や Redis の `litellm_settings.cache` があるときも同じです。LiteLLM はそちらを使いますが、meteor-llm は読まないため、環境変数の Redis を使うと共有できないからです。
  - ほかのプロセスが外したデプロイメントは、最大 1 秒遅れて外れます。プロセスは外れていないキーを 1 秒に 1 回しか読み直さないためで、LiteLLM と同じです。
  - Redis が使えない間は、プロセスごとの状態で動きます。5 回続けて失敗すると、60 秒間 Redis を使いません。
  - 振り分け方式の数の共有は、LiteLLM と同じ範囲と遅れです。`usage-based-routing-v2` と `latency-based-routing` の数を Redis に書くのは、LiteLLM と同じく、その方式が使われ始めてからです（`router_settings.routing_strategy` で指定したとき、またはリクエストの `routing_strategy` で初めて指定されたとき）。それ以降は、どの方式で選んだ呼び出しも数えます。
    - `least-busy`: 処理中の呼び出しの数（`{group}_request_count:{id}`）を、選ぶたびに読みます。数えるのは `least-busy` が選んだ呼び出しだけです。
    - `usage-based-routing-v2`: 1 分ごとのリクエスト数とトークン数（`{id}:{model}:rpm:{HH-MM}`、`…:tpm:…`、UTC）。リクエスト数はまずプロセスで数えて裏で Redis に足し、返ってきた全体の数でプロセスの数を置き換えます。このため、ほかのプロセスがまだ Redis に足していない分だけ、rpm の上限を超えることがあります（LiteLLM と同じ）。プロセスが数えていないデプロイメントの数は、選ぶときに読みます（1 つのキーを 10 秒に 1 回まで）。
    - `latency-based-routing`: 応答時間の記録（`{group}_map`）。各プロセスは自分の記録をまるごと書き（後に書いたほうが残る）、そのグループの記録を持っていないときだけ Redis の記録から始めます。つまり、実際には各プロセスがおおむね自分の記録で選びます。
  - 失敗率の規則に使う 1 分間の成功・失敗数は、LiteLLM と同じくプロセスごとです。LiteLLM がルーター全体で数える `global_router:…` の使用量は書きません（meteor-llm はこの数を使わないため）。
  - 対応していないもの:
    - クラスタと Sentinel（`cache_kwargs.startup_nodes`、`REDIS_CLUSTER_NODES` など）。設定に Redis を書いている場合は、起動時にエラーになります。
    - `general_settings.coordination_redis` と `litellm_settings.cache` の Redis。起動時に警告して読みません。
    - ヘルスチェックの状態。
- ストリームの途中の失敗: LiteLLM と同じく、ストリームが始まってから失敗した呼び出しもリトライ・フォールバックします。
  - 出力の前: リトライかフォールバックの余地がある間は、最初の出力（Responses API はライフサイクル以外のイベント、Messages API は `content_block_delta`）までイベントを保留します。その前の失敗（上流のエラーイベントのうち 429・5xx・ステータス不明のもの、接続の切断）は、送る前に断られたのと同じくリトライ・フォールバックし、クライアントには引き継いだ先のストリームだけが届きます。Messages API の `ping` は、保留しているフレームがないとき（フォールバック先では常に）すぐ送ります。Bedrock のストリームの例外は、LiteLLM と同じく最初のイベントより後なら引き継ぎません。すべて失敗したときは、Responses API は保留していたイベントと `response.failed`、Messages API は JSON のエラー（529 など）を返します。引き継いだ先が HTTP のエラーで断ったときは、LiteLLM と同じく切れたストリームの失敗を返します（`x-litellm-attempted-fallbacks` は切れた試行のもの）。`ping` を送った後（応答はもう始まっています）に失敗したときは、保留していたフレームを捨てて `error` イベントで終えます。
  - Responses API でテキストを出した後: 上流のエラーイベント（429・5xx・ステータス不明。相互変換の経路では接続の切断とタイムアウトも）で切れたら、まだ試していないフォールバック先に「途中で切れた応答の続きを書く」よう頼みます。入力に、それまでのテキストを assistant のメッセージとして、続きを頼む文を user のメッセージとして足し（文面は LiteLLM と同じ。assistant の先頭を書かせられる Claude では頼む文を付けません）、`max_output_tokens` などの上限は出したトークン数だけ減らします。クライアントには 1 本のストリームとして続け（`sequence_number` は続きの番号、継ぎ目の空白の重なりは除き、最後の usage は切れた分を足します）、上流のエラーイベントは流しません。ツール呼び出しの後、`json_schema` などで出力の形を決めている、`tool_choice` で呼び出しを強いている、テキストを出していない、のどれかなら続けず、`response.failed`（上流のエラーに `code` があれば `provider_specific_fields` に入れます）で終えます。ネイティブの経路での接続の切断も同じです。続きを頼んだ先がストリームでなく応答したときは、続けられないので次のフォールバック先に移ります（どこも続けられなければ、その失敗の `response.failed` で終えます）。ログは下の「ログ」のとおりです。
  - Messages API で出力の後: 続けず、上流の `error` イベントをそのまま流します。
- ログ: ルーターを通った呼び出しも、LiteLLM と同じ件数と形で記録します。
  - Responses API: 呼び出しの最初の失敗だけを、失敗した時点で記録します。リトライかフォールバックで応答できたときはその成功も記録します（`model_group` は応答したグループ）。すべて失敗したときは最初の失敗の 1 件だけです。
  - Messages API: ストリームが始まる前の失敗（エラー応答など）は最初の 1 件だけ、ストリームの失敗は試行ごとに記録します。
  - ストリームの失敗のクラス: Responses API のストリームが上流のエラーで切れたときは `MidStreamFallbackError`（`error_code` は上流のエラーのステータス）、Messages API で本文の前に切れたときは `InternalServerError`（500）です。接続が切れたときは `ReadError`、止まったときは `ReadTimeout` で、`error_code` と `llm_provider` は空です。相互変換の経路で変換先が返したエラーは、そのエラーのクラスです。
  - ストリームの失敗の usage: 上流のストリームの開始が報告した入力トークン数と、それまでに生成したテキストとツール引数のトークン数です。開始が入力を報告しない Responses API のストリームでは、LiteLLM と同じくリクエストから見積もります（何も生成していなければ usage はありません）。
  - 続けたストリームは、最初に切れた分だけを失敗として記録します。続きを書いたフォールバック先の成功は、そのとき送ったリクエストのパラメータ（減らした `max_output_tokens` など）で記録します。
  - 失敗の記録は `stream` を付けず、`model_parameters` にルーターの項目（`fallbacks`・`num_retries` など）を載せません。429 とコンテキスト長超過の `error_code` はステータスです。デプロイメントを選べなかった呼び出し（すべてクールダウン中など）は `RouterRateLimitError` で、`custom_llm_provider` と `api_base` は空です。
- まだ対応していないもの: `cost-based-routing`・`usage-based-routing`・`provider-budget-routing` などほかの `routing_strategy`（起動時にエラー）。

### AWS Bedrock

`bedrock/<モデル ID>` へは、LiteLLM と同じ経路で送ります。AWS SDK v2 で SigV4 署名し、Bedrock のイベントストリームはクライアントの API の SSE にして返します。

| クライアントの API | Claude のモデル（ID に `claude` を含むもの） | それ以外のモデル（Nova・Llama・Mistral など）と `converse/` 経路 |
| --- | --- | --- |
| Messages API（`/v1/messages`） | InvokeModel / InvokeModelWithResponseStream（LiteLLM の `AmazonAnthropicClaudeMessagesConfig`） | Converse / ConverseStream（LiteLLM の Messages → Chat Completions アダプタ → `AmazonConverseConfig`） |
| Responses API（`/v1/responses`） | Converse / ConverseStream（LiteLLM の Responses → Chat Completions ブリッジ → `AmazonConverseConfig`） | 同左 |

```yaml
model_list:
  - model_name: claude-bedrock
    litellm_params:
      model: bedrock/us.anthropic.claude-sonnet-4-5-20250929-v1:0
      aws_region_name: us-east-1
      # 省略時は SDK の既定（環境変数・共有設定・インスタンスロール）
      aws_access_key_id: os.environ/AWS_ACCESS_KEY_ID
      aws_secret_access_key: os.environ/AWS_SECRET_ACCESS_KEY
```

- 認証: `aws_access_key_id` / `aws_secret_access_key` / `aws_session_token`、`aws_profile_name`、`aws_role_name`（`aws_session_name`、`aws_external_id`）。`api_key` は Bedrock API キーとして Bearer で送ります。送り先が HTTPS でなければ送らずにエラーにします（SDK の Bearer 認証と同じ。LiteLLM は http の送り先にも送ります）。
- リージョン: `aws_region_name` → ARN やモデルのパス（`bedrock/eu-west-1/anthropic.claude-...`）のリージョン → `AWS_REGION_NAME` → `AWS_REGION` → 共有設定（プロファイルのリージョン、`AWS_DEFAULT_REGION`）→ `us-west-2`。
- 送り先: LiteLLM と同じく、InvokeModel は `api_base` → `aws_bedrock_runtime_endpoint` → 環境変数 `AWS_BEDROCK_RUNTIME_ENDPOINT` → リージョンの既定、Converse は `aws_bedrock_runtime_endpoint` → `AWS_BEDROCK_RUNTIME_ENDPOINT` → `api_base` → リージョンの既定。Converse の送り先が OpenAI の経路（`/openai/v1`・`/v1/chat/completions`・`/v1/responses` など）で終わる場合は、LiteLLM と同じくその経路を外してから `/model/<ID>/converse` を付けます。
- `extra_headers` は LiteLLM と同じく Bedrock への要求に付けます。AWS のヘッダ（`x-amz-*`・`x-amzn-*` など）は SigV4 の署名に含め、それ以外は署名の後に付けます。SigV4 でない `Authorization` は署名の代わりに送ります（Bedrock API キーのときは API キーが優先）。
- `invoke/`・`converse/`・`nova/` などの経路とリージョンのパスはモデル ID から外します。ARN（推論プロファイル）も使えます。
- InvokeModel のボディは LiteLLM の `AmazonAnthropicClaudeMessagesConfig` と同じく変換します（`pkg/domain/translate/bedrockinvoke`。期待値は LiteLLM の公式イメージ内で LiteLLM 自身を動かして生成）。`anthropic_version: bedrock-2023-05-31` を入れ、`model` と `stream` を外し、`reasoning_effort` や `thinking` をモデルが受け付ける形（adaptive thinking と `output_config.effort`、thinking の予算、モデルごとの effort 上限）に直し、structured output はモデルに応じて `output_config.format` か最後の user ターンへの埋め込みにし、`context_management` は Bedrock が受け付ける edit だけを残します。`anthropic_beta` はクライアントの `anthropic-beta` と使っている機能から作り、Bedrock の名前に変換します（クライアントの beta のうち Bedrock が受け付けるものは、LiteLLM と同じく `anthropic-beta` ヘッダでも送ります）。`cache_control` からは Bedrock が拒否する `scope` を外し、LiteLLM が拒否するリクエスト（`speed`、サンプリングパラメータを持たないモデルへの `temperature` など）は LiteLLM と同じステータスとメッセージで返します。
- InvokeModel のストリームは LiteLLM と同じく、`amazon-bedrock-invocationMetrics` をそのチャンクの `usage` に移し、`message_delta` の usage を `message_stop` の時点で補い、`message_stop` なしで終わったストリームは LiteLLM の incomplete-stream エラーで閉じます。
- Converse のボディは LiteLLM と同じく、クライアントの要求を Chat Completions に変換してから Converse の要求にします（メッセージ・システム・ツール・tool_choice・thinking と reasoning_effort・構造化出力・stop・推論パラメータ・キャッシュポイント・画像と文書）。モデルが受け付けないパラメータは LiteLLM と同じく 400 にし、OpenAI のパラメータでないフィールド（`top_k` など）はそのまま `additionalModelRequestFields` に入れます（LiteLLM が自分で使うキーワード、`tags`・`num_retries`・`fallbacks` などは送りません）。Responses API では、LiteLLM と同じく `litellm.responses()` が引数として受けないフィールドも Chat Completions の呼び出しに渡します。Chat Completions に変換できない Responses のフィールド（`max_tool_calls`・`partial_images` など）は 400 にし、`client_metadata` は送りません。応答・ストリームも LiteLLM と同じくクライアントの API の形にします。
- Bedrock のエラーはクライアントの API のエラー形式で返します。InvokeModel ではステータスをそのまま返し（`error.type` は LiteLLM の対応表どおりで、503 は `api_error`）、ストリームの途中の例外は LiteLLM と同じステータスの `error` イベント（例外の payload を文面に引用）で、最初のチャンクより前の例外はそのステータスの JSON エラーで返します。InvokeModel のストリームで JSON として読めないチャンク（構文エラー、オブジェクトでない値）は、LiteLLM と同じく `api_error` でストリームを終え、最初のチャンクなら 500 の JSON エラーで返します。Converse では LiteLLM の例外の対応付けと同じく、500 を 503、タイムアウトを 408、スロットリングを 429 にします。文面は `Bedrock: rate limited: <Bedrock の文面>` のように Bedrock の文面を含めます。ストリームの途中で Bedrock が例外（`throttlingException` など）を返したときは、LiteLLM の例外の対応付けと同じステータスで、Messages API は `error` イベント、Responses API は `response.failed` にして終えます。イベントストリームの `error` メッセージは、botocore と同じくステータス 400、payload を文面にします。ストリームの本文が途中で壊れた場合（イベントの途中で終わる・チェックサムが合わない・イベントが 1 つもない）は LiteLLM と同じ 502（`BadGatewayError`）、接続が途中で切れた場合は 500（`APIConnectionError`）、`timeout` を超えて何も届かない場合は 408（`Timeout`）で、同じく `error` イベント／`response.failed` にして終えます。JSON として読めないイベントは、LiteLLM と同じく 500（`APIConnectionError`）で終えます。ログの `error_class` と `normalized_error` は、これらの LiteLLM の例外クラスで記録します。ただし接続が切れた・止まった場合は、LiteLLM と同じく httpx の `ReadError` / `ReadTimeout`（`error_code` と `llm_provider` は空）で、そこまでの usage を付けて記録します（InvokeModel は `message_start` の入力トークンと生成した分、Converse は送った chat メッセージから見積もったプロンプトと生成した分）。ストリームの途中で Bedrock が例外を返した場合と、Converse の本文を読めなかった場合は、LiteLLM と同じく `BedrockError`（`error_code` はステータス、`llm_provider` は空）として、同じくそこまでの usage を付けて記録します（生成トークンは `message_delta` の `output_tokens`、届いていなければ生成した分の見積もり）。JSON として読めないチャンク・イベントは、LiteLLM は Python の例外（`JSONDecodeError` / `AttributeError` など）のまま記録しますが、meteor-llm はプロバイダの失敗として記録します。Converse の応答を Messages API に変換した呼び出しは、LiteLLM と同じく Bedrock が返した `totalTokens` を `total_tokens` に記録します。Bedrock でも `timeout` は他のプロバイダと同じく、応答ヘッダまでと本文の読み取り 1 回ごとの上限です。InvokeModel のストリームが途中で切れたり止まったりしたときも、`error` イベントで終えます。Bedrock の応答ヘッダ（`x-amzn-requestid` など）は他のプロバイダと同じく `llm_provider-` を付けて返します。STS などで認証情報を得られなかった場合は Bedrock のエラーではないので 500 になります。SDK のリトライはしません（LiteLLM も botocore のリトライを使いません）。
- まだ対応していないもの（400 を返します）: `count_tokens`、`invoke/` 経路の Claude 以外のモデル（Titan・Llama など。LiteLLM はモデルごとの InvokeModel 形式に変換します）と `invoke/` 経路への Responses API、Bedrock の OpenAI 互換の Responses API（`openai.gpt-oss` など、LiteLLM が bedrock-runtime の `/openai/v1/responses` に送るモデル）、Claude Platform（`claude_platform/`）と bedrock-mantle（`mantle/`）、Converse の `guardrailConfig`、URL で渡した画像・文書・動画（`http(s)://` は LiteLLM がダウンロードして埋め込みますが、meteor-llm は外部へ取りに行きません。base64 で渡してください。`s3://` も未対応です）。
- Converse での LiteLLM との違い: ストリームに対応しないモデルで LiteLLM が行う疑似ストリーム（fake stream）はせず、ConverseStream を呼びます。`/v1/models` のコンテキスト長は LiteLLM のモデル情報を移植していないため返しません。Messages API では `context_management` のポリフィル、`message_start` の入力トークンの見積もり、advisor ツールと MCP ゲートウェイのツールを移植していません。一覧は `pkg/domain/translate/converse/doc.go`・`pkg/domain/translate/messageschat/doc.go`・`test/compat/known_test.go` にあります。
- InvokeModel での LiteLLM との違い: `cache_control.ttl` はモデルを問わずクライアントの指定どおり送ります（LiteLLM は Claude 4.5 より前のモデルでは外します）。ほかの違いは `pkg/domain/translate/bedrockinvoke` のパッケージ文書にあります。

### Azure OpenAI

`azure/<デプロイメント名>` へは、LiteLLM と同じ経路で、素の HTTP で送ります（Microsoft Entra ID のトークンだけ Azure SDK の `azidentity` で取ります）。

| クライアントの API | 送り先 |
| --- | --- |
| Responses API（`/v1/responses`、保存した応答の取得・削除・キャンセル・`input_items`） | Azure の Responses API（OpenAI と同じくボディはそのまま。Azure が拒否するもの（入力アイテムの `status` など）だけ LiteLLM と同じく外します） |
| Messages API（`/v1/messages`） | 既定は Azure の Chat Completions（LiteLLM の Messages → Chat Completions アダプタ → Azure の Chat Completions 変換。`pkg/domain/translate/messageschat` と `pkg/domain/translate/azurechat`）。`messages_api: responses` で Responses API（LiteLLM が OpenAI に使う Messages → Responses ブリッジ）に切り替えられます |

```yaml
model_list:
  - model_name: gpt-azure
    litellm_params:
      model: azure/my-gpt-4o-deployment      # Azure のデプロイメント名
      api_base: https://my-resource.openai.azure.com
      api_key: os.environ/AZURE_API_KEY
      api_version: 2025-04-01-preview        # 省略時は LiteLLM の既定
      # messages_api: responses              # /v1/messages を Responses API へ（既定 chat_completions）
    model_info:
      base_model: azure/gpt-4o               # デプロイメント名からモデルが分からないとき（パラメータの判定とコスト）
```

- 送り先: `api_base`（なければ `AZURE_API_BASE`）が必須です。Chat Completions は、`api_version` が日付の版なら `<api_base>/openai/deployments/<デプロイメント名>/chat/completions?api-version=<版>`、`preview` / `latest` / `v1`（と `none`、`/openai/v1` で終わる `api_base` で `api_version` なし、Foundry プロジェクトの v1）なら `<リソース>/openai/v1/chat/completions` です。`api_version` がなければ `AZURE_API_VERSION`、なければ `2025-02-01-preview`。Responses API は LiteLLM の `AzureOpenAIResponsesAPIConfig` と同じく、`responses_api_version`、v1 API（`preview`）への読み替え、`/openai/v1/responses` を決めます。
- 認証: `api_key`（なければ `AZURE_OPENAI_API_KEY`、`AZURE_API_KEY`）、`azure_ad_token`（`AZURE_AD_TOKEN`）、サービスプリンシパル（`tenant_id` / `client_id` / `client_secret`、`AZURE_TENANT_ID` などの環境変数）、`litellm_settings.enable_azure_ad_token_refresh: true` で `DefaultAzureCredential`（環境変数・ワークロード ID・マネージド ID・Azure CLI）。トークンのスコープは `azure_scope`（`AZURE_SCOPE`、既定 `https://cognitiveservices.azure.com/.default`）。ヘッダは LiteLLM が使う openai SDK のクライアントと同じです（日付の版の Chat Completions は `api-key` と Bearer、v1 API は Bearer、Responses API は `api-key`。`azure_ad_token` があれば日付の版では Bearer のトークン）。`extra_headers` の `api-key` はそのまま使います。Microsoft Entra ID がトークンを拒否したとき（AADSTS のコード）は LiteLLM と同じく 401 です。
- モデルの判定: Chat Completions のパラメータは、LiteLLM と同じく `base_model`（なければデプロイメント名）から o シリーズ（`o1`・`o3`・`o4`、`o_series/`）、GPT-5 の推論モデル（`gpt5_series/`）、それ以外を判定して変換します（`max_tokens` → `max_completion_tokens`、推論モデルの `temperature`、`reasoning_effort` の上限、api-version による `tool_choice` / `response_format` の可否など）。受け付けないパラメータは LiteLLM と同じく 400（`UnsupportedParamsError`）で、`drop_params` で外せます。`o_series/` と `gpt5_series/` は送るデプロイメント名からは外します。
- 応答・エラー: Chat Completions の応答（`content_filter_results`・`prompt_filter_results` を含む）とストリームは Messages API の形にして返します。エラーは LiteLLM の `_map_azure_exception` と同じクラスと文面（`litellm.BadRequestError: AzureException BadRequestError - ...`、コンテンツフィルタは `ContentPolicyViolationError`、`context_length_exceeded` は `ContextWindowExceededError`）です。Responses API のエラーは LiteLLM の proxy と同じく、ステータスを code に、Azure の code を `provider_specific_fields` にした OpenAI のエラーで返します。
- コスト: LiteLLM と同じく Azure が応答で名乗ったモデル（`gpt-4.1-2025-04-14` など）の `azure/` の行で計算します（`base_model` があればそちら）。ログの `api_base` は Chat Completions では `api_base` のまま（LiteLLM と同じ）です。
- LiteLLM との違い: `azure/responses/<デプロイメント>` の Messages API は Responses API へ送りますが、LiteLLM は Chat Completions 変換の後に Responses API へブリッジするため、上流のボディ（`include`）とストリームの `message_delta` が少し違います。Messages API の呼び出しのログの usage は、変換後の Messages API の usage から作ります（LiteLLM は Azure の usage にトークンの内訳がなければ null）。ほかの違いは `pkg/domain/translate/azurechat` のパッケージ文書にあります。
- まだ対応していないもの: `count_tokens`（400）、`azure_ad_token` の `oidc/` と `azure_username` / `azure_password`（起動時にエラー）、Azure AI Foundry のモデル（`azure_ai/`）。
- 実機テストはありません（無料の API キーがなく、個人と組織でデプロイメントの形も違うため）。代わりに、LiteLLM 自身を公式イメージで動かして作った期待値（送る URL・ヘッダ・ボディと返す応答・エラー）と、`mise run test:compat` での LiteLLM との突き合わせで確かめています。

### ガードレール

`guardrails` の各エントリは LiteLLM と同じ書き方です。`mode` は必須で、`pre_call` / `during_call` / `post_call` / `logging_only`（リストで複数可）。`default_on: true` なら常に、そうでなければリクエストボディの `guardrails` に名前があるときだけ実行します（ボディに無ければ `metadata.guardrails` と `litellm_metadata.guardrails` を合わせて見ます）。ブロックされたリクエストは 400、`post_call` でマスクされた応答は書き換えて返します。ストリーミングでは `post_call` ガードレールがある場合に応答を保留して検査します（ブロックのみ、マスクはしません）。途中で切れたストリーム（最後のイベントが来ないもの、上流のエラーで終わったもの）も、届いた分を検査します。フォールバック先が続きを書いたストリームは、クライアントに届くテキスト全体（切れる前の分を含む）を検査します。クライアントが切断したときは上流のストリームを最後まで読んでコストを集計し（「コスト集計と上限」）、そのデプロイメントの失敗には数えません。

ガードレールが `disable_exception_on_block` で返すブロック（LiteLLM の ModifyResponseException）は、`pre_call` でも `during_call` でも 200 の応答として返します。このとき LiteLLM と同じく failure フック（`async_post_call_failure_hook`）を呼びます（フックが返すエラーでは応答を変えません）。LiteLLM はこの応答をどのコールバックにも記録しませんが、meteor-llm は成功として記録します（`status_fields.guardrail_status` が `guardrail_intervened` になります）。ブロックを監査ログから落とさないためです。

ログ（StandardLoggingPayload の `guardrail_information`）には、LiteLLM と同じくガードレールに渡したテキストを載せません。ガードレールの応答も、一致した文字列（`match` / `regex`）を `[REDACTED]` にしてから載せます。

Bedrock（`guardrail: bedrock`）は AWS SDK v2 を使い、`guardrailIdentifier` / `guardrailVersion`、`aws_region_name`、`aws_access_key_id` / `aws_secret_access_key` / `aws_session_token`、`aws_profile_name`、`aws_role_name`、`aws_bedrock_runtime_endpoint`、`api_key`（Bedrock API キー）などを受け付けます。

- リクエストの画像は、テキストより先に Bedrock で検査します（20 枚ずつ）。Bedrock が検査できないもの（URL やファイル ID で渡した画像、PNG / JPEG でないもの、4 MB や 8000 px を超えるもの、`input_file` / `input_audio` などのファイルや音声、テキストでない `document`）が含まれるリクエストは、検査しないまま通さずにブロックします。`skip_unscannable_attachments: true` で、それらを検査せずに通せます。テキストの `document` は中身をテキストとして検査します（マスクも書き戻します）。
- `/guardrails/apply_guardrail` の `images`（base64 の PNG / JPEG の data URL）も検査します。画像を検査できないガードレールや、Bedrock が画像を評価しなかった場合（Image モダリティを有効にしたコンテンツフィルタが無いとき）は 422 にします。

### コールバック

`litellm_settings.callbacks` は成功・失敗の両方、`success_callback` は成功のみ、`failure_callback` は失敗のみを記録します。設定は LiteLLM と同じくトップレベルの `callback_settings.<名前>` に書きます。どのコールバックもバッチで送り、停止時に残りを送ります。

| 名前 | 送り先 | 設定 |
| --- | --- | --- |
| `generic_api` | 任意の HTTP エンドポイント | 環境変数 `GENERIC_LOGGER_ENDPOINT` / `GENERIC_LOGGER_HEADERS`、`litellm_settings.generic_logger_headers`。`callback_settings.<任意の名前>` に `callback_type: generic_api` を書くと、その名前で `endpoint` / `headers` / `event_types` / `log_format`（`json_array` / `ndjson` / `single`）/ `max_retries` / `retry_delay` / `timeout` を持つ generic_api を定義できます（`headers` は省略できます。LiteLLM は `headers` の無い定義を警告だけ出して使いませんが、ログが黙って落ちるのを避けるためです） |
| `datadog` | Datadog Logs（`/api/v2/logs`） | `DD_API_KEY` と `DD_SITE`、または `LITELLM_DD_AGENT_HOST`（`LITELLM_DD_AGENT_PORT`）。`DD_BASE_URL`、`DD_SOURCE`、`DD_SERVICE`、`DD_ENV`、`DD_VERSION`、`DD_TAGS`、`DD_BATCH_SIZE` |
| `s3` / `s3_v2` | S3（呼び出しごとに 1 オブジェクト） | `litellm_settings.s3_callback_params`（`s3_bucket_name`、`s3_path`、`s3_region_name`、`s3_endpoint_url`、`s3_aws_*`、`s3_use_key_prefix`、`s3_partition_granularity`、`s3_server_side_encryption` など）。チームを保存しないため `s3_use_team_prefix` には対応せず、指定すると起動時に警告します |
| `otel` | OpenTelemetry（`litellm_request` スパン。ガードレールの実行ごとに子の `guardrail` スパン） | `OTEL_EXPORTER`（`console` / `otlp_http` / `otlp_grpc`。`OTEL_ENDPOINT` だけを指定すると LiteLLM と同じく `otlp_http`）、`OTEL_ENDPOINT`、`OTEL_HEADERS`（`OTEL_EXPORTER_OTLP_*` も可）、`OTEL_SERVICE_NAME`。リクエストの `traceparent` ヘッダがあれば呼び出し元のトレースに入れます。`callback_settings.otel.message_logging: false` でプロンプト・システムプロンプト・ツール・応答を載せない |

ログの StandardLoggingPayload は LiteLLM の形に合わせています（`model` は `<provider>/<上流のモデル>`、Messages API の `messages` は先頭にシステムプロンプト、`usage_object` は Chat Completions の形、空の値は `null` など。差分テストで LiteLLM の出力と比べています）。仮想キー・master key で認証できなかった呼び出しも LiteLLM と同じく失敗として記録し（`error_information.error_class` は `ProxyException`）、failure フックも呼びます。このとき LiteLLM は送信元の情報を載せませんが、meteor-llm は無効なキーを誰が使おうとしたか分かるよう、送信元の IP・User-Agent・リクエストのタグとパラメータを記録します。知らないモデル名の呼び出しは `ProxyModelNotFoundError`（`model_group` とパラメータは空）、JSON のオブジェクトとして読めないボディは `ProxyException`（`messages` は LiteLLM の既定の値で、送信元の情報は載せません）として、LiteLLM と同じに記録します。プロバイダに送る前に断った呼び出しも LiteLLM と同じ形で記録します。対応しないパラメータ（`UnsupportedParamsError`）は `custom_llm_provider` と `error_information.llm_provider` を `null`（LiteLLM がプロバイダ名を付ける、Responses API の変換できない項目のエラーでは `llm_provider` を付けます）、`model_parameters` を `{}`、`api_base` を空にし（`model` はプロバイダ付きのまま）、`max_tokens` の無い InvokeModel の呼び出しは `ProxyMissingRequiredParamError` です。ログの JSON は LiteLLM の `safe_dumps` と同じく、深さ 100 を超える値を `"MaxDepthExceeded"` に置き換えます（generic_api の `json_array` はバッチ全体、`single` / `ndjson` は 1 件、datadog はメッセージが深さの起点です）。`normalized_error` は LiteLLM の `normalize_error` と同じ順（文面 → ステータス 529 → 例外クラス → ステータス）で決めます。ただし meteor-llm が自分の言葉で文面を書く例外クラス（接続エラー・タイムアウトなど）は、クラスを先に見ます。環境変数を空文字にしたものは未設定と同じに扱います（LiteLLM は空文字のまま使います）。

停止時にコールバックの送信先が応答しなくても、送信は停止の猶予時間で打ち切ります。

LiteLLM との差分（未移植の機能）は各パッケージのドキュメントコメントに書いています。

## アーキテクチャ

軽量 DDD のレイヤードアーキテクチャで、すべて `pkg/` 配下にあります。依存の向きは `.depgraph.yml` で定義し、depgraph が違反を検出します。

| レイヤ | パッケージ | 内容 |
| --- | --- | --- |
| domain | `pkg/domain/{hook,guardrail,callback,apiformat,llm,translate,apikey,cost,spend}` | フックとガードレール・コールバックの I/F、StandardLoggingPayload、API 形式の変換、デプロイメント、仮想キーとそのリポジトリ I/F、コスト計算、コストキーの集計と上限。フレームワークに依存しない |
| usecase | `pkg/usecase/{proxy,applyguardrail,auth,keyadmin,costadmin}` | プロキシの処理の流れ、apply_guardrail、認証、キー管理、コスト上限の管理 |
| infrastructure | `pkg/infrastructure/{config,factory,upstream,awsconfig,keystore,spendqueue,guardrail/bedrock,callback/*}` | 設定の読み込み、プロバイダへの HTTP、仮想キーとコストの DB（ent。生成コードは `keystore/ent`、`go generate ./pkg/infrastructure/keystore/...`）、集計のキュー（Redis / SQS / SNS / Kafka）、Bedrock、各コールバック |
| presentation | `pkg/presentation/{handler,apierror}` | net/http のハンドラとエラー形式 |
| composition | `pkg/presentation/cli`、`cmd/meteor-llm` | cobra のコマンドと依存の組み立て |
| shared | `pkg/shared/{sse,ids,registry}` | どのレイヤからも使う小さな部品 |

## 開発環境

ツールは [mise](https://mise.jdx.dev/) で固定しています（Go 1.27.5、golangci-lint、depgraph、feedback-gate）。

```bash
mise install          # ツールチェーン
mise run ci           # tidy / vet / lint / test / test:bedrock / test:scripts / build / licenses:check / release:check（GitHub Actions でも同じものを実行）
mise run test:bedrock # MiniStack（AWS エミュレータ）上の Bedrock への実通信テスト（Docker が必要）
mise run test:db      # 仮想キーとコストの DB のテストを PostgreSQL と MySQL でも実行（Docker が必要）
mise run test:queue   # 集計のキューのテストを Redis・Kafka・MiniStack（SQS / SNS）でも実行（Docker が必要）
mise run test:compat  # LiteLLM との差分テストと公式 SDK のテスト（Docker が必要）
mise run test:live    # 無料のモデル（API キー不要）での実通信テストと Codex CLI・Claude Code のテスト、Bedrock のテスト（インターネットと Docker が必要）
mise run gen:cost        # LiteLLM からコストマップ（model_prices_gen.json）とゴールデン（golden.json）を作り直す（uv とインターネットが必要）
mise run gen:cost:check  # その 2 つが LiteLLM から作ったものと同じか確かめる（CI でも、関係するファイルを変えた PR で実行）
mise run gen:cost:update # LiteLLM の main のコストマップが変わっていれば、それに固定し直して作り直す
```

CI は draft の PR でも、push のたびに全部のジョブを実行します（PR タイトルの検査と `cost-map` の確認も含みます）。

Go のビルドとテストのキャッシュ、モジュール、golangci-lint のキャッシュは、main で実行した `ci` ジョブ（push か、Actions の画面からの手動実行）が保存し、PR の各ジョブはそれを読みます。変わっていないパッケージは、コンパイルも lint もし直しません。テストの結果も再利用します（`go test` の `(cached)`）。

GitHub Actions では `ci` ジョブのほかに、重いテストのジョブ（`databases`・`compat` など）も実行します。main に向けた PR の変更がドキュメントだけ（`*.md` と `LICENSE`）のときは、重いテストのジョブを skip します。判定は `scripts/ci-needs-tests.sh` で行い、名前を変えたファイルは変更前と変更後の両方の名前で判定します。skip したジョブは必須チェックでは成功として扱われます。次の場合は skip しません。

- main 以外に向けた PR（スタックした PR）。あとで向き先が main に変わっても、新しく CI が走らないためです。
- 判定のスクリプト自体を変える PR。
- 変更の一覧が読めなかったときと、判定のジョブが失敗したとき。

`ci` ジョブはどの変更でも実行します。

### LiteLLM との互換性の検証

`mise run test:compat`（CI の `compat` ジョブ）は、LiteLLM の公式コンテナイメージ（v1.113.0、digest で固定）と meteor-llm を同じ設定ファイルで起動し、それぞれを別のモック上流の前に置いて検証します。時間を短くするため、次のように並列に実行します。

- 各ケースは、LiteLLM と meteor-llm に同時に送ります。
- データベースも Redis も使わないテストには、LiteLLM と meteor-llm の組を 2 組起動し、空いている組で実行します。
- キーのテストと Redis 共有のテストは、それぞれ自分の組で、ほかのテストと同時に実行します。

Redis を共有する組（`TestRouterSharesRedis`）は 1 つの Redis につなぎ、どちらの向きでも次のことを確かめます。一方が外したデプロイメントを他方も呼ばないこと。`least-busy` で一方が処理中のデプロイメントを他方が避けること。`usage-based-routing-v2` で一方が rpm を使い切ったデプロイメントを他方が呼ばないこと。`latency-based-routing` で他方が一方の記録から始めること。また、両方が数えた失敗が 1 つの `allowed_fails` に足されることも確かめます。

- **差分テスト**（`test/compat`）: 同じリクエストを両方に送り、上流が受け取ったリクエスト（パス・ヘッダ・ボディ）、クライアントへの応答（ステータス・ヘッダ・ボディ・ストリームのイベント列）、generic_api コールバックが送ったログを比較します。呼び出しごとに変わる値（ID・時刻）は型だけを比べます。エラーの文面（`error.message` とログの `error_str` など）も型だけを比べます。エラーの種類（`type` / `code`）とステータスは LiteLLM と同じにしますが、文面は Python の例外の文面をなぞらず meteor-llm の言葉で書くためです。
- **変換のユニットテスト**（`pkg/domain/translate/*`）: LiteLLM のコードを公式イメージの中で動かして記録したゴールデン（`testdata/gen`）と、変換結果を比べます。失敗するケースでは、ステータス・例外クラス・ログの `normalized_error` が LiteLLM と同じかを比べます。meteor-llm の文面は `testdata/messages.golden.json` と比べます（そのパッケージで `go test -update` を実行すると書き直します）。Python や LiteLLM の例外の文面（`litellm.BadRequestError:` や `'dict' object has no attribute` など）が残っていないことも検査します。
- **公式 SDK のテスト**（`test/sdk`）: OpenAI と Anthropic の公式 Python SDK を両方のプロキシに向け、通常の応答・ストリーム・ツール呼び出し・形式の相互変換・エラーを SDK が正しく解釈できるかを確かめます。

分かっている差分は `test/compat/known_test.go`（SDK テストは `test/sdk/conftest.py` の `KNOWN`）に理由付きで列挙しています。新しい差分が出るとテストが失敗し、直った差分が一覧に残っていても失敗します。

### コストマップの更新

`pkg/domain/cost/model_prices_gen.json`（同梱のコストマップ）と `pkg/domain/cost/testdata/golden.json`（ゴールデン）は、`scripts/cost-map.sh` が LiteLLM から作ります。手で編集しないでください。何を元にするかは `pkg/domain/cost/testdata/gen/litellm.env` で固定しています。

- `LITELLM_VERSION`: 価格の計算を移植した LiteLLM の版。ゴールデンはこの版のコード（PyPI の wheel を、`LITELLM_RESOLVED_AT` 時点の依存で入れたもの）で計算します。`test/compat` の LiteLLM のイメージも同じ版です。
- `LITELLM_COST_MAP_REF` / `LITELLM_COST_MAP_SHA256`: コストマップ（`model_prices_and_context_window.json`）を取る LiteLLM のコミットと、そのファイルの SHA-256。ゴールデンの計算と `test/compat` の LiteLLM（同梱のコストマップの代わりにマウントする）も、このコストマップを使います。

毎週（月曜）の `cost-map` workflow が `mise run gen:cost:update` を実行し、LiteLLM の main のコストマップから作り直します。同梱の `model_prices_gen.json` かゴールデンと違えば（同梱していないモデルの行だけが変わったときは、ピンも動かしません）、作り直したものを `chore/litellm-cost-map` ブランチに push して PR を作ります（開いた PR があれば更新します）。PR を作るには、リポジトリの設定で GitHub Actions による PR の作成を許可するか、PR を作れるトークンを secret `COST_MAP_TOKEN` に入れてください。既定の `GITHUB_TOKEN` で作った PR では、GitHub は CI を起動しません。そのため workflow の中で `go test ./pkg/domain/cost/...` を実行し、その結果を PR の本文に書きます。`COST_MAP_TOKEN` があれば、通常の PR と同じく CI が走ります。`litellm.env` やゴールデンのケースを変えた PR では、`mise run gen:cost:check` で、ファイルが LiteLLM から作ったものと同じかを確かめます。LiteLLM の版を上げるときは、`LITELLM_VERSION` と `test/compat/harness_test.go` のイメージの digest を一緒に変えます。

### 実モデルでの検証

`mise run test:live`（CI の `live` ジョブ。毎週日曜の定期実行もあります）は、本物のモデルに API キーなしで通信して確かめます（`test/live`）。

- 上流は [freellmpool](https://pypi.org/project/freellmpool/)（`test/live/pool`、バージョンとハッシュを `uv.lock` で固定）です。無料の LLM プロバイダをまとめて 1 つの OpenAI 互換エンドポイントにします。モデルは既定で `kilo/openrouter/free` で、`METEOR_LIVE_MODEL` で変えられます。
- meteor-llm を仮想キー付きで起動し、Responses API（通常・ストリーム・ツール呼び出しとその結果を返す 2 往復）と、Messages API を Responses に相互変換する 3 種（通常・ストリーム・ツール）を送ります。generic_api コールバックが仮想キーの alias と user で記録することも確かめます。
- [Codex CLI](https://github.com/openai/codex)（`test/live/codex`、`package-lock.json` で固定）を meteor-llm に向け、シェルのツールでファイルを読み書きする複数ターンのタスクを実行させ、最後の返答（`--output-last-message`）とできたファイルを確かめます（このプロバイダでは Codex はパッチのツールを出さないため、ファイルはシェルで書かれます）。freellmpool の Responses API は function 型のツールしか受け付けないため、Codex の Web 検索とサブエージェントは無効にしています。
- [Claude Code](https://www.npmjs.com/package/@anthropic-ai/claude-code)（`test/live/claude`、`package-lock.json` で固定）も同じように、Codex と同じタスクを `claude --print` で実行させ、最後の返答（`--output-format json` の `result`）とできたファイルを確かめます。Claude Code は Messages API を呼ぶので、meteor-llm が無料のモデルの Responses API に相互変換します。認証は Claude Agent SDK と同じく仮想キーを `x-api-key`（`ANTHROPIC_API_KEY`）で送ります。無料のモデルでも扱えるように組み込みのツールは `Bash`・`Read`・`Write` に絞り、補助の呼び出しに使う小さいモデル（`ANTHROPIC_DEFAULT_HAIKU_MODEL`）も同じモデルにします。テストを Claude Code の中で実行しても、その Claude Code の認証や設定が使われないように、`ANTHROPIC_*`・`CLAUDE*` の環境変数は引き継ぎません。npm のインストールスクリプトは実行しない（`.npmrc`）ため、ネイティブのバイナリはパッケージのラッパー（`cli-wrapper.cjs`）を node で起動して探させます。
- Bedrock は [MiniStack](https://github.com/ministackorg/ministack)（AWS エミュレータ、digest で固定したコンテナをテストが起動。`METEOR_LIVE_MINISTACK_URL` で起動済みのものも使えます）に送ります。MiniStack の bedrock-runtime は Claude の InvokeModel と Nova の Converse に決まった文面で答え、本物と同じイベントストリーム形式でストリームを返すので、SigV4 で署名した要求・ストリームの変換・コールバックの記録を毎回同じ結果で確かめられます。インターネットは不要で、`mise run test:bedrock`（`METEOR_LIVE_POOL=off` で freellmpool を起動しない）として `mise run ci` にも入っています。[AWS 公式のエミュレータ](https://aws.amazon.com/jp/blogs/news/test-your-applications-against-aws-locally-with-aws-emulator/)は現時点で bedrock-runtime を持たないため使っていません。
- 無料のモデルは毎回違う答えを返し、プロバイダが落ちていることもあります。そのため各リクエストは 3 回まで試します。それでも成功しないとき、freellmpool に直接送った単純なリクエストも失敗するなら上流の障害としてテストを skip し（CI では warning を出します）、直接なら成功するのに meteor-llm 経由で失敗するならテストを失敗させます。毎週の定期実行（`METEOR_LIVE_STRICT=true`）は、プロバイダがなくなったことに気づくためのものなので、skip せずに失敗させます。

### リリース

リリースは [release-please](https://github.com/googleapis/release-please) と [GoReleaser](https://goreleaser.com/) で作ります（`.github/workflows/release.yml`）。

- **リリース PR:** release-please が Conventional Commits の PR タイトル（squash したコミット）からリリース PR を作り、更新し続けます。
- **リリースされるもの:** リリース PR をマージすると、release-please がタグ `vX.Y.Z` と GitHub Release を作ります。GoReleaser がそこにバイナリを付け、イメージを GHCR に push します。
- **開発版:** それ以外の `main` への push ごとに、開発版 `v<最新の版>-dev.g<commit>` をプレリリースとして出します。
- **必要な設定:** ワークフローは GitHub Actions のトークン（`GITHUB_TOKEN`）で動きます。リポジトリの Settings → Actions → General → Workflow permissions で「Allow GitHub Actions to create and approve pull requests」を有効にしてください（release-please がリリース PR を作るため）。
- **リリース PR の CI:** `GITHUB_TOKEN` が作った PR では、GitHub は他のワークフローを起動しません。リリース PR では ci と PR タイトルの検査が自動では走らないので、マージ前に PR を一度 close して reopen して走らせてください。
- **ローカルでの確認:**
  - `mise run release:snapshot`: 公開せずに `dist/` にアーカイブとイメージを作ります（Docker と buildx が必要）。
  - `mise run release:check`: 設定を検査します。
- **ライセンス表記:** `THIRD_PARTY_NOTICES.md` は `mise run licenses` で作り直します。依存を変えたら更新してください（`mise run ci` が古いままなら失敗させます）。

### Coding agent 向けツール

- [claude-hook-gate](https://github.com/nonchan7720/claude-hook-gate) (`feedback-gate`):
  `.claude/gate.yaml` のチェック（gofmt / vet / テスト、停止時に `mise run ci`）を Claude Code の編集ごと・停止時に実行します。
- [depgraph](https://github.com/nonchan7720/depgraph): 依存グラフを Neo4j に載せ、未使用コード・重複・循環・レイヤ違反などの負債を検出します。

`.claude/settings.json` で両方のプラグインを有効にしています。depgraph は Neo4j を使います。

```bash
mise run neo4j            # Neo4j を起動（docker compose、bolt://localhost:7687）
mise run depgraph:watch   # リポジトリをスキャンし、変更を監視（UI: http://127.0.0.1:7777）
```
