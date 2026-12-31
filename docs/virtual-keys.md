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
- 使えるベクトルストアとファイルは、キーごとに一覧で決めます（[使えるベクトルストア](#使えるベクトルストア)、[使えるファイル](#使えるファイル)）。
- モデル制限・予算・レート制限・チームは持ちません。これらの項目を指定したリクエストは 400 にします（`rpm_limit: 0` や `max_budget: 0` も「上限なし」ではなく上限なので同じく 400。既定が 0 の `spend: 0` だけは受け付けます）。LiteLLM は存在しないチームの `team_id` を持つキーを拒否しますが、ここではチームを確かめません。
- `key_alias` / `user_id` / `team_id` は 255 文字までです（超えると 400）。master key と同じ値のキーは作れません（400）。
- 削除したキーの記録は残しません（`GET /key/list?status=deleted` は常に空です）。

## 使えるベクトルストア

OpenAI・Azure の `file_search` は、ベクトルストアを ID だけで選びます。ID を知っていれば中の文書を検索できるので、キーごとに使えるものを決めます。**既定では、キーの `object_permission.vector_stores` にない ID を含むリクエストを断ります**。

```sh
curl -s localhost:4000/key/generate -H "Authorization: Bearer $MASTER_KEY" \
  -d '{"key_alias": "docs-bot", "object_permission": {"vector_stores": ["vs_abc", "vs_def"]}}'
```

| キーの `vector_stores` | `vector_store_deny_by_default: true`（既定） | `false` |
| --- | --- | --- |
| 指定なし、`null`、`[]` | どれも使えない（401） | どれも使える |
| ID の一覧 | 一覧のものだけ使える（ほかは 401） | 一覧のものだけ使える（ほかは 401） |

- LiteLLM の既定は `false` です。LiteLLM と同じ動きにするには `general_settings.vector_store_deny_by_default: false` と書きます。
- 断るときのエラー（種類は `key_vector_store_access_denied`）と、調べる順番（モデル名より先）は LiteLLM と同じです。
- `vector_store_ids` が文字列の一覧でなければ、既定の設定では master key でも 400 です。
- 調べるのは、`tools`（`additional_tools` の中も）、`vector_store_ids`、`retrieval_config.vector_store_id`、`extra_body`、`tool_resources`、リクエストの `fallbacks` などが上書きする値です。すべての API の呼び出し（`POST /v1/messages/count_tokens` も）が対象です。ただし `POST /v1/systemone` では、`state`・`questions` などはクライアントのデータでしかないので、LiteLLM と同じように、いちばん上の `vector_store_ids`・`tools`・`input`・`retrieval_config` だけを調べます。運用者が `router_settings.fallbacks` などに書いたベクトルストアも、キーの一覧にあるかを調べません。LiteLLM は `extra_body` と `fallbacks` の中を調べません。
- `metadata`、ツールの引数、JSON Schema の中は、プロバイダが読まないので調べません。
- OpenAI に保存したプロンプトを ID で使うリクエスト（Responses API の `prompt.id`）は調べきれません。プロンプトの中に書いた `file_search` などのツールやファイルは、プロキシからは見えないためです。プロンプトの ID を知っているキーは、その中のベクトルストアを検索できます。
- master key はすべて使えます。
- ここではチームを管理しないので、LiteLLM のチームの `object_permission` やアクセスグループにあたるものはありません。`team_id` を持つキーも、キー自身の一覧だけで決まります。
- `object_permission` のほかの項目（`mcp_servers`、`agents` など）は、対応する機能がないので 400 にします。

## 使えるファイル

OpenAI・Azure・Anthropic に直接アップロードしたファイルも、ID を知っていればどのキーの呼び出しからでも読めます。meteor-llm を通らずにアップロードされるので、持ち主は分かりません。`general_settings.file_deny_by_default: true` で、キーの `object_permission.files` にない ID を含むリクエストを断ります。**この設定と `files` の一覧は meteor-llm 独自で、LiteLLM にはありません**（LiteLLM は `object_permission.files` を無視します）。

```sh
curl -s localhost:4000/key/update -H "Authorization: Bearer $MASTER_KEY" \
  -d '{"key": "sk-...", "object_permission": {"files": ["file-abc"]}}'
```

| キーの `files` | `file_deny_by_default: false`（既定） | `true` |
| --- | --- | --- |
| 指定なし、`null`、`[]` | どれも使える | 自分の呼び出しが作ったファイルだけ使える（ほかは 401） |
| ID の一覧 | 一覧のものと、自分の呼び出しが作ったファイルだけ使える（ほかは 401） | 同じ |

- 断るときのエラーはベクトルストアと同じ形で、種類は `key_file_access_denied` です。
- 調べるのは `file_id` と `file_ids` で、場所は[コンテナと、呼び出しが作ったファイルの ID](api-translation.md#コンテナと呼び出しが作ったファイルの-id) と同じです。`file_id` に書いた `http://`・`https://` の URL と、中身を直接書いた `data:` の URL（Bedrock Converse などが受け取ります）は、ファイルの ID ではないので通します。大文字で書いた URL も同じです。
- OpenAI に保存したプロンプト（Responses API の `prompt.id`）の中に書いたファイルやツールは、プロキシからは見えないので調べません。同じユーザーやチームの別のキーが作った保存済みの応答を `previous_response_id` で続けるときも、その応答の中にあるファイルは一覧で調べません。`prompt.variables` に書いたファイルは調べます。
- 「自分の呼び出しが作ったファイル」は、Anthropic のコード実行が作り、持ち主を記録したものです。`disable_responses_id_security: true` では記録しないので、一覧のものだけ使えます。
- 他人の呼び出しが作ったファイルは、設定にかかわらず断ります（403 か 401）。一覧に書けば使えます。
- 設定が `true` でも、ベクトルストアの中のファイルには影響しません。検索できるかどうかは `vector_stores` で決まります。
- master key はすべて使えます。

## 管理 API

キーは master key で LiteLLM と同じエンドポイントから管理します。仮想キーは自分の `/key/info` だけを読めます（ほかは LiteLLM と同じ 401 / 403）。`key` 引数はキーそのもの（`sk-...`）でもそのハッシュでも構いません。応答の形（項目・時刻の書式・`null`）とエラー（FastAPI と同じ 422 の `detail` を含む）は LiteLLM に合わせ、LiteLLM の Docker イメージとの差分テスト（`test/compat`）で確かめています。

| メソッドとパス | 内容 |
| --- | --- |
| `POST /key/generate` | キーを発行。`key_alias`、`user_id`、`team_id`、`metadata`、`object_permission`（[使えるベクトルストア](#使えるベクトルストア)と[ファイル](#使えるファイル)）、`duration`（`30s` / `10m` / `2h` / `30d` / `1w` / `1mo` / `daily` など。省略で無期限）、`blocked`、`key`（`sk-` で始まる 16 文字以上の任意のキー。省略で生成）。キーそのものは応答の `key` でこのときだけ返します。すでにあるキーを指定すると 400 です（LiteLLM は上書きします） |
| `POST /key/update` | `key`（または `key_alias`）で指定したキーの上記の項目を変更。`duration` は今からの期間で、`null` か `"-1"` で無期限、`""` で変更なし。`object_permission` は `null` か `{}` で変更なし、`{"vector_stores": []}` でその一覧だけを空にします |
| `POST /key/delete` | `keys`（なければ `key_aliases`）のキーを削除。ひとつも見つからなければ 404 |
| `GET /key/info?key=...` | キーの情報と `status`（`active` / `expired` / `revoked`）。`key` を省くと呼び出したキー自身 |
| `GET /key/list` | キーの一覧（`page`、`size`、`user_id`、`team_id`、`key_alias`、`substring_matching`、`key_hash`、`search`、`status`、`expires`、`sort_by`、`sort_order`、`return_full_object`） |
| `POST /key/block`、`POST /key/unblock` | キーの停止と再開 |

`models`・`max_budget`・`tpm_limit` など、ここで扱わない制限を指定したリクエストは 400 にします（指定が黙って無視されないように）。

```sh
curl -s localhost:4000/key/generate -H "Authorization: Bearer $MASTER_KEY" \
  -d '{"key_alias": "ci-bot", "user_id": "alice", "duration": "30d"}'
```
