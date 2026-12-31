# 仮想キー

`general_settings.database_url`（または環境変数 `DATABASE_URL`）を設定すると、master key に加えて DB に保存した仮想キーで認証できます。DB は ent で SQLite（`sqlite://path` / `file:path`）、MySQL（`mysql://user:pass@host:3306/db`）、PostgreSQL（`postgresql://user:pass@host:5432/db`）に対応し、起動時にスキーマを作成・移行します。

## データベース

- SQLite は WAL・書き込みロックの先取り（`_txlock=immediate`）・`busy_timeout` 5 秒で開くため、同時に書き込んでも `SQLITE_BUSY` になりません。`sqlite://:memory:` は 1 接続で開きます（接続ごとに別の DB になるため）。
- LiteLLM が Prisma に渡す PostgreSQL の URL をそのまま使えます。`schema=` は `search_path` にして、スキーマがなければ作成します。`connection_limit=` は接続数の上限、`pgbouncer=true` はプリペアドステートメントを使わない設定、`sslcert=`（Prisma ではサーバーの CA 証明書）は `sslrootcert` に読み替えます。`pool_timeout` / `socket_timeout` / `statement_cache_size` / `sslaccept` は無視します。PKCS#12 の `sslidentity` には対応していません。
- MySQL では時刻をマイクロ秒まで、`key_alias` / `user_id` / `team_id` を大文字と小文字を区別して保存します（LiteLLM の PostgreSQL と同じ）。
- URL として読めない値（`user:pass@tcp(host:3306)/db` のような Go の DSN など）はパスワードを含む可能性があるため、エラーに表示しません。

`master_key` なしで `database_url` を設定すると起動時にエラーになります。

## キーの保存と制限

- キーそのものは保存せず、LiteLLM と同じ SHA-256（hex）だけを保存します（テーブル `api_keys`）。
- キーの `key_alias` / `user_id` / `team_id` は、ログ（StandardLoggingPayload の `metadata.user_api_key_alias` など）に記録されます。master key の呼び出しは `user_id` が `default_user_id` です。
- `user_id` / `team_id` は、保存されたレスポンス（Responses API）の持ち主も決めます（[持ち主の確認](api-translation.md#持ち主の確認)）。
- モデル制限・予算・レート制限・チームは持ちません。これらの項目を指定したリクエストは 400 にします（`rpm_limit: 0` や `max_budget: 0` も「上限なし」ではなく上限なので同じく 400。既定が 0 の `spend: 0` だけは受け付けます）。LiteLLM は存在しないチームの `team_id` を持つキーを拒否しますが、ここではチームを確かめません。
- `key_alias` / `user_id` / `team_id` は 255 文字までです（超えると 400）。master key と同じ値のキーは作れません（400）。
- 削除したキーの記録は残しません（`GET /key/list?status=deleted` は常に空です）。

## 管理 API

キーは master key で LiteLLM と同じエンドポイントから管理します。仮想キーは自分の `/key/info` だけを読めます（ほかは LiteLLM と同じ 401 / 403）。`key` 引数はキーそのもの（`sk-...`）でもそのハッシュでも構いません。応答の形（項目・時刻の書式・`null`）とエラー（FastAPI と同じ 422 の `detail` を含む）は LiteLLM に合わせ、LiteLLM の Docker イメージとの差分テスト（`test/compat`）で確かめています。

| メソッドとパス | 内容 |
| --- | --- |
| `POST /key/generate` | キーを発行。`key_alias`、`user_id`、`team_id`、`metadata`、`duration`（`30s` / `10m` / `2h` / `30d` / `1w` / `1mo` / `daily` など。省略で無期限）、`blocked`、`key`（`sk-` で始まる 16 文字以上の任意のキー。省略で生成）。キーそのものは応答の `key` でこのときだけ返します。すでにあるキーを指定すると、LiteLLM と同じく指定した内容で 200 を返しますが、保存済みのキーは何も変わりません（変えるときは `/key/update`）。発行できるのは master key だけなので、仮想キーからは自分のキーも含めて 401 です |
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
