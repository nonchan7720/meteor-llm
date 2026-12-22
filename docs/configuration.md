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
- `litellm_settings.cache` と `cache_params` で応答キャッシュを有効にします（[応答キャッシュ](cache.md)）。
- `api_key` のないデプロイメントは、LiteLLM と同じく環境変数 `OPENAI_API_KEY`（`openai/...`）/ `ANTHROPIC_API_KEY`（`anthropic/...`）/ `AZURE_OPENAI_API_KEY`・`AZURE_API_KEY`（`azure/...`）/ `TYPESAFE_API_KEY`（`typesafe/...`）のキーを使います。空白だけのキーは未設定として扱います。

## クライアントが書けるパラメータ

LiteLLM と同じく、接続先や認証情報の出どころを変えるパラメータ（`api_base`・`base_url`・`aws_bedrock_runtime_endpoint`・`user_config`・`langfuse_host` など）をリクエストのボディに書いた呼び出しは、キーを確かめる前に 401（`Authentication Error, Rejected Request: ...`）で断ります。`fallbacks` の中に書いたもの、`os.environ/` などのシークレットの参照も同じです。`api_key`・`extra_headers`・`timeout` などは書けます。

- `litellm_params.configurable_clientside_auth_params`: そのデプロイメントでクライアントが書けるパラメータの一覧です。`[api_base]` か、値を正規表現で絞る `[{api_base: "https://.*[.]example[.]com"}]` と書きます。呼び出しが届きうるすべてのグループ（設定とリクエストのフォールバック先を含む）のデプロイメントが許している必要があります。正規表現が値のホストまで決めるときだけ（`https://api[.]example[.]com` は `https://api.example.com.evil.test` にも一致しますが、ホストを決めたことにはなりません）、デプロイメントのキーもその接続先に使います。ポートを付けた値は、正規表現がポートまで一致するときに限ります（`https://api[.]example[.]com(:8443)?`）。スキームの既定のポート（`https` の `:443`、`http` の `:80`）は付けていないのと同じです。
- `general_settings.allow_client_side_credentials: true`: すべてのデプロイメントで許します。プロキシが任意の接続先に送信することになるので、信頼できるクライアントだけが使う環境に限ってください。
- クライアントが選んだほかの接続先には、クライアント自身の認証情報だけを送り、デプロイメントのキーとヘッダは送りません（自身の認証情報がなければ 401）。LiteLLM はデプロイメントのキーも送りますが、キーを漏らさないために意図的に変えています。
- `general_settings.allowed_client_side_s3_buckets`・`allowed_client_side_s3_endpoint_urls`: クライアントが指定できる S3 のバケットとエンドポイントです。
