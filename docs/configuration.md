# 設定

[`config.example.yaml`](../config.example.yaml) が一通りの例です（テストで読み込みを検証しています）。

- `os.environ/NAME` は環境変数 NAME の値に置き換わります（未設定はエラー）。数値（`timeout` など）や真偽値（`default_on` など）の項目にも書けます。置き換えるのは値だけで、マッピングのキーは置き換えません。
- リスト項目（`master_key`、`callbacks`、`success_callback`、`failure_callback`）はカンマ区切りの文字列も受け付けるので、`master_key: os.environ/MASTER_KEYS`（`MASTER_KEYS=sk-a,sk-b`）のように 1 つの環境変数で複数の値を渡せます。
- `master_key` がなければ `LITELLM_MASTER_KEY`（カンマ区切り可）を使います。`master_key` や `LITELLM_MASTER_KEY` を書いたのに中身が空（空の環境変数など）のときも、起動時にエラーにします。
- master key がないとき、または LiteLLM のドキュメントに載っている `sk-1234` を使ったときは、LiteLLM と同じく起動しません。ローカルでの開発に限り、`general_settings.dangerously_permit_weak_or_unset_master_key: true` か環境変数 `LITELLM_DANGEROUSLY_PERMIT_WEAK_OR_UNSET_MASTER_KEY=true` で起動できます（起動時に警告）。この設定で master key なしで起動すると、すべてのリクエストを認証せずに通します。公開する環境では使わないでください。
- 対応していない設定は起動時に警告します。ただし、アクセスを制限する `general_settings`（`allowed_ips`、`custom_auth`、`enable_jwt_auth`、`litellm_jwtauth`、`enable_oauth2_auth`、`allowed_routes`、`admin_only_routes`、`role_permissions`）は、無視すると締め出すはずの呼び出しを通してしまうため起動時にエラーにします。`model_list` と `guardrails` の各項目の知らないキー（`model_nme` のような綴り間違い）もエラーです。`model_list` は `openai/...`、`anthropic/...`、`bedrock/...`（[AWS Bedrock](bedrock.md)）、`azure/<デプロイメント名>`（[Azure OpenAI](azure.md)）、`typesafe/...`（[System One（Jev）](systemone.md)）です。
- `timeout`（秒）は LiteLLM と同じく、応答ヘッダが届くまでと、本文の読み取り 1 回ごとの上限です。呼び出し全体の上限ではないため、少しずつ届く長いストリームは途中で切れません。`stream_timeout` を書くと、ストリームではそちらを使います。`timeout` のないデプロイメントは `litellm_settings.request_timeout`、なければ環境変数 `REQUEST_TIMEOUT`、なければ 600 秒です。
- ストリームの途中で上流の接続が切れたり、`timeout` を超えて何も届かなくなったりしたときは、LiteLLM と同じく、クライアントの API のエラーイベントでストリームを終えます（Messages API は `error` イベント、Responses API は `response.failed`。タイムアウトは `request_timeout`、それ以外は `server_error` / `api_error`）。
- 上流がストリームの中でエラーを返したとき（Messages API の `error` イベント、Responses API の `response.failed` / `error`）は、クライアントの形式で流したうえで、コールバックには失敗として記録します。LiteLLM は Anthropic のストリームをそのまま流すときだけ成功として記録しますが、meteor-llm はどの経路でも失敗にそろえます。
- 保存されたレスポンス（Responses API）は、作ったキーの持ち主だけが使えます。レスポンス ID は環境変数 `LITELLM_SALT_KEY`、なければ `master_key` で暗号化します。`general_settings` の `disable_responses_id_security`、`allow_unmanaged_response_ids`、`encryption_algorithm` で変えられます（[レスポンス ID](api-translation.md#レスポンス-id)）。
- 仮想キーが `file_search` で使えるベクトルストアは、キーの一覧にあるものだけです。`general_settings.vector_store_deny_by_default: false` で、一覧のないキーにどれでも許します（[使えるベクトルストア](virtual-keys.md#使えるベクトルストア)）。
- `general_settings.file_deny_by_default: true` で、仮想キーが ID で使えるファイルも、キーの一覧にあるものと、自分の呼び出しが作ったものだけにします（既定は `false`。LiteLLM にはない設定です。[使えるファイル](virtual-keys.md#使えるファイル)）。
- `litellm_settings.cache` と `cache_params` で応答キャッシュを有効にします（[応答キャッシュ](cache.md)）。
- `api_key` のないデプロイメントは、LiteLLM と同じく環境変数 `OPENAI_API_KEY`（`openai/...`）/ `ANTHROPIC_API_KEY`（`anthropic/...`）/ `AZURE_OPENAI_API_KEY`・`AZURE_API_KEY`（`azure/...`）/ `TYPESAFE_API_KEY`（`typesafe/...`）のキーを使います。空白だけのキーは未設定として扱います。
